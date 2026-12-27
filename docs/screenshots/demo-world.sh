#!/bin/bash
# Builds the isolated demo world behind docs/demo.gif and docs/screenshots/*.
# Run from the repository root, with one step or more:
#
#   export DEMO_TMP=/tmp/sf-demo               # a short path for a new directory
#   docs/screenshots/demo-world.sh build       # create + learn + verify
#   . $DEMO_TMP/env.sh                         # wrappers: stackfork, sfs
#   docs/screenshots/demo-world.sh start       # both projects running
#   docs/screenshots/demo-world.sh dashboard   # dashboard on :8765
#   docs/screenshots/demo-world.sh newcomer    # one more on :8766, as after the install: no folder, nothing set up
#   docs/screenshots/demo-world.sh traffic     # requests to each app for 15 minutes, for the charts
#   docs/screenshots/demo-world.sh reset       # remove the environments and the branches (keeps the projects)
#   docs/screenshots/demo-world.sh destroy     # everything, proxy included
#
# Needs Go, Docker, Git, curl and Node.js with npm (network for `npm ci`). Nothing outside
# DEMO_TMP is touched: own state dir, own config dir, own proxy container (sf-demo-proxy-N,
# on port 8099). It never uses the real stackfork state, port 26607 or proxy.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
T="${DEMO_TMP:?set DEMO_TMP to a short path for a new directory, such as /tmp/sf-demo}"
if [ -d "$T" ]; then T="$(cd "$T" && pwd -P)"; fi
PORT=8765

# Only a directory that build made is a world. No other step writes or deletes in another one.
load() {
  [ "$(cat "$T/.demo-world" 2>/dev/null || true)" = "$T" ] || { echo "$T is not a demo world: run build first" >&2; exit 1; }
  # shellcheck source=/dev/null
  . "$T/env.sh"
}

quiet() { # a command that says something only when it fails
  "$@" >"$T/last.log" 2>&1 || { echo "failed: $*" >&2; tail -20 "$T/last.log" >&2; return 1; }
}

build() {
  local docker
  [ -z "$(ls -A "$T" 2>/dev/null || true)" ] || { echo "$T is not empty: run destroy, or set DEMO_TMP to another path" >&2; exit 1; }
  docker="$(command -v docker)"
  mkdir -p "$T"
  T="$(cd "$T" && pwd -P)"
  echo "$T" >"$T/.demo-world"
  # the proxy has a number from the path, so the one of another world is not in the way
  cat >"$T/env.sh" <<EOF
export T="$T"
export STACKFORK_CONFIG_DIR="\$T/config" STACKFORK_PROXY_NAME=sf-demo-proxy-$(printf %s "$T" | cksum | cut -d' ' -f1)
export PATH="\$T/bin:\$PATH"
export GIT_AUTHOR_NAME=demo GIT_AUTHOR_EMAIL=demo@example.com GIT_COMMITTER_NAME=demo GIT_COMMITTER_EMAIL=demo@example.com
sfs() { command stackfork --state-dir "\$T/state" "\$@"; }
EOF
  mkdir "$T"/{bin,config,state,code}
  # The real docker, with the disk of a made-up machine. What frees that disk would free the real one.
  cat >"$T/bin/docker" <<EOF
#!/bin/sh
case "\$*" in
  "system df"*|"run --rm "*" df -Pk /") exec node "$repo/docs/screenshots/demo-disk.js" "$docker" "$T/state" "\$@" ;;
  *" prune"|*" prune "*|"volume ls "*dangling*) echo "the disk of the demo is made up: there is nothing to free" >&2; exit 1 ;;
esac
exec "$docker" "\$@"
EOF
  chmod +x "$T/bin/docker"
  (cd "$repo" && go build -buildvcs=false -o "$T/bin/stackfork" ./cmd/stackfork)
  load
  sfs config set roots "$T/code" >/dev/null
  cd "$T/code"

  # acme-web: app in a container + Postgres (examples/node-postgres)
  mkdir acme-web
  cp "$repo"/examples/node-postgres/{Dockerfile,docker-compose.yml,package.json,server.js} acme-web/
  # with two variables more, that a branch can change
  awk '{ sub("build: examples/node-postgres", "build: ."); print }
    /DATABASE_URL:/ { print "      INVOICE_CURRENCY: USD"; print "      LOG_LEVEL: info" }' \
    acme-web/docker-compose.yml >compose.new && mv compose.new acme-web/docker-compose.yml
  (cd acme-web && git init -q -b main && git add -A && git commit -qm init)

  # acme-api: hybrid, Postgres in Compose + Vite on the host (examples/vite-api)
  mkdir acme-api
  cp "$repo"/examples/vite-api/{docker-compose.yml,index.html,package.json,package-lock.json,vite.config.js} acme-api/
  sed -i.bak 's#vite-api-example#acme-api#' acme-api/package.json && rm acme-api/*.bak
  printf 'node_modules\n' >acme-api/.gitignore
  (cd acme-api && npm ci --no-audit --no-fund --silent && git init -q -b main && git add -A && git commit -qm init)

  # acme-docs: a plain repo that is never learned (the "Set up" dialog frame)
  mkdir acme-docs
  printf '{\n  "name": "acme-docs",\n  "private": true,\n  "scripts": { "dev": "vite" }\n}\n' >acme-docs/package.json
  printf '<!doctype html>\n<title>Acme docs</title>\n<h1>Acme docs</h1>\n' >acme-docs/index.html
  printf '# Acme docs\n\nUser guides for Acme.\n' >acme-docs/README.md
  (cd acme-docs && git init -q -b main && git add -A && git commit -qm init)

  quiet sfs proxy up --port 8099

  # --- acme-web: learn, record the plan, verify as the person ---
  cd "$T/code/acme-web"
  sfs learn >/dev/null
  sfs learn record step --id prepare --kind prepare --args -f,docker-compose.yml >/dev/null
  sfs learn record step --id up --kind compose-up >/dev/null
  sfs learn record step --id seed --kind exec --service db --once data \
    --cmd "psql -U postgres app -c \"INSERT INTO visits (visited_at) SELECT now() - g * interval '7 minutes' FROM generate_series(1,120) g\"" >/dev/null
  sfs learn record step --remove prepare >/dev/null   # re-add before "up"
  sfs learn record step --id prepare --kind prepare --args -f,docker-compose.yml --before up >/dev/null
  sfs learn record entry --service app --port 3000 >/dev/null
  sfs learn record reload app rebuild >/dev/null
  quiet sfs prepare -f docker-compose.yml             # a draft starts only when it is prepared
  quiet sfs start-env                                 # verify asks for a start with this plan
  sfs learn verify --check "database identity" --check "app readiness" \
    --confirm "yes, the plan starts the app and its database" >/dev/null
  git add -A && git commit -qm "Record the stackfork startup plan"

  # --- acme-api: hybrid plan with a host step, trusted by the person ---
  cd "$T/code/acme-api"
  sfs learn >/dev/null
  sfs learn record step --id up --kind compose-up >/dev/null
  sfs learn record step --id prepare --kind prepare --args -f,docker-compose.yml --before up >/dev/null
  sfs learn record step --id seed --kind exec --service db --once data \
    --cmd "psql -U postgres app -c \"CREATE TABLE IF NOT EXISTS visits (id SERIAL PRIMARY KEY, visited_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO visits (visited_at) SELECT now() - g * interval '5 minutes' FROM generate_series(1,48) g\"" >/dev/null
  sfs learn record step --id app --kind host --name app --modes hybrid --depends-on db \
    --cmd "npx vite --port {{port}} --strictPort" >/dev/null
  (cd "$T/code" && sfs config set-mode acme-api hybrid >/dev/null)
  sfs learn record reload app hot >/dev/null
  sfs plan --mode hybrid --trust >/dev/null           # the person trusts the host step
  quiet sfs prepare -f docker-compose.yml
  quiet sfs start-env --mode hybrid
  sfs learn record entry --service app >/dev/null     # its port exists since the start
  sfs learn verify --check "database identity" --check "app readiness" \
    --confirm "yes, the plan runs the app on the host against the isolated database" >/dev/null
  git add -A && git commit -qm "Record the stackfork startup plan"

  reset
  echo "demo world ready in $T (nothing runs, proxy up on :8099)"
}

# stackfork removes the containers, the volumes and the images of an environment of this
# world, and nothing that is not its own. One that it cannot remove stops this script.
reset() {
  load
  local dir w b
  for dir in "$T"/state/sf-*/; do
    [ ! -d "$dir" ] || quiet sfs down --instance "$(basename "$dir")" --volumes --forget
  done
  for w in "$T"/code/acme-web/.worktrees/*/; do
    [ ! -d "$w" ] || git -C "$T/code/acme-web" worktree remove --force "$w"
  done
  for b in feature-invoices fix-login chore-deps docs-readme; do
    git -C "$T/code/acme-web" branch -qD "$b" 2>/dev/null || true
  done
}

older() { # branch, days: a branch of acme-web with a commit of that age
  local at c
  at="$(($(date +%s) - $2 * 86400)) +0000"
  c="$(cd "$T/code/acme-web" && GIT_AUTHOR_DATE="$at" GIT_COMMITTER_DATE="$at" git commit-tree -p main -m "$1" 'main^{tree}')"
  git -C "$T/code/acme-web" branch "$1" "$c"
}

start() {
  load
  local kv
  cd "$T/code/acme-web"
  quiet sfs start-env
  quiet sfs worktree add . feature-invoices --from main
  quiet sfs worktree add . fix-login --from main
  cd "$T/code/acme-web/.worktrees/feature-invoices"
  quiet sfs start-env
  for kv in FEATURE_INVOICES=true LOG_LEVEL=debug INVOICE_CURRENCY=EUR; do # the "3 overrides" of this branch
    quiet sfs env set app "$kv"
  done
  # one more branch, stopped, and two older ones that nobody checked out: for the list and Start a branch
  cd "$T/code/acme-web/.worktrees/fix-login"
  quiet sfs start-env
  quiet sfs down
  older chore-deps 3
  older docs-readme 6
  cd "$T/code/acme-api"
  quiet sfs start-env --mode hybrid
  sfs list
}

# The number of the process of a dashboard, and only while it is one of this world.
pid_of() {
  local pid
  pid="$(cat "$T/$1.pid" 2>/dev/null || true)"
  case "$(ps -o command= -p "${pid:-0}" 2>/dev/null || true)" in "$T/bin/stackfork "*) echo "$pid" ;; esac
}

# The home of a dashboard is the demo world, so its pages say ~/code/acme-web. Docker keeps its own settings.
serve() ( # name, port, state directory
  if [ -n "$(pid_of "$1")" ]; then
    echo "$1 runs already: http://127.0.0.1:$2"
    exit
  fi
  export DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$T"
  cd "$T"
  nohup "$T/bin/stackfork" --state-dir "$3" dashboard --port "$2" >"$T/$1.log" 2>&1 &
  echo $! >"$T/$1.pid"
  while kill -0 $! 2>/dev/null; do
    if grep -q "listening on http://127.0.0.1:$2" "$T/$1.log"; then
      echo "$1: http://127.0.0.1:$2"
      exit
    fi
    sleep 0.2
  done
  echo "$1 did not start:" >&2
  tail -5 "$T/$1.log" >&2
  exit 1
)

dashboard() { load; serve dashboard "$PORT" "$T/state"; }

newcomer() { load; STACKFORK_CONFIG_DIR="$T/new/config" serve newcomer $((PORT + 1)) "$T/new/state"; }

traffic() {
  load
  local end=$((SECONDS + 900)) app
  while [ $SECONDS -lt $end ]; do
    for app in acme-web acme-web-feature-invoices acme-api; do
      curl -s -o /dev/null "http://$app.localhost:8099/" || true
      sleep 0.2
    done
  done
}

destroy() {
  load
  local p pid
  for p in dashboard newcomer; do
    pid="$(pid_of "$p")"
    [ -z "$pid" ] || kill "$pid"
  done
  if [ -x "$T/bin/stackfork" ]; then # a build can fail before
    reset
    quiet sfs proxy down
  fi
  rm -rf "$T"
}

[ $# -gt 0 ] || { echo "usage: $0 build|start|dashboard|newcomer|traffic|reset|destroy ..." >&2; exit 2; }
for step in "$@"; do "$step"; done
