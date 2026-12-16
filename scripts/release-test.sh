#!/usr/bin/env bash
# Exercise release inputs and output layout entirely offline.
set -euo pipefail
scripts=$(cd "$(dirname "$0")" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cd "$scratch"
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
fixture_git() {
  git -c core.hooksPath=/dev/null -c user.name=Fixture -c user.email=fixture@example.invalid "$@"
}
reject() {
  if "$@" >out 2>&1; then echo "Unexpected success: $*" >&2; exit 1; fi
}
git init -qb main
fixture_git commit --allow-empty -qm base
base=$(git rev-parse HEAD)
git update-ref refs/remotes/origin/main "$base"
fixture_git tag -a v1.2.3 -m test
"$scripts/release-check.sh" v1.2.3 "$base"
reject "$scripts/release-check.sh" v01.2.3 "$base"
reject "$scripts/release-check.sh" v1.2.3/extra "$base"
reject "$scripts/release-check.sh" v1.2.4 "$base"
fixture_git tag -a v1.2.2 -m extra
reject "$scripts/release-check.sh" v1.2.3 "$base"
fixture_git commit --allow-empty -qm next
fixture_git tag -a v1.2.4 -m next
reject "$scripts/release-check.sh" v1.2.3 "$(git rev-parse HEAD)"
reject "$scripts/release-check.sh" v1.2.4 "$(git rev-parse HEAD)"
mkdir -p dist/macos-app
for arch in amd64 arm64; do
  for os in darwin linux; do echo cli > "dist/stackfork_1.2.3_${os}_$arch.tar.gz"; done
  echo cli > "dist/stackfork_1.2.3_windows_$arch.zip"
done
reject "$scripts/stage-release.sh" 1.2.3
rm -r dist/release
dmg=dist/macos-app/stackfork-app_1.2.3_darwin_universal.dmg
ln -s ../stackfork_1.2.3_windows_arm64.zip "$dmg"
reject "$scripts/stage-release.sh" 1.2.3
rm -r dist/release "$dmg"
echo app > "$dmg"
echo other > dist/extra
"$scripts/stage-release.sh" 1.2.3
cd dist/release
test "$(find . -type f | wc -l)" -eq 9
test ! -e extra
echo changed >> stackfork_1.2.3_windows_arm64.zip
reject shasum -a 256 -c checksums.txt
