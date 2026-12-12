#!/usr/bin/env bash
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
repo=$(pwd -P)

die() { printf '%s\n' "$*" >&2; exit 1; }

build_started=$SECONDS
log_stage() {
  printf '\n[%s] %s\n' "$(date -u +'%Y-%m-%d %H:%M:%S UTC')" "$*"
}

[[ "$(uname -s)/$(uname -m)" == Linux/x86_64 ]] || die 'Build host artifacts on Linux AMD64.'
[[ $(id -u) != 0 ]] || die 'Run as the Cage user, without sudo.'
changes=$(git status --porcelain --untracked-files=all)
[[ -z "$changes" ]] || die 'Commit or remove pending changes before building.'
commit=$(git rev-parse --verify HEAD)
epoch=$(git show -s --format=%ct "$commit")
cpus=${CAGE_BUILD_CPUS:-2}
memory_mib=${CAGE_BUILD_MEMORY_MIB:-3072}
pids=${CAGE_BUILD_PIDS:-256}
[[ "$cpus" =~ ^[12]$ ]] || die 'CAGE_BUILD_CPUS must be 1 or 2.'
if [[ ! "$memory_mib" =~ ^[1-9][0-9]{2,3}$ ]] || (( memory_mib < 512 || memory_mib > 3072 )); then
  die 'CAGE_BUILD_MEMORY_MIB must be 512–3072.'
fi
if [[ ! "$pids" =~ ^[1-9][0-9]{1,2}$ ]] || (( pids < 64 || pids > 512 )); then
  die 'CAGE_BUILD_PIDS must be 64–512.'
fi

engine_cli="$HOME/.claude-cage/container-engine/tools/docker"
socket="/run/user/$(id -u)/cage-container-engine/docker.sock"
[[ -x "$engine_cli" && -S "$socket" && -O "$socket" && ! -L "$socket" ]] ||
  die "The dedicated Cage rootless Docker CLI and user-owned socket are required ($socket)."

# shellcheck source=deploy/cloud/build-lock.sh
source deploy/cloud/build-lock.sh
lock_cage_build

[[ "$repo" != *[,\"]* && "$repo" != *$'\n'* ]] || die 'The repository path cannot contain commas, double quotes or newlines.'
# The bind source must have a stable, private parent and cannot be redirected by a symlink.
[[ "$(realpath -m "$repo/_output/host-artifacts")" == "$repo/_output/host-artifacts" ]] ||
  die '_output/host-artifacts must be inside the repository without symlinks.'
mkdir -p "$repo/_output/host-artifacts"
stage=$(mktemp -d "$repo/_output/host-artifacts/build.XXXXXXXX")
mkdir "$stage/client" "$stage/context" "$stage/result"

engine() {
  env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$stage/client" DOCKER_BUILDKIT=0 \
    "$engine_cli" --host "unix://$socket" --config "$stage/client" "$@"
}

build_id="$$${stage##*.}"
slice="cagehost${build_id}.slice"
anchor="cagehost${build_id}.service"
network="cage-host-$build_id"
tag="cage-host-builder:$build_id"
network_id=''
container_id=''
anchor_started=false
image_id=''
finish() {
  local result=$?
  trap - EXIT
  if [[ -n "$container_id" ]]; then engine rm -f "$container_id" >/dev/null || result=1; fi
  if [[ -n "$image_id" ]]; then engine image rm --no-prune "$tag" >/dev/null || result=1; fi
  if [[ -n "$network_id" ]]; then engine network rm "$network_id" >/dev/null || result=1; fi
  if [[ "$anchor_started" == true ]]; then systemctl --user stop "$anchor" "$slice" || result=1; fi
  rm -f "$stage/source.tar" "$stage/context/Dockerfile.host-builder"
  if (( result != 0 )); then printf 'Build or cleanup failed. Evidence: %s\n' "$stage" >&2; fi
  exit "$result"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
exec 2> >(tee -a "$stage/preflight.log" >&2)

[[ "$(engine info --format '{{json .SecurityOptions}}')" == *'"name=rootless"'* ]] ||
  die 'The selected Docker daemon is not rootless.'
[[ "$(engine info --format '{{.CgroupDriver}} {{.CgroupVersion}} {{.OSType}} {{.Architecture}}')" == 'systemd 2 linux x86_64' ]] ||
  die 'The selected Docker daemon must use systemd and cgroup v2 on Linux AMD64.'
running_guest=$(engine ps -q --filter label=cn.cage.image-build)
running_host=$(engine ps -q --filter label=cn.cage.host-build)
[[ -z "$running_guest" && -z "$running_host" ]] ||
  die 'A Cage build container is already running.'

docker_client=$(engine version --format '{{.Client.Version}}')
docker_server=$(engine version --format '{{.Server.Version}}')
git archive --format=tar "$commit" > "$stage/source.tar"
git show "$commit:deploy/cloud/Dockerfile.host-builder" > "$stage/context/Dockerfile.host-builder"

systemd-run --user --unit "$anchor" --slice "$slice" /usr/bin/sleep infinity > "$stage/slice.log" 2>&1
anchor_started=true
systemctl --user set-property --runtime "$slice" MemoryMax="${memory_mib}M" MemorySwapMax=0 \
  CPUQuota="$((cpus * 100))%" TasksMax="$pids" >> "$stage/slice.log" 2>&1
parent=$(systemctl --user show "$slice" -p ControlGroup --value)
[[ "$parent" == /*/"$slice" ]] || die 'Cannot locate the transient build slice.'
cgroup="/sys/fs/cgroup$parent"
[[ "$(cat "$cgroup/memory.max")" == "$((memory_mib * 1024 * 1024))" &&
   "$(cat "$cgroup/memory.swap.max")" == 0 &&
   "$(cat "$cgroup/pids.max")" == "$pids" ]] || die 'Build slice memory, swap or PIDs limits were not applied.'
read -r quota period < "$cgroup/cpu.max"
if [[ ! "$quota" =~ ^[0-9]+$ || ! "$period" =~ ^[1-9][0-9]*$ ]] || (( quota != cpus * period )); then
  die 'Build slice CPU quota was not applied.'
fi

network_id=$(engine network create --label "cn.cage.host-build=$build_id" "$network")
printf 'Building %s. Logs: %s\n' "$commit" "$stage"
log_stage "Building isolated host-builder image (live log: $stage/image-build.log)"
engine build --cgroup-parent "$slice" --network "$network" --tag "$tag" --label "cn.cage.host-build=$build_id" \
  --iidfile "$stage/image-id" --file "$stage/context/Dockerfile.host-builder" "$stage/context" 2>&1 | tee "$stage/image-build.log"
image_id=$(cat "$stage/image-id")
[[ "$image_id" =~ ^sha256:[a-f0-9]{64}$ ]] || die 'Builder did not return a valid image ID.'
log_stage "Host-builder image is ready."

container_id=$(engine create --name "$network" --label "cn.cage.host-build=$build_id" \
  --network "$network_id" --cgroup-parent "$slice" --cgroupns private --ipc private \
  --cpus "$cpus" --memory "${memory_mib}m" --memory-swap "${memory_mib}m" --pids-limit "$pids" \
  --cap-drop ALL --security-opt no-new-privileges \
  --mount "type=bind,src=$stage/source.tar,dst=/source.tar,readonly" \
  --mount "type=bind,src=$stage/result,dst=/out" \
  --env "GOMAXPROCS=$cpus" --env "SOURCE_DATE_EPOCH=$epoch" \
  --entrypoint /bin/bash "$image_id" -euo pipefail -c \
  'mkdir /src; tar --no-same-owner -xf /source.tar -C /src; cd /src; exec bash deploy/cloud/build-host-payload.sh /out "$@"' \
  bash "$commit" "$docker_client" "$docker_server" "$image_id")
log_stage "Compiling Cage, Cage Web, Mihomo and Web UI (live log: $stage/build.log)"
engine start -a "$container_id" 2>&1 | tee "$stage/build.log"
[[ "$(engine inspect --format '{{.State.Status}} {{.State.ExitCode}}' "$container_id")" == 'exited 0' ]] ||
  die 'The build container did not complete successfully. See build.log.'
log_stage "Verifying the archive and its external SHA-256."
(
  cd "$stage/result"
  sha256sum --strict -c cage-vds-amd64.tar.gz.sha256
)
elapsed=$((SECONDS - build_started))
printf '\nBuild completed in %02d:%02d.\n' "$((elapsed / 60))" "$((elapsed % 60))"
printf 'Artifacts: %s/result\n' "$stage"
