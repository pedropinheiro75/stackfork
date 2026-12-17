#!/bin/sh
# Exercise refusals without changing the caller's index or running hooks.
set -eu
cd "$(dirname "$0")/.."
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/.harness"
cp .harness/check.sh "$scratch/.harness/check.sh"
cd "$scratch"
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE STACKFORK_CHECK_BASE
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git init -q -b main
fixture_git() {
  git -c core.hooksPath=/dev/null -c user.name=Fixture -c user.email=fixture@example.invalid "$@"
}
fixture_git add .harness/check.sh
fixture_git commit -qm base
git branch base
expect_error() {
  if STACKFORK_CHECK_BASE=base sh .harness/check.sh --preflight >out 2>&1; then
    echo "$1 unexpectedly passed" >&2
    exit 1
  fi
  /usr/bin/grep -q "$2" out || { echo "Unexpected result for $1" >&2; cat out >&2; exit 1; }
}
# A clean branch must reach tool discovery. Hide all tools except the
# utilities the report check needs, regardless of the machine's PATH.
mkdir bin
for tool in sh dirname git; do ln -s "$(command -v "$tool")" "bin/$tool"; done
(export PATH="$scratch/bin"; expect_error clean "Install actionlint")
fixture_git checkout -qb side
mkdir .harness-run
touch .harness-run/report
fixture_git add -f .harness-run/report
expect_error staged 'Remove local reports'
fixture_git commit -qm report
fixture_git rm -q .harness-run/report
fixture_git commit -qm removed
expect_error removed 'Remove local reports'
fixture_git checkout -q main
fixture_git merge --no-ff -qm merge side
expect_error merged 'Remove local reports'
