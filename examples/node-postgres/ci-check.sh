#!/bin/bash
# Runs this example's quick start with the stackfork on PATH and real Docker:
# learn once, start two worktrees, and check that each one counts its own
# visits. It copies the example into a temporary Git repository, so it never
# changes the checkout it runs from. Run it from any directory.
set -euo pipefail

for tool in curl docker git python3 stackfork; do
  command -v "$tool" >/dev/null 2>&1 || { echo "Install $tool to run this check." >&2; exit 1; }
done
stackfork_bin="$(command -v stackfork)"
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
composefile="examples/node-postgres/docker-compose.yml"

# Ignore the caller's Git repository (a hook sets GIT_DIR) and Git settings,
# and every stackfork setting. HOME and DOCKER_* stay: the Docker client needs
# them to find its context, credentials and plugins.
# shellcheck disable=SC2046 # a list of variable names
unset $(git rev-parse --local-env-vars)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
for name in ${!STACKFORK_@}; do unset "$name"; done

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# Every step must reach the same Docker, and cleanup most of all. An explicit
# DOCKER_HOST or DOCKER_CONTEXT stays as it is. Without one, keep the current
# context by name, so "docker context use" in another terminal changes nothing.
# The messages here leave out the address: it can hold a user name or a password.
selected="$(docker context inspect --format '{{.Name}} {{.Endpoints.docker.Host}}' 2>/dev/null)" ||
  fail "Docker could not read its current context."
case "${selected#* }" in
  unix://* | npipe://*) ;;
  *) fail "This check only uses a local Docker. Select a local context first." ;;
esac
if [ -z "${DOCKER_HOST:-}${DOCKER_CONTEXT:-}" ]; then
  export DOCKER_CONTEXT="${selected%% *}"
fi

# The same context or socket can lead to another Docker later. The ID tells.
engine_id() {
  docker info --format '{{.ID}}' 2>/dev/null
}
engine="$(engine_id)" || engine=""
[ -n "$engine" ] || fail "Docker does not answer. Start it, then run this check again."

scratch="$(mktemp -d)"
state="$scratch/state"
legacy_state="$scratch/legacy-state"
export STACKFORK_CONFIG_DIR="$scratch/config"
# No container has this name, so the check never reloads a proxy that
# already runs on this machine.
export STACKFORK_PROXY_NAME="stackfork-proxy-check-${scratch##*.}"

projects="" # prepared here, so cleanup must remove them
passed=""   # set by the last check, reported after the cleanup

sf() {
  "$stackfork_bin" --state-dir "$state" --legacy-state-dir "$legacy_state" "$@" </dev/null
}

cleanup() {
  status=$?
  trap - EXIT
  trap : HUP INT TERM # an interrupted removal counts as a failed one
  set +e
  failed=""
  for p in $projects; do
    # On another Docker, down finds nothing, succeeds and forgets the stack.
    if [ "$(engine_id)" != "$engine" ]; then
      echo "The Docker that has $p does not answer, or another one took its place." >&2
      failed="$failed $p"
    elif ! sf --instance "$p" down --volumes --forget; then
      failed="$failed $p"
    fi
  done
  if [ -n "$failed" ]; then
    recovery_steps >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf "$scratch"; then
    {
      echo
      echo "No stack is left, but this check could not delete its folder. Fix the error above, then run:"
      printf '  rm -rf %q\n' "$scratch"
    } >&2
    [ "$status" -ne 0 ] || status=1
  elif [ "$status" -eq 0 ] && [ -n "$passed" ]; then
    echo "PASS: two worktrees of node-postgres ran side by side with their own ports and data"
  fi
  exit "$status"
}

# recovery_steps prints how to remove the stacks in $failed by hand.
recovery_steps() {
  context=""
  [ -n "${DOCKER_HOST:-}" ] || context="$(printf 'DOCKER_CONTEXT=%q ' "$DOCKER_CONTEXT")"
  echo
  echo "Cleanup failed. These stacks can still have containers and data:$failed"
  echo "Their state is in $scratch. Do not delete it yet."
  echo "Fix the error above. Set the same DOCKER_* variables as for this run, if you set any."
  echo "First check that you reach the same Docker. This must print $engine:"
  printf "  %sdocker info --format '{{.ID}}'\n" "$context"
  echo "Only then run:"
  for p in $failed; do
    printf '  %sSTACKFORK_CONFIG_DIR=%q STACKFORK_PROXY_NAME=%q %q --state-dir %q --legacy-state-dir %q --instance %q down --volumes --forget\n' \
      "$context" "$STACKFORK_CONFIG_DIR" "$STACKFORK_PROXY_NAME" "$stackfork_bin" "$state" "$legacy_state" "$p"
  done
  echo "When every command succeeds, delete the folder:"
  printf '  rm -rf %q\n' "$scratch"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# require_none PROJECT WHAT ARGS... runs a docker list command and stops
# unless it succeeds and finds nothing.
require_none() {
  owner="$1" what="$2"
  shift 2
  found="$(docker "$@")" || fail "could not list the $what of $owner, so this check leaves it alone"
  [ -z "$found" ] || fail "Docker already has $what of $owner, so this check leaves it alone"
}

# require_unused PROJECT stops when Docker already has something with the label
# or the names of the project. Startup could replace it and cleanup could
# delete it. A name filter also matches a part of a name, which only makes
# this stricter.
require_unused() {
  label="label=com.docker.compose.project=$1"
  require_none "$1" containers ps -aq --filter "$label"
  require_none "$1" containers ps -aq --filter "name=$1-"
  require_none "$1" volumes volume ls -q --filter "$label"
  require_none "$1" volumes volume ls -q --filter "name=$1_"
  require_none "$1" networks network ls -q --filter "$label"
  require_none "$1" networks network ls -q --filter "name=$1_"
  require_none "$1" images image ls -aq --filter "$label"
  require_none "$1" images image ls -q --filter "reference=$1-*:dev"
}

# prepare_stack ROOT HOSTNAME prepares a checkout and sets $project.
prepare_stack() {
  sf --root "$1" prepare -f "$composefile" --hostname "$2"
  project="$(sf --root "$1" where | python3 -I -c 'import json, sys; print(json.load(sys.stdin)["project"])')"
  require_unused "$project" # before cleanup can touch it
  projects="$projects $project"
}

# app_port PROJECT prints the host port that Docker published for the app.
app_port() {
  sf --instance "$1" status | python3 -I -c '
import json, sys
rows = [json.loads(line) for line in sys.stdin if line.strip()]
ports = {p["PublishedPort"] for r in rows if r["Service"] == "app"
         for p in r["Publishers"] if p["TargetPort"] == 3000}
if len(ports) != 1:
    sys.exit("expected one published port for app:3000, got %s" % sorted(ports))
print(ports.pop())'
}

# wait_for_app PROJECT waits until the app listens. Every HTTP request counts
# as a visit, so this only opens a TCP connection. It does that inside the
# container, because Docker can accept a connection on the published port
# before the app listens.
connect_js='
const s = require("node:net").connect(3000, "127.0.0.1");
s.setTimeout(2000, () => { console.error("no answer in 2 seconds"); process.exit(1); });
s.on("connect", () => process.exit(0));
s.on("error", (e) => { console.error(e.message); process.exit(1); });
'
wait_for_app() {
  deadline=$((SECONDS + 60))
  while :; do
    if last="$(sf --instance "$1" exec app node -e "$connect_js" 2>&1)"; then
      return 0
    fi
    [ "$SECONDS" -lt "$deadline" ] || break
    sleep 1
  done
  echo "Last answer: $last" >&2
  sf --instance "$1" logs app --tail 50 >&2 || true
  fail "the app of $1 did not listen within 60 seconds"
}

# visit PORT sends exactly one request and prints the count. No retry, no
# .curlrc (-q must come first) and no HTTP proxy.
visit() {
  body="$(curl -q --silent --show-error --fail --noproxy '*' --max-time 10 "http://127.0.0.1:$1/")" || return
  printf '%s' "$body" | python3 -I -c 'import json, sys; print(json.load(sys.stdin)["visits"])'
}

# The sample has the same paths as this repository, and only the files that
# the example needs. Its recorded .stackfork folder stays out, so learn has to
# do its part as in a fresh clone.
sample="$scratch/sample"
root1="$scratch/worktree-1"
root2="$scratch/worktree-2"
mkdir -p "$sample/examples/node-postgres"
for file in Dockerfile docker-compose.yml package.json server.js; do
  cp "$script_dir/$file" "$sample/examples/node-postgres/"
done
git init -q --template= "$sample"
git -C "$sample" add examples
git -C "$sample" -c user.name="Example check" -c user.email=check@example.invalid \
  commit -q -m "Add the node-postgres example"
git -C "$sample" worktree add -q -b worktree-1 "$root1"
git -C "$sample" worktree add -q -b worktree-2 "$root2"

# Once per repository: both worktrees use what the main checkout learned.
sf --root "$sample" learn

prepare_stack "$root1" node-postgres-ci-1.localhost
project1="$project"
sf --instance "$project1" up --build --wait-timeout 120

prepare_stack "$root2" node-postgres-ci-2.localhost
project2="$project"
sf --instance "$project2" up --build --wait-timeout 120

[ "$project1" != "$project2" ] || fail "both worktrees got the project $project1"
port1="$(app_port "$project1")"
port2="$(app_port "$project2")"
[ "$port1" != "$port2" ] || fail "both worktrees got the port $port1"

wait_for_app "$project1"
wait_for_app "$project2"

first="$(visit "$port1")"
other="$(visit "$port2")"
second="$(visit "$port1")"
[ "$first $other $second" = "1 1 2" ] ||
  fail "expected the counts 1, 1 and 2 (worktree 1, worktree 2, worktree 1), got $first, $other and $second"

passed=1 # cleanup reports it
