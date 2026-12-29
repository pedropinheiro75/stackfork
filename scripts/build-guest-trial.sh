#!/bin/bash
# Run from a trusted Stackfork tree with a trusted Go toolchain on PATH.
# The output is a private, disposable trial. Never install it or ship it.
set -euo pipefail
umask 077
workload=api
if [[ ${1:-} == --status || ${1:-} == --job ]]; then
    workload=${1#--}
    shift
fi
if [[ $# -lt 1 || $# -gt 2 || ${1:-} != /* || ( $workload == job && $# != 1 ) ||
      ( $workload == status && $# != 2 ) || ( $# == 2 && ${2:-} != /* ) ||
      $(uname -sm) != 'Darwin arm64' ]]; then
    echo 'usage on Apple silicon: build-guest-trial.sh /absolute/new-directory [/absolute/mke2fs]' >&2
    echo '       build-guest-trial.sh --status /absolute/new-directory /absolute/mke2fs' >&2
    echo '       build-guest-trial.sh --job /absolute/new-directory' >&2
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
for name in "$workload" init; do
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
# A trusted formatter is used only here. The command can only copy the
# exact blank image produced in this fresh, private build directory.
blank=
if [[ $# == 2 ]]; then
    printf '[fs_types]\n ext4 = {\n features = has_journal,extent,filetype,quota\n }\n' > "$work/mke2fs.conf"
    (
        cd "$work"
        set -C
        : > blank.img
        "${tools[@]}" MKE2FS_CONFIG="$work/mke2fs.conf" "$2" -q -t ext4 -b 4096 -N 256 \
            -E lazy_itable_init=0,lazy_journal_init=0 blank.img 8192
        [[ -f blank.img && ! -L blank.img && $(/usr/bin/stat -f %z blank.img) == 33554432 ]] || exit 1
        /bin/mv blank.img "$out/"
    )
    blank=$(hash "$out/blank.img") || exit 1
fi
pkg=github.com/pedropinheiro75/stackfork/internal/engine/apple
init=$(hash "$out/init") || exit 1
launcher=$(hash "$out/launcher") || exit 1
"${build[@]}" "$go" build -trimpath -buildvcs=false -tags enginevm \
    -ldflags="-X main.workload=$workload -X $pkg.initPin=$init -X $pkg.launcherPin=$launcher -X $pkg.blankPin=$blank" \
    -o "$work/stackfork-guest" ./cmd/stackfork-guest
/bin/mv "$work/stackfork-guest" "$out/"

if [[ $workload != api ]]; then
    /usr/bin/env -i "$out/stackfork-guest" "check-$workload-inputs"
fi
