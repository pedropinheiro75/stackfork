#!/usr/bin/env bash
# Copy only the expected artifacts. Never include source or temporary files.
set -euo pipefail
version=${1:?expected a version}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
mkdir dist/release
for os in darwin linux windows; do
  suffix=tar.gz
  if [[ $os == windows ]]; then suffix=zip; fi
  for arch in amd64 arm64; do
    name="stackfork_${version}_${os}_${arch}.$suffix"
    test -s "dist/$name" && test ! -L "dist/$name" || exit 1
    cp "dist/$name" dist/release/
  done
done
dmg="stackfork-app_${version}_darwin_universal.dmg"
test -s "dist/macos-app/$dmg" && test ! -L "dist/macos-app/$dmg" || exit 1
cp "dist/macos-app/$dmg" dist/release/
cd dist/release
shasum -a 256 "$dmg" > "$dmg.sha256"
shasum -a 256 stackfork* > checksums.txt
shasum -a 256 -c checksums.txt
