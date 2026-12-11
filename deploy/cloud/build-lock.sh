# shellcheck shell=bash
# Source from either cloud build script. Keep the descriptor open until cleanup.
lock_cage_build() {
  local runtime_dir
  runtime_dir="/run/user/$(id -u)"
  if [[ ! -d "$runtime_dir" || ! -O "$runtime_dir" ]]; then
    echo "Missing user runtime directory: $runtime_dir" >&2
    return 1
  fi
  exec {cage_build_lock}>>"$runtime_dir/cage-cloud-build.lock"
  if ! flock -n "$cage_build_lock"; then
    echo 'Another Cage host or guest build is active for this user.' >&2
    return 1
  fi
}
