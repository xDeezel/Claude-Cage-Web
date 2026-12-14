"""Package the host binaries and web output from a single clean build."""

import argparse
from datetime import datetime, timezone
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import struct
import tarfile
import tempfile


KIT = "cage-vds-amd64"
ARCHIVE = f"{KIT}.tar.gz"

BINARIES = {
    "cage": "_output/bin/cage",
    "cage-web": "_output/bin/cage-web",
    "mihomo": "_output/proxy-core/mihomo",
}


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def write_hashes(root, files, filename):
    filename.write_text(
        "".join(f"{digest(path)}  {path.relative_to(root).as_posix()}\n" for path in files),
        encoding="utf-8",
    )


def amd64_executable(path):
    with path.open("rb") as stream:
        header = stream.read(20)
    if (
        len(header) != 20
        or not header.startswith(b"\x7fELF\x02\x01\x01")
        or struct.unpack_from("<HH", header, 16) not in ((2, 62), (3, 62))
        or not os.access(path, os.X_OK)
    ):
        raise ValueError(f"{path} is not an executable AMD64 ELF")


def stage_files(source, kit, mihomo):
    for directory in ("bin", "licenses/project", "licenses/mihomo"):
        (kit / directory).mkdir(parents=True, exist_ok=True)

    for name, location in BINARIES.items():
        binary = source / location
        amd64_executable(binary)
        shutil.copyfile(binary, kit / "bin" / name)
        (kit / "bin" / name).chmod(0o755)
    for name in ("LICENSE", "NOTICE", "THIRD_PARTY_LICENSES"):
        shutil.copyfile(source / name, kit / "licenses/project" / name)
    for name in ("LICENSE", "NOTICE", f"mihomo-{mihomo}-source.tar.gz"):
        shutil.copyfile(source / "_output/linux-deps" / name, kit / "licenses/mihomo" / name)

    web = source / "_output/web-client"
    required_web = (
        "web-app.html",
        "web-login.html",
        "web-browser.html",
        "web-desktop.html",
        "licenses/novnc-source/NOTICE.cage",
        "licenses/novnc-source/LICENSE.txt",
        "licenses/novnc-source/docs/LICENSE.MPL-2.0",
        "licenses/novnc-source/core/rfb.js",
    )
    for name in required_web:
        if not (web / name).is_file() or (web / name).stat().st_size == 0:
            raise ValueError(f"Missing web build output: {name}")
    if not any((web / "assets").glob("*.js")):
        raise ValueError("Missing web JavaScript bundles")
    for path in web.rglob("*"):
        if (path.is_symlink() or not (path.is_file() or path.is_dir())
                or re.fullmatch(r"[a-zA-Z0-9._-]+", path.name) is None
                or path.name.startswith(".env")
                or path.suffix.lower() in {".pem", ".key", ".crt", ".p12", ".pfx"}):
            raise ValueError(f"Unexpected web build output: {path}")
    shutil.copytree(web, kit / "web")


def write_archive(kit, epoch, destination):
    with destination.open("wb") as stream:
        with gzip.GzipFile(filename="", mode="wb", fileobj=stream, mtime=0) as compressed:
            with tarfile.open(fileobj=compressed, mode="w|", format=tarfile.PAX_FORMAT) as archive:
                def normalize(info):
                    info.uid = info.gid = 0
                    info.uname = info.gname = "root"
                    info.mtime = epoch
                    executable = info.name.startswith(f"{KIT}/bin/") and info.isfile()
                    info.mode = 0o755 if info.isdir() or executable else 0o644
                    return info

                archive.add(kit, arcname=KIT, filter=normalize)


def build_kit(source, output, manifest, epoch):
    # Stage beside the final archive so successful renames stay on one filesystem.
    with tempfile.TemporaryDirectory(prefix=".pack-", dir=output) as temp:
        staging = Path(temp)
        kit = staging / KIT
        stage_files(source, kit, manifest["components"]["mihomo"])
        (kit / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
        files = sorted(path for path in kit.rglob("*") if path.is_file())
        sums = kit / "SHA256SUMS"
        write_hashes(kit, files, sums)
        archive = staging / ARCHIVE
        write_archive(kit, epoch, archive)
        checksum = staging / f"{ARCHIVE}.sha256"
        write_hashes(staging, [archive], checksum)

        # Read the completed compressed artifact and verify the checksum table and
        # bytes of every archived file. Avoid unpacking another copy on disk.
        with tarfile.open(archive, mode="r|gz") as packed:
            expected = {f"{KIT}/{path.relative_to(kit).as_posix()}": digest(path)
                        for path in [*files, sums]}
            for member in packed:
                if member.isdir():
                    continue
                actual = hashlib.file_digest(packed.extractfile(member), "sha256").hexdigest()
                if actual != expected.pop(member.name, None):
                    raise ValueError(f"Archive verification failed: {member.name}")
            if expected:
                raise ValueError(f"Archive is missing files: {', '.join(expected)}")
        archive.rename(output / archive.name)
        checksum.rename(output / checksum.name)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("commit")
    parser.add_argument("docker_client")
    parser.add_argument("docker_server")
    parser.add_argument("builder_image")
    parser.add_argument("go")
    parser.add_argument("tailnet_go")
    parser.add_argument("node")
    parser.add_argument("npm")
    parser.add_argument("uv")
    parser.add_argument("mihomo")
    args = parser.parse_args()
    version = Path("VERSION").read_text(encoding="utf-8").strip()
    if not re.fullmatch(r"[a-f0-9]{40}", args.commit):
        parser.error("Expected a Git commit SHA-1")
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", args.builder_image):
        parser.error("Expected a Docker image ID")
    if not re.fullmatch(r"v\d+\.\d+\.\d+", args.mihomo):
        parser.error("Expected the pinned Mihomo version")
    epoch = int(os.environ["SOURCE_DATE_EPOCH"])
    manifest = {
        "git_commit": args.commit,
        "cage_version": version,
        "os": "linux",
        "architecture": "amd64",
        "build_date_utc": datetime.fromtimestamp(epoch, timezone.utc).isoformat(),
        "source_date_epoch": epoch,
        "builder_image": args.builder_image,
        "docker": {"client": args.docker_client, "server": args.docker_server},
        "toolchain": {"go": args.go, "tailnet_go": args.tailnet_go, "node": args.node,
                      "npm": args.npm, "uv": args.uv},
        "components": {"cage": version, "cage-web": version, "mihomo": args.mihomo,
                       "web": ["web-app.html", "web-login.html", "web-browser.html", "web-desktop.html"]},
    }
    build_kit(Path.cwd(), args.output, manifest, epoch)


if __name__ == "__main__":
    main()
