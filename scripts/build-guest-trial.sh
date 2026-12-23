#!/bin/bash
# Run from a trusted Stackfork tree with a trusted Go toolchain on PATH.
# The output is a private, disposable trial. Never install it or ship it.
set -euo pipefail
umask 077
if [[ $# != 1 || $1 != /* || $(uname -sm) != 'Darwin arm64' ]]; then
    echo 'usage on Apple silicon: build-guest-trial.sh /absolute/new-directory' >&2
    exit 2
fi
out=$1
cd "$(dirname "$0")/.."
go=$(type -P go)
[[ $go == /* ]] || exit 1
/bin/mkdir "$out"
out=$(cd "$out" && pwd -P)
work=$out/build
/bin/mkdir "$work"
trap '/bin/rm -rf "$work"' EXIT
tools=(/usr/bin/env -i HOME="$work" TMPDIR="$work" PATH=/usr/bin:/bin)
build=("${tools[@]}" GOWORK=off GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0)
src=internal/engine/apple/testdata
expected='{"com.apple.security.virtualization":true}'
if [[ $(/usr/bin/plutil -convert json -o - "$src/entitlement.plist") != "$expected" ]]; then
    echo 'unexpected trial entitlement file' >&2
    exit 1
fi
for name in api init; do
    "${build[@]}" GOOS=linux GOARCH=arm64 "$go" build -trimpath -buildvcs=false \
        -ldflags='-s -w -buildid=' -o "$out/$name" "./$src/$name"
done
"${tools[@]}" /usr/bin/swiftc -swift-version 5 "$src/launch.swift" -o "$out/launcher"
"${tools[@]}" /usr/bin/codesign --sign - --entitlements "$src/entitlement.plist" "$out/launcher"
"${tools[@]}" /usr/bin/codesign --verify --strict "$out/launcher"
rights=$("${tools[@]}" /usr/bin/codesign --display --entitlements - --xml "$out/launcher" |
    /usr/bin/plutil -convert json -o - -- -)
if [[ $rights != "$expected" ]]; then
    echo 'expected only the virtualization entitlement' >&2
    exit 1
fi
hash() {
    local result
    result=$("${tools[@]}" /usr/bin/shasum -a 256 < "$1") || return 1
    [[ ${result:0:64} =~ ^[a-f0-9]{64}$ ]] || return 1
    printf '%s' "${result:0:64}"
}
pkg=github.com/pedropinheiro75/stackfork/internal/engine/apple
init=$(hash "$out/init") || exit 1
launcher=$(hash "$out/launcher") || exit 1
"${build[@]}" "$go" build -trimpath -buildvcs=false -tags enginevm \
    -ldflags="-X $pkg.initPin=$init -X $pkg.launcherPin=$launcher" \
    -o "$work/stackfork-guest" ./cmd/stackfork-guest
/bin/mv "$work/stackfork-guest" "$out/"
