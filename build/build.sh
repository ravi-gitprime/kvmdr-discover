#!/bin/sh
# Builds the static binary, then the OCI image and the classic template.
# Usage: build/build.sh 1.0.0             KVMDR Discover
#        build/build.sh 1.0.0 migrator    KVMDR Discover for Migrator
set -eu
version=${1:?usage: build/build.sh VERSION [migrator]}
mode=${2:-}
name=kvmdr-discover
case "$mode" in
"") ;;
migrator) name=kvmdr-discover-migrator ;;
*) echo "unknown product: $mode" >&2; exit 2 ;;
esac
cd "$(dirname "$0")/.."
export SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct 2>/dev/null || echo 1767225600)}
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false \
	-ldflags "-s -w -buildid= -X main.version=$version -X main.mode=$mode" -o "dist/$name" ./cmd/kvmdr-discover
python3 build/build.py --version "$version" --binary "dist/$name" --name "$name" --out dist
