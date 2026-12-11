#!/usr/bin/env bash
# Entry point inside Dockerfile.host-builder. The host runner supplies an archived commit.
set -euo pipefail
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0 LC_ALL=C TZ=UTC
export GOFLAGS="-mod=readonly -buildvcs=false" GIT_TERMINAL_PROMPT=0
export UV_NO_PROJECT=1 UV_PYTHON=/usr/bin/python3
umask 022
output=${1:?missing output directory}
shift

[[ "$(go env GOVERSION)" == go1.26.10 &&
   "$(cd tools/tailnet && go env GOVERSION)" == go1.27.3 ]]
lockfile_hashes=$(mktemp)
trap 'rm -f -- "$lockfile_hashes"' EXIT
sha256sum go.mod go.sum tools/tailnet/go.mod tools/tailnet/go.sum ui/package-lock.json > "$lockfile_hashes"
make cage GOOS=linux GOARCH=amd64 CGO_ENABLED=0
make cage-core GOOS=linux GOARCH=amd64 CGO_ENABLED=0
go build -mod=readonly -trimpath -o _output/bin/cage-web ./cmd/cage-web
npm --prefix ui run build:web
sha256sum --strict -c "$lockfile_hashes"

# Image metadata and hashes are prepared only after all components built successfully.
python3 deploy/cloud/pack-host-artifacts.py "$output" "$@" \
  "$(go env GOVERSION)" "$(cd tools/tailnet && go env GOVERSION)" \
  "$(node --version)" "$(npm --version)" "$(uv --version)" \
  "$(node scripts/proxy-core.mjs get version)"
