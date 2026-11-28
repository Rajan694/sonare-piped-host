#!/usr/bin/env bash
# Builds sonare-hostd. Use this rather than plain `go build` for phones.
#
#   ./build.sh [GOOS/GOARCH ...] [-o dir] [-v version]   default: android/arm64 into ../dist
#
# Why a script: tsnet gets Funnel's HTTPS certificate through the local API's cert/ endpoint,
# which Tailscale compiles out of Android builds (ipn/localapi/cert.go is //go:build !android;
# disabled_stubs.go answers 404 instead). The ACME code underneath is built for Android, so this
# build takes "android" out of those two files' build lines in a vendored copy of the dependencies.
# The vendor/ copy is made from the tailscale.com version in go.mod each time, so it follows upgrades.
# And GOOS must be android, not linux: Go's linux build calls faccessat2, which Android's app
# seccomp filter kills the process for.
set -euo pipefail
cd "$(dirname "$0")"

OUT=../dist
VERSION="${VERSION:-0.1.0-dev}"
TARGETS=()
while [ $# -gt 0 ]; do
    case "$1" in
        -o) OUT="$2"; shift 2 ;;
        -v) VERSION="$2"; shift 2 ;;
        */*) TARGETS+=("$1"); shift ;;
        *) echo "build.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
[ ${#TARGETS[@]} -gt 0 ] || TARGETS=(android/arm64)

# Go refuses -overlay for files in the module cache, so vendor the dependencies (into the
# git-ignored vendor/) and patch the two files there.
go mod vendor
TS=vendor/tailscale.com

patch_build_line() { # patch_build_line FILE OLD NEW
    local old="//go:build $2" new="//go:build $3"
    if grep -qxF "$new" "$1"; then return 0; fi
    grep -qxF "$old" "$1" || {
        echo "build.sh: $1 no longer starts with '$old'; tailscale.com changed, re-check this patch" >&2
        exit 1
    }
    awk -v old="$old" -v new="$new" '$0 == old { print new; next } { print }' "$1" >"$1.tmp"
    mv "$1.tmp" "$1"
}
patch_build_line "$TS/ipn/localapi/cert.go" \
    '!ios && !android && !js && !ts_omit_acme' '!ios && !js && !ts_omit_acme'
patch_build_line "$TS/ipn/localapi/disabled_stubs.go" \
    'ios || android || js' 'ios || js'

mkdir -p "$OUT"
for t in "${TARGETS[@]}"; do
    os="${t%/*}" arch="${t#*/}"
    out="$OUT/sonare-hostd-$os-$arch"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -mod=vendor -trimpath \
        -ldflags "-s -w -X main.Version=$VERSION" -o "$out" ./cmd/sonare-hostd
    echo "$out"
done
