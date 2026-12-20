#!/bin/sh
# Collects the source of the GPL software in the classic template (BusyBox, as
# Alpine builds it: the upstream release plus Alpine's build files and patches).
# Usage: build/sources.sh OUTDIR
set -eu
out=${1:?usage: build/sources.sh OUTDIR}
cd "$(dirname "$0")/.."
branch=$(awk '$1 == "branch" {print $2}' build/alpine.lock)
release=$(awk '$1 == "alpine-release" {print $2}' build/alpine.lock | cut -d- -f1)
bb=$(awk '$1 == "busybox" {print $2}' build/alpine.lock | cut -d- -f1)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/src"
curl -fsSL "https://distfiles.alpinelinux.org/distfiles/$branch/busybox-$bb.tar.bz2" -o "$work/src/busybox-$bb.tar.bz2"
git clone -q --depth 1 --branch "v$release" --filter=blob:none --sparse https://github.com/alpinelinux/aports "$work/aports"
git -C "$work/aports" sparse-checkout set main/busybox
cp -r "$work/aports/main/busybox" "$work/src/aports-main-busybox"
tar -C "$work/src" -czf "$out/kvmdr-discover-gpl-sources.tar.gz" .
