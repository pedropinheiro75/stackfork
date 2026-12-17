#!/bin/sh
# Local checks work without a GitHub session or a running Docker daemon.
set -eu
cd "$(dirname "$0")/.."
unset STACKFORK_LIVE STACKFORK_UPDATE_GOLDEN GOFLAGS GITLEAKS_CONFIG GITLEAKS_CONFIG_TOML
usage() {
  echo "usage: .harness/check.sh [--preflight|--macos|--live]" >&2
  exit 2
}
case ${1:-} in
  ''|--macos|--live|--preflight) ;;
  *) usage ;;
esac
[ "$#" -le 1 ] || usage
require() {
  command -v "$1" >/dev/null 2>&1 || { echo "Install $1 to run local checks." >&2; exit 1; }
}
require git
# Include files removed by a later commit. Only inspect the branch being sent.
base=${STACKFORK_CHECK_BASE:-origin/main}
if git rev-parse --verify --quiet "$base^{commit}" >/dev/null; then
  range="$(git merge-base "$base" HEAD)..HEAD"
else
  range=HEAD
fi
tracked=$(git ls-files -- .harness-run)
history=$(git log -1 --full-history --format=%H "$range" -- .harness-run)
if [ -n "$tracked$history" ]; then
  echo "Remove local reports from the index and outgoing commits." >&2
  exit 1
fi
git diff --check
git diff --cached --check
for tool in actionlint gitleaks go node; do require "$tool"; done
actionlint
gitleaks git --config .gitleaks.toml --no-banner --redact --log-opts=HEAD .
gitleaks git --config .gitleaks.toml --no-banner --redact --staged .
node --check internal/dashboard/static/app.js
sh -n install.sh
bash -n scripts/build-macos-app.sh
[ "${1:-}" != --preflight ] || exit 0

go vet ./...
GOOS=windows go vet ./...
go test -timeout 30m ./...
case ${1:-} in
  --macos)
    require swift
    swift build --package-path desktop/macos
    swift test --package-path desktop/macos
    ;;
  --live)
    require docker
    docker compose version
    # Only run disposable integration cases, never the whole live suite.
    tests=TestLiveDashboardProxyIntegration
    if [ -f internal/dashboard/idle.go ]; then tests="$tests TestLiveIdleWake"; fi
    available=$(go test -list '^TestLive' ./internal/cli)
    for name in $tests; do
      echo "$available" | grep -Fxq "$name" || { echo "Missing live test $name" >&2; exit 1; }
    done
    for name in $tests; do
      STACKFORK_LIVE=1 go test -count=1 -timeout 10m ./internal/cli -run "^$name$"
    done
    ;;
esac
