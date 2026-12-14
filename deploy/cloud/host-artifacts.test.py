"""Exercise the host build and archive contracts without starting containers."""

import fcntl
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import unittest


CLOUD = Path(__file__).resolve().parent
KIT = "cage-vds-amd64"
ELF = bytes.fromhex("7f454c4602010100000000000000000002003e00")


class PackagingTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.output = self.root / "result"
        self.output.mkdir()
        self.file("VERSION", b"0.2.5\n")
        for binary in ("bin/cage", "bin/cage-web", "proxy-core/mihomo"):
            self.file("_output/" + binary, ELF).chmod(0o755)
        for name in ("NOTICE", "LICENSE", "THIRD_PARTY_LICENSES"):
            self.file(name)
        for name in ("NOTICE", "LICENSE", "mihomo-v1.19.33-source.tar.gz"):
            self.file("_output/linux-deps/" + name)
        for name in (
            "web-app.html", "web-login.html", "web-browser.html", "web-desktop.html", "assets/bundle.js",
            "licenses/novnc-source/LICENSE.txt", "licenses/novnc-source/NOTICE.cage",
            "licenses/novnc-source/docs/LICENSE.MPL-2.0", "licenses/novnc-source/core/rfb.js",
        ):
            self.file("_output/web-client/" + name)

    def file(self, name, data=b"fixture\n"):
        target = self.root / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
        return target

    def package(self, output=None):
        return subprocess.run(
            [sys.executable, CLOUD / "pack-host-artifacts.py", output or self.output,
             "a" * 40, "29.9.1", "29.9.1", f"sha256:{'b' * 64}",
             "go1.26.10", "go1.27.3", "v24.22.3", "11.19.1", "uv 0.13.9", "v1.19.33"],
            cwd=self.root, env={**os.environ, "SOURCE_DATE_EPOCH": "1700000000"},
            capture_output=True, text=True, timeout=15,
        )

    def test_archive_manifest_and_repeatability(self):
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stderr)
        archive = self.output / f"{KIT}.tar.gz"
        second = self.root / "second"
        second.mkdir()
        result = self.package(second)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(archive.read_bytes(), (second / archive.name).read_bytes())
        subprocess.run(["sha256sum", "--strict", "-c", archive.name + ".sha256"],
                       cwd=self.output, check=True, capture_output=True)
        with tarfile.open(archive) as packed:
            manifest = json.load(packed.extractfile(f"{KIT}/manifest.json"))
            self.assertEqual(manifest["git_commit"], "a" * 40)
            self.assertEqual(manifest["source_date_epoch"], 1700000000)
            self.assertEqual(manifest["architecture"], "amd64")
            self.assertEqual(manifest["docker"]["server"], "29.9.1")
            self.assertEqual(packed.getmember(f"{KIT}/bin/cage-web").mode, 0o755)
            packed.extractall(self.root / "unpacked", filter="data")
        subprocess.run(["sha256sum", "--strict", "-c", "SHA256SUMS"],
                       cwd=self.root / "unpacked" / KIT, check=True, capture_output=True)

    def test_wrong_elf_architecture_rejected(self):
        self.file("_output/proxy-core/mihomo", ELF[:-2] + b"\xb7\x00")
        self.assertIn("not an executable AMD64 ELF", self.package().stderr)
        self.assertEqual(list(self.output.iterdir()), [])

    def test_missing_novnc_notice_rejected(self):
        (self.root / "_output/web-client/licenses/novnc-source/NOTICE.cage").unlink()
        self.assertIn("NOTICE.cage", self.package().stderr)
        self.assertEqual(list(self.output.iterdir()), [])

    def test_unexpected_web_key_rejected(self):
        self.file("_output/web-client/test.key")
        self.assertIn("Unexpected web build output", self.package().stderr)
        self.assertEqual(list(self.output.iterdir()), [])


class HostBuildTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="cage-host-test-")
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.repo = root / "repo"
        self.cloud = self.repo / "deploy/cloud"
        self.cloud.mkdir(parents=True)
        self.commands = root / "commands"
        self.commands.mkdir()
        runtime = root / "run/1001/cage-container-engine"
        runtime.mkdir(parents=True)
        listener = socket.socket(socket.AF_UNIX)
        self.addCleanup(listener.close)
        listener.bind(str(runtime / "docker.sock"))
        self.lock = runtime.parent / "cage-cloud-build.lock"
        self.trace = root / "docker.log"
        self.mode = root / "mode"
        self.mode.touch()
        self.environment = {
            "HOME": str(root), "PATH": f"{self.commands}:{os.defpath}", "DOCKER_HOST": "tcp://invalid",
        }
        self.stub(self.commands / "id", "echo 1001")
        self.stub(self.commands / "uname", 'case "$1" in -m) echo x86_64;; -s) echo Linux;; esac')
        self.stub(self.commands / "systemd-run", "exit 0")
        self.stub(self.commands / "systemctl", f'''
case "$2" in
  set-property)
    mkdir -p '{root}/cgroup/test/'"$4"
    cd '{root}/cgroup/test/'"$4"
    printf '3221225472\n' > memory.max
    printf '0\n' > memory.swap.max
    printf '256\n' > pids.max
    printf '200000 100000\n' > cpu.max
    ;;
  show) echo "/test/$3";;
  stop) echo "systemctl stop $3" >> '{self.trace}';;
esac
''')
        engine = root / ".claude-cage/container-engine/tools/docker"
        engine.parent.mkdir(parents=True)
        self.stub(engine, f'''
printf '%s\n' "$*" >> '{self.trace}'
test "$2" = 'unix://{runtime}/docker.sock' || exit 80
test "$DOCKER_BUILDKIT" = 0 && test -z "$DOCKER_HOST" || exit 81
shift 4
case "$1:$2:$3" in
  info:*SecurityOptions*) if grep -qx rootful '{self.mode}'; then echo '[]'; else echo '["name=rootless"]'; fi;;
  info:*) echo 'systemd 2 linux x86_64';;
  ps:*) if grep -qx guest '{self.mode}'; then echo guest-id; fi;;
  version:*) echo 29.9.1;;
  network:create:*) echo fixture-network-id;;
  build:*)
    if grep -qx fail '{self.mode}'; then echo 'simulated image failure'; exit 25; fi
    while [ "$1" != --iidfile ]; do shift; done
    printf 'sha256:%064d\n' 0 > "$2"
    echo 'simulated image build progress'
    ;;
  create:*)
    while [ "$#" -gt 0 ]; do
      case "$1" in
        type=bind,src=*,dst=/source.tar,readonly)
          input="${{1#type=bind,src=}}"
          tar -tf "${{input%,dst=/source.tar,readonly}}" > '{root}/archived'
          if grep -Eq '^[.](git/|ignored$)' '{root}/archived'; then exit 82; fi
          ;;
        type=bind,src=*,dst=/out)
          out="${{1#type=bind,src=}}"
          echo "${{out%,dst=/out}}" > '{root}/out'
          ;;
      esac
      shift
    done
    echo fixture-container-id
    ;;
  start:*)
    echo 'simulated compile progress'
    cd "$(cat '{root}/out')"
    printf 'simulated build output\n' > {KIT}.tar.gz
    sha256sum {KIT}.tar.gz > {KIT}.tar.gz.sha256
    ;;
  inspect:*) echo 'exited 0';;
esac
exit 0
''')
        # Substitute only kernel input paths and use an isolated Git checkout.
        for name in ("build-host-artifacts.sh", "build-lock.sh"):
            source = (CLOUD / name).read_text(encoding="utf-8")
            (self.cloud / name).write_text(
                source.replace("/run/user/", f"{root}/run/").replace("/sys/fs/cgroup", f"{root}/cgroup"),
                encoding="utf-8",
            )
        shutil.copyfile(CLOUD / "Dockerfile.host-builder", self.cloud / "Dockerfile.host-builder")
        for command in (
            ("init", "-q"), ("add", "."),
            ("-c", "user.name=Cage test", "-c", "user.email=cage@example.invalid",
             "commit", "-qm", "Fixture", "--no-gpg-sign"),
        ):
            subprocess.run(["git", *command], cwd=self.repo, env=self.environment, check=True)
        (self.repo / ".git/info/exclude").write_text("/_output\n/.ignored\n", encoding="utf-8")
        (self.repo / ".ignored").touch()

    @staticmethod
    def stub(path, body):
        path.write_text("#!/bin/sh\n" + body + "\n", encoding="utf-8")
        path.chmod(0o700)

    def build(self, **overrides):
        return subprocess.run(
            ["bash", self.cloud / "build-host-artifacts.sh"], cwd=self.repo,
            env={**self.environment, **overrides}, capture_output=True, text=True, timeout=15,
        )

    def test_dirty_and_unsafe_limits_rejected_before_docker(self):
        result = self.build(CAGE_BUILD_MEMORY_MIB="3073")
        self.assertIn("CAGE_BUILD_MEMORY_MIB must", result.stderr)
        (self.repo / "untracked").touch()
        self.assertIn("pending changes", self.build().stderr)
        self.assertFalse(self.trace.exists())

    def test_build_lock(self):
        with self.lock.open("w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertIn("Another Cage host or guest build", self.build().stderr)
        self.assertFalse(self.trace.exists())

    def test_rootful_daemon_and_running_guest_refused(self):
        self.mode.write_text("rootful\n")
        self.assertIn("not rootless", self.build().stderr)
        self.mode.write_text("guest\n")
        self.assertIn("already running", self.build().stderr)
        self.assertNotIn("network create", self.trace.read_text())

    def test_success_and_scoped_cleanup(self):
        result = self.build()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"{KIT}.tar.gz: OK", result.stdout)
        self.assertIn("Building isolated host-builder image", result.stdout)
        self.assertIn("simulated image build progress", result.stdout)
        self.assertIn("Compiling Cage, Cage Web, Mihomo and Web UI", result.stdout)
        self.assertIn("simulated compile progress", result.stdout)
        self.assertIn("Verifying the archive and its external SHA-256", result.stdout)
        image_logs = list(self.repo.glob("_output/host-artifacts/build.*/image-build.log"))
        build_logs = list(self.repo.glob("_output/host-artifacts/build.*/build.log"))
        self.assertEqual(len(image_logs), 1)
        self.assertEqual(len(build_logs), 1)
        self.assertIn("simulated image build progress", image_logs[0].read_text())
        self.assertIn("simulated compile progress", build_logs[0].read_text())
        commands = self.trace.read_text()
        self.assertIn("--cpus 2 --memory 3072m --memory-swap 3072m --pids-limit 256", commands)
        self.assertIn("--cap-drop ALL --security-opt no-new-privileges", commands)
        self.assertIn("dst=/source.tar,readonly", commands)
        self.assertIn("rm -f fixture-container-id", commands)
        self.assertIn("network rm fixture-network-id", commands)
        self.assertIn("image rm --no-prune cage-host-builder:", commands)
        for unexpected in ("--privileged", "--device", "/var/run/docker.sock", "network host", "system prune"):
            self.assertNotIn(unexpected, commands)

    def test_image_failure_preserves_log_and_cleans_owned_network(self):
        self.mode.write_text("fail\n")
        result = self.build()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Evidence:", result.stderr)
        logs = list(self.repo.glob("_output/host-artifacts/build.*/image-build.log"))
        self.assertEqual(len(logs), 1, result.stderr)
        self.assertEqual(logs[0].read_text(), "simulated image failure\n")
        trace = self.trace.read_text()
        self.assertIn("network rm fixture-network-id", trace)
        self.assertNotIn(" create --name ", trace)


if __name__ == "__main__":
    unittest.main()
