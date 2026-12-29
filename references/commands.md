# Command reference

A compact cheat sheet, one section per subcommand. `stackfork help` (or bare `stackfork`) prints the same list; `stackfork <command> --help` prints that command's own flags. Every flag named here is checked against the real `flag.FlagSet` by `TestCommandsMdMatchesRealFlagSets` (`internal/cli/commands_md_test.go`), so it can't silently drift.

Global flags, accepted anywhere (before or after the command): `--root DIR`, `--state-dir DIR`, `--legacy-state-dir DIR`, `--npmrc PATH`, `--secret NAME=REF` (REF is `env:VAR` or `npmrc:PATH#HOST` only; `keychain:` and `op://` come from `secret map`), `--profile-dir DIR`, `--instance NAME`. `--instance NAME` (up, down, restart, start, stop, status, urls, logs, exec, run, env, open, host, seed, runs) addresses any prepared instance from any directory; `stackfork list` shows the names. A relative `-f`/`--env-file` resolves against `--root` (the checkout), not the directory you happen to run `stackfork` from.

### prepare
Isolate this checkout+branch's copy of the Compose stack.
Flags: `-f`/`--file`, `--env-file`, `--force`, `--hostname`, `--reassign-ports`, `--random-ports`
`prepare` and `up` refuse a checkout whose repository was never learned (no knowledge file, adapter, instance or profile reference): `<repo> has not been learned yet: run stackfork learn first`. A draft (learn ran, not verified) is allowed, and `up` on an existing instance is never blocked. `--force` overrides the refusal with a warning (people only: the guard blocks it for agents, who run `stackfork learn`).
```sh
stackfork --root .worktrees/pr630 prepare -f .agent-dev/nuxt.compose.yaml --env-file .agent-dev/runtime.env
```

Recipe gap: in a linked worktree, `prepare` compares its Compose files with the files the main checkout's last prepare used. When one is missing, it prints one `warning:` line on stderr that names both lists and the fix (`stackfork --root WORKTREE reset --from-main`) and goes on; the exit code stays 0. `start-env` and `reset` repeat the line in their `prepare` step log, the reset confirmation shows it, and the dashboard shows it on the worktree's card. A worktree with extra files and nothing missing has no gap, and a main checkout that was never prepared gives nothing to compare with.

Dependency caches across restarts: `prepare` turns an anonymous volume on a dependency or build-cache folder (`node_modules`, `.nuxt`, `.next`, `.output`, `vendor`, `.venv`, `target`, ...) into a named volume of that instance (`<project>_<service>_<path>`). A `down` then `up` reuses it, so an install inside the container only fetches what changed instead of everything. `down --volumes` and `prune` remove it like any other volume. Run `prepare` again for an existing instance to pick this up.

### up
Start the prepared stack.
Flags: `--build`, `--force`, `--mode`, `--profile`, `--service`, `--wait-timeout`
`--build` rebuilds images first. `--profile NAME` and `--service NAME` are repeatable: they enable a Compose profile and limit the start to those services. The dashboard's Start, `start-env` and `resume` enable the profiles of the last whole-stack `up` again, until `down`. `--wait-timeout SECONDS` (default 180) bounds the wait for healthy services. `--force` overrides the never-learned refusal (people only).
If Compose fails with `endpoint with name X already exists in network N` (Docker keeps these after a crash or a full disk) and N is one of this project's networks and X is not a running container, `up` force-disconnects X, prints a note and retries once.
`--mode container|hybrid` names the plan mode that decides whether this `up` runs the one-time seed (default: the configured mode); `start-env` sets it.
A container that already runs keeps the secret files it started with: Compose does not recreate it when only a value changed, and stackfork keeps no record of values to compare. When a service that lists a secret already runs, `up` prints a note with the fix: `stackfork stop SERVICE && stackfork start SERVICE`. `up`, `up --build` and `restart` do not deliver a new value to a mounted secret file. This is about files under `/run/secrets`. A value mapped as `${VAR}` in `environment:` is part of the container configuration, and a changed one makes `up` recreate the container.
```sh
stackfork up --build --wait-timeout 120
```

### down
Stop it (data kept unless `--volumes`, which removes the volumes of the snapshot and every other one with the label of this instance, such as one that only an older snapshot had; one that comes meanwhile stays, and the command fails).
Flags: `--volumes`, `--forget`, `--instance`
`--forget` (needs `--volumes`, else exit 2) removes the instance's state directory after a successful `down --volumes`, so it leaves the list; the next Start prepares it again. The images that stackfork built for it (`<project>-<service>:dev`) go too, except one that a container still uses. When the snapshot is damaged or gone, it goes by the labels: the containers that stackfork made, the volumes and the networks of the instance. It fails while a run or another command, such as `clone-db`, uses the instance. The secret references the manifest recorded stay in `kept-secrets.json` in that directory (references only, never values) while the checkout exists, and the next prepare of the same checkout and branch records them again; `gc` and `prune` keep them the same way. **Remove** in the dashboard does the same. The guard blocks `--forget` for agents. Every `down` also force-disconnects leftover endpoints of this project's networks (label `com.docker.compose.project`) whose container is gone, and removes the network.
```sh
stackfork down --volumes
```

### status
Machine-readable (JSON lines) state of every service. A service with a learned reload mode gets an optional `reload` field (`hot`, `restart` or `rebuild`). An unhealthy or exited service gets an optional `hint` field and a `try stackfork restart <service>` line on stderr; a down proxy with routes gets a warning on stderr.
```sh
stackfork status
```

### urls
This instance's URLs. The recorded entry (`App: ...`) and the named links come first, then the endpoint lines; an entry that is only guessed is marked `guessed` with the `learn record entry` command, and a recorded target the stack lacks is a warning on stderr.
```sh
stackfork urls
```

### where
Resolve the current checkout+branch to its instance (project, state dir, hostname, configured profiles).
```sh
stackfork where
```

### list
Every instance across every checkout. STATE says how each one reads, with the reason in parentheses. The dashboard and the macOS menu show the same decision.
Flags: `--json`
```sh
stackfork list --json
```

| STATE | When |
|---|---|
| `running` | Everything that the last start selected runs. An unhealthy service is only the reason: `running (db is unhealthy)`. |
| `partial` | Something that the instance needs is down or does not answer: `partial (db is down)`. |
| `starting`, `resetting` | A run is in progress: `starting (step 3 of 6)`. The dashboard offers Start and Stop again when it ends. |
| `sleeping` | Auto sleep stopped it. |
| `changing state` | A sleep or a wake is in progress. |
| `not confirmed` | A sleep or a wake ran out of time and nothing confirmed the result. |
| `stopped` | Nothing runs. |
| `unknown` | Docker does not answer and nothing proves that the instance is stopped. |
| `checkout missing`, `branch missing` | The folder or the branch is gone. Run `stackfork gc`. |

These do not make an instance `partial`: a command that finished, a local app that a person stopped, a service that hybrid mode replaces, and a service of a profile that the last start did not ask for.
A failed operation shows beside the state: `stopped (start failed)`.

In `--json`, `view` has the decision: `state`, `tone`, `glyph`, `label`, `reason`, `detail`, `problem`, `live`, `blocked` and `actions`, the one to offer first. `lane` is the colour of the branch in the dashboard, 1 to 4. The branch that the others fork from has none. `repo` is the path of the main checkout. The top-level `state` only adds up the services: `running`, `partial`, `stopped`, `unknown`, `missing-checkout` or `missing-branch`.

### run
Run a one-off command in a fresh container (no dependency conflict with anything already running).
```sh
stackfork run app npm test
```
Like `start SERVICE`, `run` first runs the `secrets` step when SERVICE lists a secret: it prints one line per problem with its fix, before any Compose call. A service that lists no secret skips the step.

### exec
Run a command in an already-running container.
```sh
stackfork exec db psql -U postgres app
```

### restart / start / stop
Restart, start or stop one or more services.
```sh
stackfork restart app
stackfork restart app db
```

### logs
Recent (or following) logs for a service, secrets redacted.
Flags: `--tail`, `--follow`
```sh
stackfork logs app --tail 200 --follow
```

### learn
Scan a project and record/verify what you learned (`.stackfork/knowledge.json`).
Sub-forms: `learn` (scan), `learn record answer <question> <answer>`, `learn record gotcha <problem> <fix>`, `learn record recipe --prepare ... --up ... [--migrate ...] [--seed-once ...|none] [--seed-service ...] [--login ...]` (an alias that writes steps and marks the plan recorded; a seed step the scan proposed stays in the recorded plan, so it will run, until you record `--seed-once none`), `learn record step --id ID --kind K [--cmd ...] [--service ...] [--once data|schema|deps|none] [--on host|container] [--modes a,b] [--exclude a,b] [--name ...] [--dir ...] [--port-env A,B] [--depends-on A,B] [--port N] [--args A,B] [--text ...] [--before ID]` (`--once deps` runs on the first start and when the lockfiles change; a host step also runs when `node_modules` is missing) or `--remove ID`, `learn record stop-cascade on|off` (sets `plan.stop_cascade`; with it on, stopping a service or host app also stops the host apps that depend on it, per `depends_on`), `learn record entry --service S [--port N] [--path P]` or `--none` or `--remove` (the app's entry: a Compose service and its container port, or a host app, whose `--port` defaults to its allocated port; checked against the prepared instance), `learn record link NAME (--path P | --service S [--port N] [--path P])` or `--remove NAME` (a named quick link: a path on the entry, or another service of the stack or a host app, whose `--port` is optional; a path is relative and starts with one `/`), `learn record reload SERVICE|HOSTAPP hot|restart|rebuild [--note TEXT]` (how an edit reaches the app: live, after a restart, or after a rebuild; shown as a chip in the dashboard; `learn verify` warns while the entry app's mode is unconfirmed), `learn record secret NAME [--hint TEXT]` or `--remove NAME` (declares a secret NAME the project needs, with a hint for the person; names only, never a reference or a value, which stay in the machine config), `learn record live-watch PATH --action rebuild|prepare|migrate [--service S]` or `--remove PATH` (a live-mode watch override; `rebuild` needs `--service`; PATH is relative to the checkout), `learn record live-ignore PATH` or `--remove PATH` (stop watching a default path), `learn record fact migration-dir PATH` or `--remove PATH` (a migration directory the scan missed), `learn verify --check ... --confirm ...` (needs a prepared instance for the checkout, a recorded entry or `none`, and, with an entry, a running instance: the entry and each link are probed once; it also writes the plan's `prepare` step from the instance's recipe; see `references/learning.md`)
```sh
stackfork learn
stackfork learn record entry --service nginx --port 80 --path /app
stackfork learn record link Email --service smtp4dev --port 80
stackfork learn record secret NPM_TOKEN --hint "GitHub Packages read token"
stackfork learn verify --check "database identity" --check "app readiness" --confirm "yes, it works"
```

### plan
Print the startup plan (`.stackfork/knowledge.json`; the checkout's own, else the main checkout's, else the newest verified one of another worktree, noted on stderr) for a mode: each step with its state (proposed, recorded, verified), the steps skipped in this mode, and whether this machine trusts the host steps. `--trust` records that trust (host and prepare steps) without prompting; agents are blocked from running it. Trust is needed only when the mode runs a host step; its hash covers all host and prepare steps (a new step field needs a new trust) and it is stored once for each main checkout, so worktrees with different host steps invalidate each other. The dashboard's Trust button shows every field in a native dialog. Host steps print `port: unknown` when no port was detected. When the checkout has no recorded plan steps (no `knowledge.json`, or a plan without steps), `plan` prints the derived plan instead of failing: the steps a `start-env` would run, from the same code, each with its source (`implicit`, `adapter .stackfork/dev.compose.yaml`, `recipe of PROJECT`, `auto-detected: ...`), under the label `derived — not recorded; run learn to record it`. A start that would be refused prints `start-env would refuse this checkout: REASON` instead of steps. Showing it changes nothing: it writes no file and runs no plan step, no Docker and no host plan command; only read-only git queries run. The refusal it reports is the one `start-env` prints, which `start-env --force` can override for a project that only needs learn. `plan` exits 0 for a derived plan (before, a checkout without `knowledge.json` exited with an error); a `knowledge.json` that cannot be read is still an error. `--json` adds `"derived": true`, `prepare_from`, `refusal`, `gap` and a `source` on each step. Host and host exec steps whose `cmd` has placeholders (`{{port}}`, `{{url}}`, `{{hostname}}`, `{{APP.port}}`, `{{APP.url}}`, `{{service.NAME.port}}`, `{{service.NAME.url}}`) print as written; `--expand` adds an `expanded:` line with the values for the current checkout (`expanded` and `expand_error` in `--json`). It allocates nothing: a host app with no port yet shows the reason. The trust hash covers the text as written.
Flags: `--mode`, `--json`, `--trust`, `--expand`
```sh
stackfork plan --mode hybrid
stackfork plan --json
stackfork plan --trust
stackfork plan --expand
```

### env
Print this instance's env vars, for a host-run app - `eval "$(stackfork env)"`.
`--format powershell` prints `$env:NAME = '…'` lines for PowerShell, with each value single-quoted.
Flags: `--format` (`shell`, the default, `dotenv` or `powershell`), `--with-passwords`
```sh
eval "$(stackfork env)"
stackfork env --format dotenv > .env.local
```

Env overrides (per instance, never in the repository): `env set SERVICE NAME=VALUE`, `env unset SERVICE NAME`, `env overrides [SERVICE] [--json]` and `env overrides --clear [SERVICE]`. SERVICE is a Compose service of the prepared snapshot or a host app; any other name fails and lists the valid ones. A name that is both (a host step `app` next to a service `app`) is the one that runs in the instance's mode: the host app in hybrid mode, the container in container mode. Overrides live in `env-overrides.json` (mode 0600) in the instance's state directory and win over the project's `env_file` and `environment` values. For a container, `Execute` passes a derived second Compose file, `compose.env-overrides.json`, after the snapshot, so the snapshot and its `config_sha256` never change; for a host app they are added after the instance's environment block. `set`, `unset` and `--clear` then apply the change as a run of command `env` with one step per service: a running container is recreated alone (`up -d --no-deps --wait SERVICE`), a stopped container is recreated without starting it (`--no-start`), a running host app is restarted, and a service with no container or a host app that is not running keeps the override for its next `up` or start. When another run (an `up`, say) uses the instance, the command waits up to 2 minutes; then it exits non-zero with `stored, not applied yet` and the value stays stored. `--no-restart` stores the change and applies nothing; `--clear` takes it too. The file survives `up`, `down` and `reset` (`reset` prints `keeping N env overrides`; `reset --clear-env` drops them) and goes with `down --volumes --forget`. A secret-like name (`*_TOKEN`, `*_SECRET`, `*_PASSWORD`, `*_PASSWD`, `*_KEY`, `*_CREDENTIALS`, a bare `TOKEN`, `SECRET` or `PASSWORD`, or a secret of the instance) is refused with a pointer to `stackfork secret`; `set --allow-secret` stores it anyway, and its value is then masked (`"value": null, "masked": true` in `--json`) and redacted in run output. Agents may run `set`, `unset` and `overrides`; the guard blocks `set --allow-secret`, `overrides --clear` and `reset --clear-env`. A value is at most 4096 bytes with no NUL or newline; a name matches `[A-Za-z_][A-Za-z0-9_]*`. `env overrides --json` prints `{"count": N, "services": [{"service", "kind": "container|host|unknown", "overrides": [{"name", "value", "masked"}]}]}`.
```sh
stackfork env set web ENABLE_GUEST_ACCESS=true
stackfork env unset web ENABLE_GUEST_ACCESS --no-restart
stackfork env overrides --json
```

### open
Open this instance's app URL in the browser (the recorded entry, the portless one when the proxy routes it); `--print` only prints it. Add a NAME to open a named link (`stackfork open email`) or `app`, then a service's URL (`stackfork open mailpit`); names match without regard to case.
Flags: `--print`
```sh
stackfork open --print
stackfork open mailpit --instance sf-310-parsed-report-8d0cca37ec66
```

### guard
Pre-tool-use hook handler for Claude Code, Codex and Copilot CLI: reads the tool's hook JSON on stdin and blocks (exit 2, or a Copilot deny on stdout) only a dev server (`bun|npm|pnpm|yarn dev|start|serve`, `nuxt dev`, `vite`, `next dev`, `nodemon`) or a raw `docker compose up/start` started directly inside a stackfork-managed checkout. Everything else, and anything it cannot parse, is allowed. Install it with `stackfork hooks install`.
Flags: `--tool` (`claude`, the default, `codex` or `copilot`)
```sh
echo '{"cwd":"/repo","tool_name":"Bash","tool_input":{"command":"bun run dev"}}' | stackfork guard
```

### host
The sanctioned way to run an app on the host in a managed checkout: `stackfork host NAME [--port N] -- COMMAND...` in the foreground (it ends with your shell), or, for agents and anything that must outlive a shell, `stackfork host start NAME [--port N] -- COMMAND...`, which is detached and supervised. Use `host start` only for a server that listens on a port. For a one-shot command (tests, a build, a script) use `stackfork run SERVICE COMMAND...` or `stackfork exec SERVICE COMMAND...` in the container, or run it in your shell: a `host start` app that never listens and exits 0 stays as a "Finished" row until you remove it with `host rm NAME`. A foreground run also records how to start it again, so `host restart NAME` and `up` can start it detached later. The instance must be running. It gives COMMAND a stable free port (kept in the manifest), the same environment as `env --with-passwords` plus `PORT`, `NUXT_PORT`, `NITRO_PORT` and `HOST` (and each `--port-env` name), and a proxy route `NAME` for as long as it runs; signals are forwarded and the route is removed on exit. The guard allows it. Each argument of COMMAND may use the placeholders `{{port}}`, `{{url}}`, `{{hostname}}`, `{{APP.port}}`, `{{APP.url}}`, `{{service.NAME.port}}` and `{{service.NAME.url}}`: they are expanded in Go before exec, with no shell. An unknown one fails the command before anything runs, and `host start` reports that at once. Every host app of the plan gets its port when a command uses a placeholder. A restart keeps the text as written and expands it again. While the proxy runs, `{{url}}`, `{{APP.url}}` and `{{service.NAME.url}}` expand to the URL the dashboard opens: the portless proxy URL for "the app" (see below) and for the service the proxy routes, the `http://<hostname>:<port>` form for every other host app and service. `{{port}}`, `{{APP.port}}` and `{{hostname}}` never change. `proxy up` and `proxy down` (and the dashboard's Start proxy and Stop proxy buttons) restart the running host apps whose command uses such a URL, one run per instance (trigger `proxy`); an instance with a run in progress is skipped, and one whose plan is not trusted here is not restarted: its card warns "proxy changed the app URL; restart host apps to apply".
Sub-forms:
- `host start NAME [--port N] [--dir D] [--port-env A,B] [--wait-timeout D] -- COMMAND...` runs it detached: a supervisor outlives your terminal, writes `host-NAME.log` in the instance directory (truncated at each start), records itself in the manifest and removes its route on exit. Returns once the app listens on its port (127.0.0.1 or all interfaces) and its supervisor is still alive half a second later, waiting up to 90 s (`--wait-timeout 3m`, or `STACKFORK_HOST_WAIT_TIMEOUT`; an explicit `--wait-timeout 0` returns as soon as it is recorded, and a restart or `up` keeps the value). When the wait runs out the app keeps running (a worker may never listen, or may not use `PORT`): the command prints a warning that names the app, the port and the last 15 lines of the log (redacted), and the dashboard shows the app as `starting`. Refused when NAME already runs.
- `host ls` lists the host apps of the instance: state (`running` when the recorded pid and start time match; `starting` for 30 s while the port does not answer, and the dashboard says "not answering on :PORT" after that), port, and pid, memory, CPU and uptime, or `exited CODE at HH:MM`. A command that never listened and exited 0 is `finished`; `host rm NAME` forgets a host app that is not running.
- `host stop NAME` sends SIGTERM to the supervisor's process group, waits 10 s (`STACKFORK_HOST_STOP_TIMEOUT`, for example `2s`), then SIGKILL; removes the route. It signals only when the recorded PID, start time and command line still match; a stale entry is only cleaned up.
- `host restart NAME` stops it and starts it again. If the plan is trusted here and has a host step for NAME, it runs that step's current command; otherwise (and it says so) the command recorded when it started.
- A plan host step whose app already runs under stackfork with a different command (the plan was re-recorded) is restarted by `start-env`, when the plan is trusted on this machine: the old app stops the `host stop` way and the new command starts, with the note `restarting NAME: the plan's command changed`. The same command is a no-op (`already running`). An untrusted plan runs and stops nothing, a process whose pid, start time and command line do not match the record is never signalled, and live mode never runs host commands.
- `host logs NAME [-f]` prints the log (secrets redacted); `-f` follows it.
`stackfork down` stops host processes before it runs the compose down. Known limit: if the supervisor itself is killed with SIGKILL (not through `host stop`), its command keeps running without a supervisor; `host stop NAME` still finds the entry, sees the supervisor is gone and cleans up, but cannot reach the orphaned command, so stop it by hand. A foreground `host` run from an interactive shell leads its own job group, so `host stop` can stop it too; inside a pipeline the signal also reaches the other members. On Windows it stops the process tree with `taskkill /T /F`, with no graceful stop; see SECURITY.md.
With several host apps one is "the app" for the proxy route, the App chip, Open App and `urls`: the recorded entry's service, else the plan's `app_service`, else a host app whose command runs a frontend dev server (vite, next, nuxt, astro, webpack serve, react-scripts, ng serve, remix, svelte-kit; or `npm|pnpm|yarn|bun [run] dev|start|serve` when the `package.json` in its directory, which is the only file read, depends on one of them; a tie prefers app, web, frontend, ui, client over api, backend, server, worker), else the first by name. The other host apps get a chip with their own name. Chips and URLs use `http://<hostname>:<port>`.
Each run also writes `host-NAME.json` (mode 0600) in the instance directory: the command's pid and start time, the supervisor's pid, the argv with resolved secret values redacted and the `KEY=VALUE` arguments of an `env` prefix masked as `KEY=***`, the working directory, the port, and on exit `exited_at` and `exit_code` (128 plus the signal number for a signal). The environment is never recorded. The manifest (`manifest.json`, also 0600) keeps the real command line, because `host restart` and `up` need it to run the app again.
The dashboard shows each host app as a row of the service table: state chip, an endpoint `http://<hostname>:<port>` while it listens, and under the name `pid 4242 · 312 MB · 3% CPU · up 12m` (memory and CPU sum the process and its children, from one `ps` call per refresh; unknown on Windows) or `exited 1 at 17:12`. Logs, Stop, Start and Restart work like the other rows. `/api/instances` lists them with a `host` object (`pid`, `rss_bytes`, `cpu_percent`, `started_at`, `exited_at`, `exit_code`, `listening`, `measured`). A host app that ended by itself makes the instance `partial`, with a warning, if the plan starts it or it had answered on its port. So does one that is alive but does not answer, from 30 seconds after its start, if the plan gives it a port or it had answered before. A command that finished or failed without ever answering, and an app that a person stopped, do not.
In hybrid mode `up` (and the dashboard Start) also starts the host apps that are down: each host step of the plan (its command wins over an older recorded one), and each recorded app only if it was a server (its port answered at least once), ended by itself (a signal or a non-zero code) and nobody stopped it. A command that exited 0, a one-shot that never listened, and an app stopped with `host stop` or the dashboard Stop stay down (`stopped_by_person` in `host-NAME.json`); `host start` or `host restart` clears that, and `host restart NAME` always runs it. Each start is a `host` step of the run. A plan with host steps that this machine did not approve starts nothing (`stackfork plan --trust`).
Flags: `--port`, `--dir` (working directory, relative to the checkout), `--port-env` (extra env names set to the port, comma separated), `--wait-timeout` (`host start` only)
```sh
stackfork host ls
stackfork host start app -- bun run dev
stackfork host app --port 3000 --instance sf-310-parsed-report-8d0cca37ec66 -- bun run dev
stackfork host start web --port-env VITE_PORT -- bun run dev
stackfork host logs web -f
stackfork host stop web
```

### hooks
Install, remove or report the `guard` pre-tool-use hook in each agent tool's own config: `~/.claude/settings.json` (`$CLAUDE_CONFIG_DIR`), `~/.codex/hooks.json` (`$CODEX_HOME`) and `~/.copilot/settings.json` (`$COPILOT_HOME`; not `config.json`, which Copilot CLI rewrites at the end of a session and drops hooks from. A hook an older version put there is removed). Existing hooks are preserved, repeated runs change nothing, and a changed file is first copied to `<file>.stackfork-bak-<timestamp>`. Codex only runs a hook the user has trusted: after installing, open `codex` once and approve it (or run `/hooks`); stackfork never writes that approval, and `hooks status` says `installed but untrusted` until a matching `[hooks.state."…"]` entry exists in Codex's `config.toml`.
Sub-forms: `hooks install`, `hooks uninstall`, `hooks status`
Flags: `--tool` (repeatable: `claude`, `codex`, `copilot`; default all)
```sh
stackfork hooks status
stackfork hooks install --tool claude
```

### clone-db
Seed this instance's database from another instance's volume or a local dump.

With `--from`, stop all services in the destination first. Paused and
restarting containers can resume during a copy. Stackfork accepts only
containers Docker reports as created or exited, or a fresh instance with
no containers. If Stackfork cannot read the container list, the copy
stops before it opens either volume.

The same rule applies to the source, which can be asleep. Only
`--allow-running` relaxes the source check. A live source can produce
an inconsistent copy.

Stackfork refuses an empty or missing source volume and checks that the
Docker volume names differ. A nonempty destination requires
`--replace`. Back it up first. A failed extraction can leave it incomplete.

The helper reads the source into a temporary archive before clearing the
destination. Docker needs space for both the archive and the restored
files. For a fresh destination, allow roughly twice the uncompressed
source size plus overhead. Sparse files can require more space.

For `--from-dump`, keep the destination running because the database
process restores the dump. Use a regular local file and leave it unchanged
until the command finishes. Stackfork reads the whole dump before it
clears any tables. It rejects empty or whitespace-only input. It detects
gzip by its header and requires valid gzip data if either the supplied
name or the symlink target ends in `.gz`. It then rewinds the same file
and streams the restore without saving a temporary copy. A compressed
dump is decompressed twice.

Only one dump restore can run per instance, even for different databases.
A second restore reports that the instance is busy, including with
`--replace`. Both commands must use the current CLI and the same state
directory. A host seed step can still run a restore. Avoid manual stops,
`run`, `exec` and other database writers during the import. If the CLI
is interrupted, check that the database client has finished and inspect
the destination before retrying.

Back up the destination before using `--replace`. The first read cannot
check SQL statements or the contents of a PostgreSQL archive. A failure
during the restore can still leave the database empty or incomplete.

During a volume copy, Stackfork locks both instances so a manual start
cannot interrupt the copy. A copy also conflicts with `run`, `exec` and
dump restores on either instance. The second operation reports that the
instance is busy. Wait for the first to finish and retry. If either
instance has a pending sleep or wake, wait for recovery before copying.

Start the copy with the current CLI. Older commands that register
activity for auto sleep can wait until the copy ends, even if it fails.
An older copy command, direct Docker commands and other writers can
bypass this protection. Keep them off both volumes during the copy.

Flags: `--from`, `--from-dump`, `--service`, `--database`, `--volume`, `--replace`, `--allow-running`
```sh
stackfork clone-db --from sf-myapp-main-ab2267a
stackfork clone-db --from-dump backup.sql --replace
```

### seed
Run the recipe's `seed_once` command (`learn record recipe --seed-once CMD [--seed-service SVC]`) in its service. `up` and `start-env` run it automatically, once, when that `up` creates the data volume (a script detected in the checkout counts when no decision is recorded; `--seed-once none` disables it). A step with no service never runs in a web server or proxy image (nginx, caddy, traefik, httpd, haproxy, envoy, openresty); when no other service can run a detected seed, `up` skips it with a `seed not run:` note and the stack stays up. While the checkout's knowledge is a draft (not verified), `up`, `start-env`, `reset` and the dashboard Start run no migrate or seed that was not recorded (`learn record step` or `learn record recipe`): an auto-detected seed and a plan step that is only proposed are skipped with `seed not run: setup is a draft; record it with ...` (or `migrate not run: ...`), the run step is `skipped` with that reason, `seeded` stays false and the seed runs on a later `up` once recorded; `plan` shows the same reason as the step's source. Recorded steps, a verified knowledge and a project with no knowledge are unchanged. `seed` is the retry when that failed (the dashboard warns about a failed seed). Already seeded: does nothing; `--force` reruns it (agents: ask first, the guard blocks it). `--mark-done` records the instance as seeded without running anything, for data that is already there; the dashboard's failed-seed warning shows the end of the seed step's log of the last run that seeded (`stackfork runs show --step seed`). Instances seeded before runs existed fall back to `seed.log`.
Flags: `--force`, `--mark-done`
```sh
stackfork seed
```

### runs
List the recorded runs (`start-env`, `up`, `seed`) of this checkout's instance, newest first: id, command, trigger, mode, outcome, start, duration and the failed step. `runs show [ID]` prints one run (the latest by default) with each step's state, duration and reason; `--step STEP` prints that step's log (secret values are already redacted). Read-only; agents may run it. After a failed start, read `stackfork runs show --step <failed step>`. Works with `--instance NAME` from any directory.
Flags: `--json`, `--limit` (`runs show` also takes `--json` and `--step`)
```sh
stackfork runs
stackfork runs show --step seed
```
Each run is stored in the instance directory: `runs/<id>.json` holds the run (steps, states, reasons, durations and the retry command), and `runs/<id>/<step>.log` holds one step's output. Files are 0600 and directories 0700. The last 20 runs are kept. A step log keeps its first and last 512 KiB and marks the bytes it dropped in between.

### prune
Remove whole instances and their Docker resources: containers, networks, stackfork-built images (`<project>-<service>:dev`), state, proxy routes, and volumes unless `--keep-volumes` (also the ones without a name that its containers have). **Dry run by default**: a table of what would go (project, state, checkout, branch, legacy, volumes, images, last activity) plus a best-effort disk estimate. `--orphaned` = checkout/branch gone (never a running one); `--stopped` = not running, excluding sleeping branches and pending sleep or wake operations (an instance runs while a container or a local app of it does); `--all` = everything, running ones stopped first, plus the proxy container. No scope flag: the dry run shows all three groups. `--older-than 7d|48h|2w` filters by last activity (newest of manifest/state mtime and container finish time; running = now). Deleting needs `--yes` or an interactive `y/N` (typing `prune` when running instances or `--all` are involved); without a TTY and `--yes` it prints the dry run and exits 1. Only objects labelled `io.stackfork.root` (or the legacy `idv` equivalent), exactly matching a known instance's compose project, or named in its snapshot are touched; never `docker system prune`. Covers legacy `idv-` instances. Agents may run the dry run only; the guard blocks `--yes` and `--all`.
The local apps of a removed instance stop first.
Flags: `--orphaned`, `--stopped`, `--all`, `--older-than`, `--keep-volumes`, `--yes`, `--json`
```sh
stackfork prune                       # dry run, all groups
stackfork prune --stopped --older-than 7d
stackfork prune --orphaned --keep-volumes --yes
```

### gc
Alias of `prune --orphaned --keep-volumes`: instances whose checkout or branch is gone. Dry-run by default; `--apply` removes without a prompt; `--volumes` (needs `--yes`) also deletes their data.
Flags: `--apply`, `--volumes`, `--yes`
```sh
stackfork gc --apply --volumes --yes
```

### proxy
Caddy is the default portless-URL proxy. It restarts with Docker (`--restart unless-stopped`); `proxy up` on a stopped one just starts it. `status`, `urls`, `doctor` and the dashboard warn when routes exist but it is down.
Sub-forms: `proxy up [--port N] [--host | --caddy]`, `proxy down`, `proxy status`, `proxy reload`. `proxy up` and `proxy down` also restart running host apps whose `{{...url}}` placeholders now expand to another URL (see `host`).
```sh
stackfork proxy up --port 80
```

To try the Go proxy, stop the current proxy and run `stackfork proxy up --host --port 8080`.
It runs as a separate local process, binds only to 127.0.0.1 and remembers the
selected backend and port. Use `proxy status` to check the listener, `proxy reload`
to refresh routes and `proxy down` before changing ports. After a host restart,
run `proxy up` again. If the proxy crashes while clients are connected,
the OS may keep the port busy briefly. Check that no other app is listening,
then retry `stackfork proxy up` to restore the same URLs. Sleeping branches
stay asleep until a visit. To return to Caddy, run `proxy down` and `proxy up --caddy`.

After changing the entry service or port with `stackfork learn record entry`,
run `stackfork proxy reload`. The dashboard refreshes the app port on the
next visit, even if the Compose file is unchanged. If the entry no longer
resolves to a Compose HTTP service with a stable port, the CLI and
dashboard hide the wake link. Restore the entry and reload the proxy,
or use **Start** or `stackfork up` to start the branch manually.

Keep the dashboard running for automatic wake. Restart it after upgrading
so it can register its wake listener. After a crash, `list` and `open`
withhold wake URLs until the replacement dashboard registers a listener.
The host proxy must also confirm the route to that listener. During a
reload the link can briefly disappear.

While a sleep or a wake is pending, `stackfork list` shows
`changing state`. When its time is over and nothing confirmed the
result, it shows `not confirmed` and names the services that run.
`stackfork open` uses the wake URL so the gateway can recover the
other services. If that URL is unavailable, the command asks you to
check the dashboard and proxy. You can still request a specific link
or service by name.

The same rule applies when every container is running. The app may still
be starting. If `stackfork list --json` shows `idle_pending: true` with
`running`, `stackfork open` refuses to use the direct port as a fallback.

When at least one branch sleeps and
the rest are asleep or confirmed stopped, the host proxy keeps the sleeping
branches' URLs available without a proxy container. A manual stop never
enables URL wake. An unknown or busy branch keeps Docker checks active.
The dashboard reads saved state and displays **Docker idle**. When it
starts or closes, it can rebuild the host proxy's wake routes without asking
Compose about manually stopped branches. It still checks Compose if the
proxy has a direct app route or has yet to confirm its route table.
Run `stackfork proxy reload` to discover apps started outside Stackfork.
When the host proxy confirms a direct route to a manually stopped branch,
Stackfork checks Docker again to see whether the app is running. The branch
stays ineligible for automatic wake. If Docker does not answer, `list` shows
`unknown` for that branch. Check the Docker connection and retry `open` or
`env` before you start the app or reassign its ports.

If you stop the app outside Stackfork,
reload the proxy again to remove the route and let Docker checks pause.

While checks are deferred, the disk banner and the page of a repository keep their
last disk readings.
Without a previous reading, the banner stays hidden and that page
shows a dash for disk usage. The next eligible request can refresh those
readings. Changes made outside Stackfork may stay invisible until the next
wake. A request can wake
a sleeping VM only if the local Docker endpoint starts it on demand. If the
engine is completely shut down, start it and retry. Direct service ports bypass
the proxy.

### route
Register a host-run app's port with the proxy.
Sub-forms: `route add <name> <port>`, `route remove <name>`, `route list`
```sh
stackfork route add app 5173
```

### dashboard
A local web page (127.0.0.1-only) with five views: Environments (every instance as a branch of its repository, with its state, services, ports, memory and local apps; without one, three steps to the first branch), Repositories (every repository in your configured folders, with its state and live mode; a click opens its page), Processes (the apps that run on this machine and not in Docker), Disk (how full Docker's disk is, what takes the space, Free, and the environments that `prune` can remove) and Settings (the scanned folders, resume after a restart, the addresses, the secrets and the theme; a change is saved at once). The field in the title bar (`⌘ K`, or `Ctrl K` on Windows and Linux) finds a branch, a repository, a port or an action. A card in the sidebar shows Docker and the proxy and starts or stops the proxy. **Activity** has the results since the page opened.
Flags: `--port`, `--open`, `--supervised`
The page of a repository (`#project/NAME`, opened from Repositories or from its name in Environments) has four tabs. Branches lists every branch with its state, last run, sync and last commit, and starts one. `/startup` is a read-only drawing of the plan a Start runs, with a Container/Hybrid switch, the Mode and New data volume decisions, host apps that start together and one Ready per mode; `Last run of` puts the last run of a branch on it, and the panel of a step shows its last three runs and, when it failed, the end of its redacted log. `/resources` shows memory, CPU and disk per branch over 15 min, 1 h or 6 h, and the heaviest services; the dashboard samples every instance from the moment it starts (every 10 s while a page looks, every 60 s otherwise), keeps 6 h in memory, and shows "Collecting samples" until the first point. A stopped period is a gap. `/configuration` shows the entry, the default mode, code changes, live mode with the branch cleanup, secrets (names and status only) and the startup steps. The page reads `GET /fragments/repository?name=NAME&tab=TAB[&path=]`, `GET /api/project?name=NAME[&path=][&checkout=KEY]` and `GET /api/project/resources?name=NAME&range=15m|1h|6h`; all are read-only.
`--supervised` is for a parent process such as the macOS app: it listens on a port of its own (`<state>/dashboard/app-port`, never `port`), prints one JSON ready line (`url`, `port`, `token`, `pid`, `version`) as its first output instead of the `listening on` line, registers no `stackfork.localhost` route, and shuts down when standard input closes. It refuses `--port` and `--open` (exit 2).
```sh
stackfork dashboard --open
```

### idle

Free memory when a branch is idle. Each environment starts with auto sleep off.
The dashboard or menu bar app and the shared proxy must both be running.
Use Docker Compose with `start --wait`, a stable port and a Compose HTTP entry.

1. Start the environment and proxy. Save the URL from `stackfork open --print`.
2. Choose **Sleep after 30 idle minutes** in the branch menu or run `stackfork idle on`.
   To change the delay, run `stackfork idle on 45`. The range is 1 to 10080 minutes.
3. Leave the branch idle. The dashboard shows **Sleeping** and the last sampled RAM per branch.
   It omits RAM until it has a complete sample. A stopped service contributes zero.
4. Visit the saved URL or choose **Wake**. Stackfork starts the same containers and waits for
   Compose health checks and the HTTP port. Concurrent requests share the same start.
   Docker can accept a connection before the app starts listening. If the connection
   closes within 100 ms, Stackfork checks the port again without sending an HTTP request.
   An open connection alone cannot confirm the app is ready. Add a Compose health
   check if the app needs more time before it can serve requests.

If the dashboard quits, the host proxy can still have its old wake route.
Before forwarding a new request on that route, the proxy checks that the
watcher and gateway still hold their locks and the registered port matches.
If the check fails, the proxy returns HTTP 503 without forwarding the request.
This can briefly affect an awake branch with auto sleep on while the dashboard
closes. For a sleeping branch, reopen the dashboard and wait for the wake URL
to appear again. The gateway can still close after the check.

If you lose the reply to a write during wake, check the app before sending
the request again. The app can still save the write after you disconnect.
Retrying it can create a duplicate.

Use `stackfork idle` to read the policy and sleep record as JSON. All forms accept
`--instance NAME`. Use `stackfork idle pin` to keep a running environment awake and
`stackfork idle unpin` to restart its timer. To turn off sleep, wake the branch and
run `stackfork idle off`. The same controls are in the branch menu.

Open requests, streams and WebSockets through the proxy protect the environment until they close.
Dashboard polls do not count. GET and HEAD probes for `/health`, `/healthz`, `/ready`, `/readyz`,
`/livez`, `/metrics` and `/favicon.ico`, and Kubernetes probes, neither wake a sleeper nor reset its timer.
If the recorded entry uses a probe path, Stackfork omits the wake link.
Choose **Start** in the dashboard or run `stackfork up` before opening that entry.
Other polling through the app URL can keep a branch awake.

**Direct traffic bypasses the proxy.** Database clients, direct ports, workers and an idle browser tab
cannot signal activity or wake the branch. Stackfork protects its runs, builds, `exec` and `run` commands.
Before other tests or automation, run `stackfork idle active 60` to reserve an hour.
Renew it before expiry for longer jobs. A shorter reservation cannot cut an existing one short.
Use a pin for jobs of unknown duration.

Sleep uses Compose stop. It keeps the containers, volumes and hostname. Resume skips sleepers
after a dashboard or engine restart. A manual Stop or `stackfork down` cancels URL wake.
A stopped proxy or dashboard disables automatic sleep and URL wake. Restart both to restore it.
Host apps, random ports, scaled services, incomplete stacks and `restart: always` are unsuitable for sleep.
Services that mount Compose secrets or configs sourced from an environment variable
need a manual start. This includes secrets that `prepare --secret` or `--npmrc`
adds to a service at runtime. If no service lists the secret, prepare grants it to
each service with a build. A secret used only during a build is eligible only if
it stays out of the prepared service's runtime mounts.

To return to manual starts, use **Start manually** on a sleeping branch and run
`stackfork idle off`. After preparing the branch without those mounts, you can
run `stackfork idle on` again.
Stackfork skips a stop if it cannot confirm the route, branch or container state.
It checks the services and profiles selected by the last whole-stack start,
including required dependencies. If a selected service depends on a setup job
with `service_completed_successfully`, `idle on` refuses the change and keeps
the current policy. Use a manual start for that selection. An optional
dependency confined to an inactive profile does not block enrollment.
Naming a service explicitly enables its profiles only if the current
selection does not already include it.

The dashboard logs stop errors. If the final status check confirms that
all the saved containers exited, the card shows the branch as asleep
without a sleep failure warning. Otherwise the card warns about the failed
sleep until a later check confirms the outcome or a retry succeeds.
A failed wake still shows a warning while the branch sleeps. A successful
wake clears it. Restarting the dashboard clears these notices and keeps
the saved sleep records.

After upgrading, start a branch manually once if its previous start used
profiles or a subset of services. Older records lack that selection.
Stackfork protects pending branches from `prune --stopped`, including
sleep records from older versions that still need confirmation.

A pending sleep or wake keeps Docker checks active. After an interruption,
the dashboard checks the saved containers on its next poll once the branch
is free. This check never starts or stops a service. It confirms sleep when
all containers have exited. It confirms wake when all are running, their
health checks pass and the entry port still matches. After an interrupted
wake, the dashboard also checks the port for an early close. If the check
fails, the wake stays pending. A new visit can wait for the port without
starting the same running services again. A confirmed wake starts a fresh
idle interval.

A stop can continue after the dashboard quits or Compose reports an
error. Stackfork keeps the wake reservation even if every service still
looks healthy just after the stop command returns. If the containers show
the opposite of the requested state, or an older record lacks the requested
state, the dashboard waits at least 75 seconds from the last
record update before accepting that result. If a stop may still be in
progress, Stackfork also allows time for the selected services to stop
one after another. It adds their Compose `stop_grace_period` values
(10 seconds by default) and 15 seconds for coordination, then uses the
longer of that total and 75 seconds. Once all saved containers have
exited, a known stop can be confirmed immediately. This does not change
how long Compose gives each service to shut down.

The dashboard also uses this calculation when it runs the stop. If the
total exceeds 75 seconds, the stop and its final status check share the
longer window. The entire operation, including the initial checks, has
a 15-minute limit. The gateway waits up to 90 seconds for a visit. If
the visit times out during shutdown, it gets 503 and the stop continues.
A new visit can wake the branch after shutdown.

A visit checks the services immediately. While a stop may still be in
progress, the proxy returns 503 until all the saved containers have
exited or the window ends. Stackfork never replays the request. Visit
again to wake the branch, including after a partial stop once the window
ends. An interrupted start can still resume on demand. Repeated failed
background checks slow to once a minute. A stalled operation can outlast
the window. Check the services and start the branch manually if the
result is uncertain or the containers have changed.

While an automatic stop is pending, `exec`, `run` and changes to the idle
policy can be unavailable even when every service still looks healthy.
**Start**, `stackfork up`, `start` and `restart` can ask you to try again.
Wait for all the saved containers to exit or for the stop window to end.
If Stackfork cannot verify the original stop window, it allows 15 minutes
from the last record update before a manual start. You can still use Stop
or `down`.

If wake fails or takes too long, the proxy returns 503. When the service
list shows that the containers or configuration no longer match the saved
sleep record, the response asks you to check the branch and run
`stackfork up`. It omits `Retry-After` because another visit cannot
recreate a missing service. After a failed wake the dashboard offers
**Start manually** first.

If Compose lists no containers for a branch in confirmed sleep, Stackfork
checks Docker for any container in that project, including stopped ones.
If Docker also finds none, the proxy asks you to run `stackfork up`.
If the check fails or the listings disagree, the proxy keeps the retry advice.

For a temporary failure, retry after five seconds. If you changed the
checkout or inputs, check the branch before starting it manually.
Wake never builds, seeds, runs host steps or prompts for credentials.
To exercise the disposable example, run
`STACKFORK_LIVE=1 go test ./internal/cli -run '^TestLiveIdleWake$' -count=1 -v`.

### resume
Start the environments that were running before a reboot or a Docker restart. Each instance records whether the person wants it running (`want_running` in its manifest): a whole-stack `up`, `start-env`, `reset` and the dashboard Start set it; `down` (the dashboard Stop and Remove too) and a `stop` that leaves no service running clear it; `up SERVICE` leaves it alone. `resume` runs the card's Start (`up`, which reuses the prepared snapshot and restarts the host apps that are down; no prepare, no plan steps) for each instance that wants to run and has none of its Compose containers running, one at a time, most recently used first. It starts only the services the mode's plan starts and runs no seed (a pending seed stays pending and the run card says so). It skips sleeping environments. It skips an instance whose checkout is gone or now on another branch, one with a run or the instance lock in progress, and one that is only partly up (except one whose last run was a resume that was cut off). The dashboard retries each poll an instance it skipped only because a run or the instance lock was busy, until that is free or the instance no longer wants to run; a skip for the branch or a partial stack is never retried. Its skip reasons go to the dashboard log (`resume: ...`). Each start is a normal run with trigger `resume`. Exits 1 when Docker is not reachable. The dashboard (including `--supervised`) does the same when it starts and again when Docker comes back after being unreachable (two failed polls 5 s apart), unless `config set resume-on-start off`. Only one dashboard per machine runs this watcher, which also runs the `stop_cascade` watcher: it holds `<state>/watch.lock` for its life, and another one retries each poll. The cascade watcher never acts on the tick that resumed, and it starts over while Docker is out of reach and after a resume, but keeps what it saw on a tick where an instance is busy (it only acts on nothing there). Agents may run `resume`: it only starts what the person already ran.
```sh
stackfork resume
```

### config
Show or edit `<config dir>/config.json` (`STACKFORK_CONFIG_DIR` respected): the folders (`roots`) the repo browser scans, folder names to skip (`exclude`) and `maxDepth` (default 6). Sub-forms: `config get`, `config add-root PATH`, `config remove-root PATH`, `config add-exclude NAME`, `config remove-exclude NAME`, `config set max-depth N`, `config set mode container|hybrid`, `config set resume-on-start on|off`, `config set hostname TEMPLATE`, `config set-mode REPO container|hybrid`, `config set roots PATH...`, `config set exclude NAME...`. A root must exist, be a folder, not be `/` or the bare home directory, and not sit inside (or contain) another root. Removing a root deletes nothing on disk. `resume-on-start` (key `resume_on_start`, default on) lets the dashboard start what was running before a shutdown (see `resume`); the Settings page has the same switch. `hostname` is the address pattern for new environments (default `{app}-{worktree}`; the Settings "Addresses" row has the presets). Tokens: `{app}` (folder name of the main checkout), `{worktree}` (folder name of this checkout; left out on the main checkout when the pattern also has `{app}`, so `acme-web` gets `acme-web.localhost` and its worktree `feature-invoices` gets `acme-web-feature-invoices.localhost`) and `{hash}` (the 12-hex digest of the project name). Other text may use only `a-z`, `0-9` and `-`. Presets: `{app}-{worktree}`, `{app}-{worktree}-{hash}`, `stackfork-{app}-{worktree}`, `{worktree}`, `{worktree}-{hash}` (the format used before). A name over 63 characters falls back to `<worktree>-<hash>`. `prepare` appends `-` and the first 6 hex characters of the hash, and says so on stderr, when the name is `stackfork.localhost` or another instance holds it. An instance keeps the address it already has (or `--hostname`); the pattern applies only to new environments. `mode` is the startup mode on this machine (default `container`); `set-mode` overrides it for one repo, stored under the repo's resolved main-checkout path.

Two keys are edited in the file itself:
- `terminal`: where **Set up with your agent** opens the agent: `warp`, `iterm` or `terminal`. Default: the terminal the dashboard was started from, else Terminal.app.
- `agentRules`: keep an agent away from a folder and from every repository in it, for example a client whose policy forbids it. The dialog shows that agent with the reason, and it cannot be chosen. `POST /api/learn` refuses it too:
  ```json
  "agentRules": [{ "path": "~/code/client", "deny": ["claude"], "reason": "client policy: use Codex or Copilot" }]
  ```
```sh
stackfork config add-root ~/code
```

### secret
Named secrets: which reference each name uses on this machine, and whether it resolves. No `secret` command prints a value, and none takes one as an argument.
- `secret ls [REPO] [--json]`: one row per name with its reference, source (`flag`, `map`, `folder`, `manifest`, `sibling`, `declared`; a `folder` row also has `from`, the folder that holds the reference), hint and status (`resolves`, `missing`, `locked`, `unavailable`, `error`, `not checked`). It reads nothing that would prompt, so `op://` rows are `not checked`. REPO is a path or a scanned repo name; the default is this checkout's repository. The rows are for the whole repository. Source `manifest` is the reference that this checkout's instance recorded, and `sibling` is the one that another checkout's instance recorded, the main checkout's included. With REPO, `manifest` is the repository's main checkout instead. A plain `up` uses only this checkout's recorded references, the machine map and the folders, so in a worktree `ls` and `check` show what `up` there uses.
- `secret check [REPO] [--json]`: the same rows with every value read and thrown away (1Password may prompt). Exit status 1 when any row is not `resolves`.
- `secret set ITEM [--store keychain]`: stores a value in the OS credential store (service `stackfork`, account ITEM). It reads the value from standard input when that is not a terminal, else it asks twice with echo off. It refuses an empty value, a newline inside the value, a value over 64 KiB, and on macOS a value with non-ASCII characters (the `security` tool returns those as hex). Then it prints `stored keychain:ITEM` and, when no repository maps the item yet, the `secret map` command.
- `secret map REPO|FOLDER NAME=REF` and `secret unmap REPO|FOLDER NAME`: edit the machine map in `config.json`. FOLDER is an existing directory that is not inside a repository, such as `~/clients/acme`: every repository under it that declares, recorded or whose Compose source uses NAME uses the reference (a folder never adds a name to a repository). A repository's own mapping beats a folder's, and a nearer folder beats a farther one. The filesystem root, your home directory, a file and a missing path are refused. REF is `env:VAR`, `npmrc:PATH#HOST`, `keychain:ITEM` or `op://VAULT/ITEM/FIELD`. `map` prints the status without a prompt. A mapped reference beats the one a prepared instance recorded, with no new `prepare`; a name the instance does not know needs `start-env`. A new value reaches a container that is already running only after `stackfork stop SERVICE` and `stackfork start SERVICE`: `up` and `restart` keep the old value.
- `secret forget NAME [CHECKOUT]`: drop the reference NAME that the checkout's instance recorded (its manifest and the `kept-secrets.json` a removal leaves). CHECKOUT defaults to `--root` or the current directory. It is a person action: the agent guard blocks it, like `secret map`.

The `--secret` flag takes only `env:` and `npmrc:` references; a flag that names `keychain:` or `op://` is refused. A reference stays recorded across prepares until a new `--secret` replaces it or a person runs `secret forget`, and `prepare` checks only its form. `exec` and `run` redact their output with the values known for the instance (best effort, and not on a terminal; see SECURITY.md). `keychain:` is the macOS Keychain, the Linux Secret Service or the Windows Credential Manager (target `stackfork/ITEM`, value at most 2560 bytes). Agents may run `ls` and `check`; `set`, `map` and `unmap` are for people (the guard blocks them for agents). A secret the Compose source uses (a service or its build lists it) with no `file:`, `content:` or `external`, or an `environment:` variable that is unset, needs a reference too: without one the step fails with `NAME is used by FILE but has no reference; run: stackfork secret map …`, and `secret ls` lists it as `missing`. Every run starts with a `secrets` step that resolves the references and fails, before prepare or any Docker command that changes something (it reads the Compose source with `docker compose config`), with one line per problem and the command that fixes it. A secret reaches only a service that lists it under `secrets:` (as a file under `/run/secrets`). A `${VAR}` in `environment:` that reads the source variable of a secret stays empty, and `prepare` warns with the two fixes: list the secret on that service, or give `prepare` `--secret VAR=env:VAR` so the value is passed at `up`. A Start from the dashboard does not see your shell environment, so keep those values in the keychain or 1Password.

Dashboard: Settings has a **Secrets** table of every mapping in `config.json` (repository and folder), with its status, **Set value…** for a `keychain:` reference and **Unmap** (after a confirmation in the page). **Check all** reads each reference one time (`POST /api/secrets/check` with `{"all": true}`; 1Password may ask you to unlock it). **Add secret**, there and in every repository's Secrets section (which is always shown, with "No secrets" when it has none), opens a dialog for a name, where the value is, and a scope (this repository, or a folder that defaults to its parent). The value is in a new `keychain:` item, which stackfork names after the repository or folder and the secret, or where a reference says. A new item belongs to one secret: when another mapping or the keychain has that name already, it ends with six more characters. When the keychain does not say if it has an item (it is locked, for example), nothing is mapped. The dialog does what `secret map` does, with the same refusals, and when a `keychain:` item has no value yet it offers **Set value…**. The page sends a reference, never a value: a text that is not a reference is refused without being echoed. The endpoints are `POST /api/secrets/map` (with a `reference`, or `new_item`) and `/api/secrets/unmap` (with the `reference` that the person saw: when the name points to another one by now, the answer is 409 and nothing changes); they need the dashboard token and an allowed Origin like every other POST, and the guard blocks agents from calling them.
Flags: `--json`, `--store`
```sh
printenv NPM_TOKEN | stackfork secret set acme-npm-token
stackfork secret map . NPM_TOKEN=keychain:acme-npm-token
stackfork secret map . STRIPE_TEST_KEY=op://Dev/acme-stripe/test-key
stackfork secret check --json
```

### live
Live mode: while the dashboard runs, the repository follows its upstream and rebuilds what changed. Per repository and per machine; off by default.
- `live on [REPO]`: REPO is a path or a scanned repo name; the default is this checkout's repository. It refuses when the watch set is over 2,000 files, a `live` override in `knowledge.json` is invalid, any effective secret reference is `env:` (the dashboard does not see your shell environment; use `secret set` and `secret map`), or the plan's host or prepare steps are not trusted (`plan --trust`, with the step diff). It clears a pause, prints what the setting means and, with no dashboard running, `paused: dashboard not running; start it with stackfork dashboard`. An `op://` reference may show a 1Password prompt during a live run; unanswered for 30 seconds, the run fails at `secrets` and live mode pauses.
- `live off [REPO]`: removes the setting; a live run in progress finishes.
- `live status [REPO] [--json]`: one block per repository with live mode on (or REPO only): `off`, `on`, `on, paused: REASON` (a failed run, `plan needs trust`, a rate limit, or `dashboard not running`), the cleanup mode, and each instance with its pending changes by category, its last live run and any warning. `--instance` is not accepted.
- `live cleanup off|suggest|auto [REPO] [--grace HOURS] [--delete-branch|--keep-branch]`: the branch-cleanup setting. Default with live mode on: `suggest`, 24 hours, keep the branch. `--grace` is 1 to 720.
- `live clean [REPO] BRANCH [--yes]`: prints what a cleanup of the merged worktree BRANCH would delete (the worktree, the instance's Docker volumes, the local branch if `--delete-branch` is set, ignored files that go with the worktree, with their count) and deletes nothing. Ignored files block only the automatic cleanup, not `live clean`. With `--yes` it re-checks that the worktree is clean and the branch is merged, then removes the worktree (without `--force`), the instance with its volumes, and the branch when allowed. It refuses while live mode is paused for the repository (resume first with `live on`) and while another cleanup of the repository runs. A worktree that also holds an instance of another branch, an initialized submodule or refs of its own is not cleaned; `live status` says why. `live status` lists the candidates and their warnings (`PR merged, but this worktree has uncommitted changes`, `PR closed without merge`). When the forge says the PR is merged but git cannot prove it, the warning reads `PR merged, but BRANCH has work that is not in main; check it before you delete anything`, and the branch is not cleaned.
Only people may turn live mode on, choose `auto` or `--delete-branch`, or run `live clean --yes` (the guard blocks them for agents); `live off`, `live status`, `live cleanup off|suggest`, `--keep-branch` and `live clean` without `--yes` stay allowed. Nothing in the CLI reconciles: only the dashboard does.
Flags: `--json`, `--grace`, `--delete-branch`, `--keep-branch`
```sh
stackfork live on
stackfork live status --json
stackfork live cleanup suggest --grace 48
```

### repos
List the git repos under the configured roots: group, readiness (`ready` = verified learned knowledge in any checkout; `needs-learn` = it could run from an adapter, a prepared instance or a profile reference, but nobody verified how; `draft`; `unknown`), running count, worktrees, branches without a worktree, last commit. Local git only, never a network call; results are cached per repo while its git metadata is unchanged. With no roots it says how to add one. `--prompt REPO BRANCH` prints the text to give an agent to learn and verify a project that is not `ready`. In `--json`, the `instance` of a worktree has the same `view` as in `list --json`.
Flags: `--json`, `--rescan`, `--prompt`
```sh
stackfork repos --json
stackfork repos --prompt storefront fix/login
```

### worktree
`worktree add REPO BRANCH [--from BASE]` creates `<repo>/.worktrees/<branch>` (slashes become dashes) for an existing local branch, or a tracking branch for one that exists only as `origin/<branch>`; a new branch needs `--from`. It excludes `/.worktrees/` in the repo's local git exclude and copies only the files the project's `.stackfork/knowledge.json` lists under `adapter_files`, never `.env*`, keys, certificates or a token-bearing `.npmrc` (what was copied and skipped is printed). REPO is a path or a scanned repo name. Refuses when the folder already exists.
Flags: `--from`
```sh
stackfork worktree add storefront fix/login
```

### start-env
`start-env [--force] [--mode MODE] [CHECKOUT]`: for a project whose startup was learned and verified (readiness `ready`), `prepare` only when needed (no prepared instance, or its inputs changed) with the recorded recipe/adapter, then `up`; progress lines are printed. The dashboard's Start button runs this same code. Refuses `needs-learn`, `draft` and `unknown` projects and prints the `repos --prompt` command; `--force` starts a `needs-learn` one anyway with a warning (people only: the guard blocks it for agents, who should learn the project instead). Not the per-service `start`. A sibling worktree's secret reference is lent to a Start only when it resolves now; otherwise the Start prints a note and goes on. Runs the startup plan for the machine's mode (`--mode container|hybrid` overrides it); a plan with a host step refuses until `stackfork plan --trust` ran on this machine.
Flags: `--force`, `--mode`
```sh
stackfork start-env .worktrees/fix-login
```

### reset
`reset [--yes] [--from-main] [--clear-env]`: throw away this checkout's environment and start it again from zero, from the code in the worktree. Steps of the recorded run (`reset`): `sync` (fast-forward when clean, as every start does), `secrets`, `down` with volumes (this deletes the instance's data), `prepare` (re-render), `up --build`, then the plan's schema and data steps on the new database and, in hybrid mode, the host steps. It never touches your code: no `git reset`, no discarded changes. When the checkout is behind its upstream and has local changes or commits, it stops before deleting anything and asks `reset with the current code?`. Without `--yes` it lists the volumes it will delete and asks `y/N` on a terminal; with no terminal and no `--yes` it refuses. `--yes` confirms the deletion and means continue with the current code. The checkout comes from `--root`/the current directory or `--instance NAME`; the main checkout works too (it resets the environment, not git). The instance's env overrides are kept (the `down` step logs `keeping N env overrides`); `--clear-env` drops them. The dashboard has the same action in the instance and worktree menus. Destructive: the guard blocks it for agents, who should ask the user to run it.

`--from-main` (linked worktrees only) rebuilds the worktree from the main checkout's recipe, for a worktree prepared with fewer Compose files than the main checkout (see the recipe gap under `prepare`). Before anything changes it checks that this is a linked worktree, that the main checkout has a prepared instance and that its recipe can be reused here (a tracked file of the recipe must exist in the worktree). The confirmation adds the recipe it will use and the untracked files it will move. The `prepare` step then moves the worktree's untracked adapter files (the regular files of the adapter folders, such as `.stackfork` or `.agent-dev`, and an untracked env file) to `.stackfork-aside/<UTC time>/`, copies the main checkout's files and runtime env (paths rewritten to this worktree), and prepares with the main checkout's files and env file. Tracked files are never touched, nothing is deleted (delete `.stackfork-aside/<time>` yourself when you do not need it), and a failed `sync`, `secrets` or `down` step moves nothing. The instance's own secret references stay. The retry of a failed run is `stackfork --root WORKTREE reset --yes --from-main`.
Flags: `--yes`, `--from-main`, `--clear-env`
```sh
stackfork reset
stackfork --instance sf-fix-login-1a2b3c reset --yes
stackfork --root .worktrees/feature-login reset --from-main
```

### doctor
Check the local environment the proxy/tool depend on (Docker context, Compose version, `*.localhost` resolution, proxy port, `host.docker.internal`, Docker disk usage). The disk check warns at 85% used, because a full Docker disk makes installs fail later with `no space left on device`.

The `host apps` check warns about a host app whose supervisor is gone but whose port still answers. Find the process on that port (macOS/Linux: `lsof -i :PORT`; Windows: `netstat -ano | findstr :PORT`), stop it, then run `stackfork host start`. A stopped app that shows as an exited row is normal and is not reported.

`--free-space` removes the Docker build cache, dangling images and anonymous volumes that no container uses, then runs the checks. It never removes a named volume, so databases are kept. A volume is anonymous when Docker itself marked it so (the label `com.docker.volume.anonymous`, since Docker 23). **Free** in the Disk view of the dashboard, and in the notice of an almost full disk, runs the same steps, or only one of them. It asks first when volumes go, and takes only the ones that the question counted.
```sh
stackfork doctor
stackfork doctor --free-space
```

On an Apple silicon Mac, `stackfork doctor --guest-prepare ROOT` prepares only the [experimental guest API fixture](../internal/engine/apple/README.md#check-a-prepared-api-without-booting-a-vm). It checks the exact Compose file on `main` and uses a built-in rendering without calling Docker or Git. Each call prints a new private state directory under `/private/tmp`. Keep this path as `STATE_DIR` for the trial and remove it when you finish. If the command cannot print the path, it tries to remove the new directory and reports an error on stderr. Earlier preparations stay as they were. The port probe does not reserve the address.

`stackfork doctor --guest-check ROOT STATE_DIR` checks the prepared fixture. Pass absolute paths without symlinks and no other flags. The command reads the prepared files and prints the saved loopback address. If it cannot print the address, it reports an error and leaves the preparation as it was. Keep stderr separate from stdout for both commands. With stderr open, a closed stdout pipe gives exit status 1. It skips the usual Docker checks. It does not test the port, boot a VM or change how `up` starts the project.

To boot that sample once, use `stackfork doctor --guest-probe ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Follow the [diskless probe instructions](../internal/engine/apple/README.md#run-a-diskless-probe) in a disposable checkout. This runs a local program on the Mac. Use the digest recorded when you built it from trusted source. Never take the digest from the project you are testing. The trial uses a private journal and two one-use URLs. It leaves `stackfork up` on Docker.

To keep one sample value through two automatic shutdowns and wakes, run `stackfork doctor --guest-idle ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. This requires a [trusted disk build and fresh disposable state](../internal/engine/apple/README.md#allow-an-unused-warm-url-to-expire). The trial ends after the second wake and leaves its disk in the trial state. It cannot reopen an earlier disk.

To read that sample on [one private URL](../internal/engine/apple/README.md#keep-one-read-url-in-the-idle-trial) after both shutdowns, run `stackfork doctor --guest-idle --read-url ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Put `--read-url` only in that place. Only `--checkpoint-after N`, described below, can follow it. The command reads nothing from standard input. It first prints a one-use PUT URL and a one-use GET URL, then the shared URL. Keep that URL out of logs. The trial is complete only if the last line is `stopped` and the command exits with status zero. The URL works until the helper closes its listener, and the helper can outlive the CLI. After any other ending, [check that the helper and the launcher have exited](../internal/engine/apple/README.md#clean-up-a-failed-read-url-trial) before you remove the files of the trial. For one-use URLs, leave the option out on a fresh preparation. Use a helper bundle from the same revision as the CLI.

To end that trial on purpose and [keep a checkpoint](../internal/engine/apple/README.md#keep-a-checkpoint-in-the-idle-trial), run `stackfork doctor --guest-idle --read-url --checkpoint-after N ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Use the options only in that order. `N` is a whole number of at least 2 and counts sessions renewed with `Prefer: stackfork-reads-v2`. After session `N` the helper closes the port, keeps the detached disk and prints `checkpoint` with a one-use receipt code as the last line. Save the code privately and use it with `--guest-checkpoint`. The checkpoint is confirmed only by that line together with exit status zero. If the last line is `stopped`, the trial ended normally before session `N`, and there is no checkpoint. The trial keeps its limit of 70 seconds, so start with 2. If the command fails after a complete `checkpoint` line, wait for the helper and the launcher to exit, then send only the code from that line on standard input to `--guest-checkpoint verify`. If it fails without that line, a checkpoint may stay on disk, but nothing can show its receipt again, so the trial cannot be resumed. Do not repeat its requests in either case. On Apple silicon, every trial failure after argument validation prints `guest API idle trial failed` with these steps on stderr. The text does not say whether a checkpoint exists. Invalid arguments keep their own messages, and without `--checkpoint-after` the error has no steps. `--guest-recoverable` does not take the option. Use a helper bundle from the same revision as the CLI.

For `--guest-idle`, with or without `--read-url`, and for `--guest-recoverable --read-url`, read stdout until the command exits. The first two URLs share three seconds, which start when the helper begins to write the first one. Each later line, such as a receipt, has its own three seconds, and so has the final `stopped` or `checkpoint` line, even at the end of the trial. If the `checkpoint` line fails, the checkpoint stays on disk without its receipt. If another line times out or its write fails, the helper ends the trial and tries to withdraw any receipt, save a stop and close the port. The CLI then fails, and the trial cannot continue. Read stderr separately until the command exits, because the message of the CLI has no time limit. A URL can still arrive late. Keep it private and do not use it. If the reader closes the pipe before `stopped`, SIGPIPE can end the helper, and the CLI fails too. A missing `stopped` alone does not show whether the guest has stopped. After any failure, [check that the helper and the launcher have exited](../internal/engine/apple/README.md#clean-up-a-failed-read-url-trial) before you remove the files of the trial. An older helper bundle does not have these limits. See [what a missing line means](../internal/engine/apple/README.md#if-the-idle-trial-cannot-print-a-line).

To supply one synthetic value to a fresh trial, run `stackfork doctor --guest-handoff ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Follow the [handoff instructions](../internal/engine/apple/README.md#supply-one-acknowledged-sample-value) for the trusted build and input line. The helper reads the value from standard input and returns it after one idle shutdown and wake. It never mounts a Docker volume. Stop the previous service first and start it again yourself after the trial.

To keep [one private read URL](../internal/engine/apple/README.md#keep-one-read-url-across-two-idle-shutdowns) across wakes, add `--read-url` immediately after `--guest-handoff`. Keep the URL out of logs. A HEAD request checks the next available read without waking the VM. For a recovery receipt at the second sleep, add `--recoverable` before `ROOT`, after `--read-url` if present. Recovery issues a new one-use URL. Only a handoff without `--recoverable` or `--guest-idle --read-url` can renew read sessions.

To [keep a checkpoint of a handoff](../internal/engine/apple/README.md#keep-a-checkpoint-for-one-later-read), use `stackfork doctor --guest-handoff --read-url --checkpoint-after N ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Choose at least two sessions and follow the v2 read sequence. Omit `--recoverable`. Keep the final receipt private.

Run `stackfork doctor --guest-checkpoint ACTION ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS` with the original build and preparation. Send just the receipt code and a newline on standard input, then close it. Use `verify` to check the receipt without claiming it, `resume` for one GET on a fresh URL or `cancel` to give up the read. Resume consumes the receipt before it prints the URL. Cancel an unused checkpoint before preparing Docker again.

For a [recoverable sample](../internal/engine/apple/README.md#recover-after-losing-the-sleeping-owner), use `--guest-recoverable` instead of `--guest-idle` from the start. Keep the receipt private. If the helper dies while waiting for the final wake, run `stackfork doctor --guest-recover ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS` with the same trusted build. Send the receipt code and a newline on standard input, then close it. A manual stop cancels recovery. Losing the CLI alone does not prove that the helper has exited.

To read that recoverable sample on [one private URL](../internal/engine/apple/README.md#keep-one-read-url-with-a-recovery-receipt) after both shutdowns, run `stackfork doctor --guest-recoverable --read-url ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Put `--read-url` only in that place and add no other option. The command reads nothing from standard input. It prints a one-use PUT URL, a one-use GET URL, the shared URL, `warm`, the receipt line, `sleeping` and `stopped`, in that order. Save the receipt code before you use the last read, and keep the URLs, the replies and the code out of logs. The trial is complete only if the last line is `stopped` and the command exits with status zero. The receipt then no longer works. If the helper dies before the last read, use `--guest-recover` as above. It prints a new one-use URL and refuses the shared one. This trial cannot renew a read session or keep a checkpoint. Use a helper bundle from the same revision as the CLI.

To [check that receipt first](../internal/engine/apple/README.md#check-an-unused-recovery-receipt), run `stackfork doctor --guest-recover verify ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS` with the same standard input. Put `verify` only in that place. Success needs exit status zero and prints only `recovery receipt verified`. The check does not use the receipt, contact the saved port or start a VM. The result applies only at that moment and says nothing about the port. Use a helper bundle from the same revision as the CLI.

To [give up that last read](../internal/engine/apple/README.md#cancel-a-recovery-receipt-before-returning-to-docker) and return to Docker, run `stackfork doctor --guest-recover cancel ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS` with the same standard input before you change the preparation. Put `cancel` only in that place. Success needs exit status zero and prints only `recovery receipt cancelled`. You cannot undo a cancellation. The command keeps the sample disk and does not contact the saved port, start a VM or call Docker. If it fails or prints nothing, the receipt may already be cancelled. Use a helper bundle from the same revision as the CLI.

For `verify` and `cancel` with `--guest-recover` or `--guest-checkpoint`, the helper gives its final line on stdout three seconds. It exits with status 1 on timeout or a returned write error. The CLI then tries to report the failure on stderr. Read stderr separately. With `2>&1` into a full pipe, the CLI can wait forever. If the reader closes the pipe, SIGPIPE can end the helper or the CLI. You can run `verify` again. A `cancel` may already be saved, so [check the receipt](../internal/engine/apple/README.md#if-a-receipt-confirmation-is-not-printed) before continuing.

`--guest-recover` without an action and `--guest-checkpoint resume` spend the receipt before they print the URL. Start a reader for stdout first, and read stderr separately. The helper gives the URL and the final `stopped` three seconds each. If it cannot print the URL, it saves a stop, closes the port and exits with status 1 without starting a VM. The receipt stays spent, and a URL that arrives late does not work. If you get no URL, [check the receipt](../internal/engine/apple/README.md#if-a-recovery-url-is-not-printed) before you try again.

To run two of these samples together, use `stackfork doctor --guest-pair ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. This is an experiment. Follow the [instructions](../internal/engine/apple/README.md#run-two-projects-in-one-guest) for the two checkouts, the trusted disk build and its digest. Prepare each checkout with `--guest-prepare` and use both preparations only for this trial. The command boots one private VM three times, stores a random value for each project and checks both values after a cold restart. It then prints two private loopback URLs on the two saved ports, first the one of `ROOT_A`. Keep them out of logs. Send one GET to the first URL, wait for its reply and send one GET to the second. The time for both ends 11 seconds after the third launch, so have the client ready. Each reply is `saved value verified` and does not contain the value. Success needs exit status zero and the last line `both saved values verified after a cold restart`. The message `guest API pair refused, this call used neither preparation` means that you can correct the cause and run it again. After `guest API pair failed. Do not use these two preparations again`, or if you lost the result, never run another trial on these preparations. Use `verify` below to check whether the pair is finished, or prepare both checkouts again. The disk stays in the first state directory, and the second one keeps a claim file. Remove both directories when you finish. The trial runs only the pinned API. It does not run your own project.

To finish a pair without a visit, use `stackfork doctor --guest-pair save ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. This is an experiment. Put `save` only in that place. The preparations and the rules are the same as above, and a preparation works for only one form, once. The command boots one private VM three times and holds both saved ports, but it prints no URL and waits for no request. On the third boot it reads both values itself, each with a new challenge. Success needs exit status zero and `both saved values verified before the first visit` as the only output. You can then use `reopen`, `serve N` or `warm N` below as often as you like. They read a private copy, so an interrupted reader leaves the pair usable. The saved files have the same format as without `save`, so an earlier CLI with its own helper bundle can read them too. The messages for a refused and a failed pair are the same as above. After `guest API pair failed. Do not use these two preparations again`, or if you lost the result, never repeat the save on these preparations. Use `verify` below to check whether the pair is finished, or prepare both checkouts again. Nothing resumes, repeats or repairs an unfinished save. Use a helper bundle from the same revision as the CLI. An older one refuses this form and leaves both preparations unused. Follow the [instructions](../internal/engine/apple/README.md#save-a-pair-before-the-first-visit).

To let the first project sleep and wake while the second one stays awake, use `stackfork doctor --guest-pair idle ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. Put `idle` only in that place. The preparations and the rules are the same, and a preparation works for only one of these forms. The command prints three private URLs. The first and the third one are on the port of `ROOT_A`, and the second one is on the port of `ROOT_B`. Send one GET to each in that order, each after the previous reply. After the first visit, `ROOT_A` sleeps when it has had no visit for half a second. The second visit waits for that and verifies `ROOT_B` while it runs alone. The third visit wakes `ROOT_A` in the same VM and verifies its original value. The time for all three ends 11 seconds after the third launch. Success needs exit status zero and the last line `both saved values verified after an idle wake`. The messages and the cleanup are the same. After `guest API pair failed. Do not use these two preparations again`, or if you lost the result, never run another trial on these preparations. Use `verify` below to check whether the pair is finished. An older helper bundle refuses this form and leaves both preparations unused. Follow the [instructions](../internal/engine/apple/README.md#let-one-project-sleep-and-wake). This is one scripted trial of the pinned API. It does not add idle sleep to your own projects.

To verify a finished pair again, use `stackfork doctor --guest-pair reopen ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. Put `reopen` only in that place, and give both checkouts in the order of the trial. It works after a successful run of any form above. The command checks every saved file, boots one new private VM on a copy of the disk and prints two new private URLs, first the one of `ROOT_A`. Keep them out of logs. Send one GET to the first URL, wait for its reply and send one GET to the second. The time for both ends 11 seconds after the launch. Success needs exit status zero and the last line `both saved values verified on a private copy`. The command never writes to the checkouts or to the saved files, so you can run it again. Every run reads the same saved state. It does not continue the pair, save new values or recover an interrupted trial. After `guest API pair not reopened, this call changed neither preparation`, correct the cause and run it again. The cause can be a busy port, another reopen of the same pair, the wrong order, an unfinished trial or a damaged file. Use a helper bundle from the same revision as the CLI. An older one refuses this form. Follow the [instructions](../internal/engine/apple/README.md#reopen-a-finished-pair).

To check whether a pair is finished after you lost the result, use `stackfork doctor --guest-pair verify ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. This is an experiment. Put `verify` only in that place, and first wait until the processes of the earlier command have exited. The files, the order of the checkouts and the bundle follow the rules of `reopen`, and both saved ports must be free. The command prints no URL and waits for no request. It checks every saved file, boots one new private VM on a copy of the disk and reads both values itself, each with a new challenge. Success needs exit status zero and `both saved values verified on a private copy` as the only output. It means that the pair is finished, so you can use `reopen`, `serve N` or `warm N`. It does not tell which command finished the pair or what the lost result was. The line without exit status zero confirms nothing. The command never writes to the checkouts or to the saved files, and it never finishes or repeats a save. After `guest API pair not verified, this call changed neither preparation. Repeat only verify`, you still do not know whether the pair is finished. The cause can be a busy port, another reader, the wrong order, an unfinished pair, a damaged file or a result that could not be printed. Correct it and run `verify` again, never a trial. If the message ends with `The private helper copy was not removed`, also remove the `/private/tmp/sf-pair-*` directory of this call. Use a helper bundle from the same revision as the CLI. An older one refuses this form. To go back, use `reopen` with the same files. Follow the [instructions](../internal/engine/apple/README.md#verify-a-pair-after-a-lost-result).

To read a finished pair only when you visit it, use `stackfork doctor --guest-pair serve N ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. This is an experiment. Put `serve N` only in that place, with one digit from 1 to 4 for `N`. The files, the order of the checkouts and the bundle follow the rules of `reopen`. The command prints two private URLs, first the one of `ROOT_A`, and starts no VM until a visit. Keep the URLs out of logs. Send `N` GET requests in total, one after the other, to either URL in any order. Each one boots a new private VM on a copy of the disk, verifies both saved values and gets `saved value verified` after that VM has shut down. A request that comes in the meantime gets a 503 and uses no visit. The whole session has 90 seconds, whatever the number, so four visits may not fit. A failed visit ends the session. Success needs exit status zero and a last line with your number, such as `both saved values verified on two visits`. For other numbers the line ends with `on one visit`, `on 3 visits` or `on 4 visits`. To withdraw the URLs earlier, interrupt the command and wait for it to exit. The command never writes to the checkouts or to the saved files. After `guest API pair not served, this call changed neither preparation`, correct the cause and run it again. Use a helper bundle from the same revision as the CLI. An older one refuses this form. To go back, use `reopen` with the same files. Follow the [instructions](../internal/engine/apple/README.md#serve-a-finished-pair-on-demand).

To let visits that follow each other closely share a VM, use `stackfork doctor --guest-pair warm N ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS`. This is an experiment. Put `warm N` only in that place, with one digit from 1 to 4 for `N`. Everything else follows the rules of `serve N`, also the two private URLs, the shared number of visits and the 90 seconds. The first visit boots a VM. If visits remain, the VM waits up to one second after a complete reply for another visit to either URL. It stops accepting visits eight seconds after launch. The next visit boots a new VM on a new copy of the disk. Each visit verifies both saved values again with new challenges and gets `saved value verified` while the VM still runs, so a reply does not confirm the shutdown. Success needs exit status zero and a last line with your number, such as `both saved values verified on two visits in a warm session`. For other numbers it has `on one visit`, `on 3 visits` or `on 4 visits`. That line also confirms the clean shutdown of every VM and the removal of every copy. A lost VM, a changed file or a failed visit ends the session, and nothing is tried again. The command never writes to the checkouts or to the saved files. After `guest API pair not served, this call changed neither preparation`, correct the cause and run it again. Use a helper bundle from the same revision as the CLI. An older one refuses this form. To go back, use `serve N` or `reopen` with the same files. Follow the [instructions](../internal/engine/apple/README.md#keep-the-guest-of-a-pair-between-visits).

A separate [build status sample](../internal/engine/apple/README.md#prepare-a-build-status-checkout) has its own commands. `stackfork doctor --guest-status-prepare ROOT` prints a new private state directory. `stackfork doctor --guest-status-check ROOT STATE_DIR` checks it and prints the saved loopback address. Both follow the path and flag rules of the API commands above. The commands for one sample refuse the other.

To prepare a build record, pipe one line to `stackfork doctor --guest-status-record`. The line has a 12-character lowercase hex revision, the build number and `passed` or `failed`, with one space between them. This works offline on every platform.
```sh
record=$(printf '%s\n' '1a2b3c4d5e6f 128 passed' | stackfork doctor --guest-status-record) || exit 1
```
The command prints exactly 32 bytes with no newline. Use them only after exit status zero, and keep the output private. The command does not check that the build ran. The [instructions](../internal/engine/apple/README.md#prepare-a-record-from-its-fields) have the input rules and time limits.

To store one build record in that sample, pipe the exact 32-byte record to `stackfork doctor --guest-status-create ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Follow the [instructions](../internal/engine/apple/README.md#store-a-record-with-the-normal-cli) for the trusted build, its digest and the record. This runs a local program on the Mac and boots one private VM. On success it prints only `status record stored and read back`. This does not show that the build ran. Each preparation gets one attempt. If the outcome is unknown or the CLI exits without a message, do not repeat `--guest-status-create` on that preparation. Wait for the helper and launcher to exit, then check the original record with `--guest-status-read`. A failed read does not prove that the write failed.

To verify that record after the writer exits, pipe the same 32 bytes to `stackfork doctor --guest-status-read ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. Follow the [instructions](../internal/engine/apple/README.md#read-a-record-with-the-normal-cli). Pass the digest that you recorded at build time. This runs the same local program and boots a new private VM on a copy of the disk. On success it prints only `status record verified`. This does not show that the build ran. The read leaves the preparation as it was and does not use the saved port. After a failure, correct the cause and run it again.

To serve a few reads of that record on the saved port, pipe the same 32 bytes to `stackfork doctor --guest-status-serve [--visits N] [--wait-port] [--warm] ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS`. This is an experiment. Follow the [instructions](../internal/engine/apple/README.md#serve-a-record-with-the-normal-cli). Pass the digest that you recorded at build time. The command prints one private loopback URL and keeps running. Keep the URL out of logs. The URL closes after two visits. To choose another number, use `--visits N` with one digit from 1 to 8, in that place only. If the saved port may still be busy after an earlier session, add `--wait-port` after `--visits N`. The command then waits up to 35 seconds for the same port and prints nothing during that time. The wait is part of the one-minute session, so less time is left for the reads. A program that accepts connections on the port ends the wait at once. The read command fails while the serve waits. Send that number of GET requests to the URL, one after the other. Each boots a new private VM on a copy of the disk and gets its reply after that VM has shut down. To let reads that follow within one second share a VM, add [`--warm`](../internal/engine/apple/README.md#keep-the-guest-between-visits) as the last option before `ROOT`. A reply then comes while the VM still runs, so it does not cover the shutdown. The VM shuts down after one idle second, and the next read at the same URL boots a new one. Success needs exit status zero and the last line `status record verified on two visits`. For other numbers the line ends with `on one visit` or, for example, `on 3 visits`. With `--warm`, only this line and the exit status confirm that every VM shut down cleanly and that its disk copy is gone. The URL alone proves nothing. The whole session has about one minute, whatever the number, so eight visits may not fit. To withdraw the URL earlier, interrupt the command and wait for it to exit. Closing the reader of its output does not withdraw a URL that was already printed. If the command is killed, its helper withdraws the URL and exits, but a private helper copy can stay on disk. Use a helper bundle from the same revision as the CLI. The serve leaves the preparation as it was. The message `guest status port is busy. Wait for the port or use --guest-status-read` means that the saved port was in use and no URL was printed. Run the serve again when the port is free, add `--wait-port`, or use the read command now. With `--wait-port`, the last try found the port in use, or another program listens on it. The port can become free after that try. The message `guest status record not served` means that the visits are not all confirmed, although a client may already have a verified reply. If the message says that the private helper copy was not removed, follow the instructions to remove it. Correct the cause and run it again for a new URL.

### engine
Let one Docker client run one fixed job, or the official `hello-world` image, in a private Linux VM. This is an experiment for Apple silicon.
```sh
stackfork engine serve-job BUNDLE SHA256 BOOT_INPUTS
stackfork engine serve-hello BUNDLE SHA256 BOOT_INPUTS BLOBS
```
`BUNDLE` is the directory of a trusted local build, `SHA256` is the digest of its `stackfork-guest` file, and `BOOT_INPUTS` is the directory of the pinned kernel files. Follow the [instructions](../internal/engine/apple/README.md#serve-the-job-from-the-ordinary-cli) to create them, and build the bundle from the same revision as the CLI. All paths must be absolute, without a trailing slash. The commands have no options and accept no global flags.

The command checks the files, prepares the VM and prints one line, such as `unix:///private/tmp/sf-docker-123/docker.sock`. It then stays in the foreground. In a second terminal, use the line for one Docker command:

```sh
docker --host unix:///private/tmp/sf-docker-123/docker.sock run --rm \
  local.invalid/job@sha256:4d2f7f9b5ed58031a1ec9dc28878583ad3cb5aec398a89bb74917d4bef77e2cf
```

The job writes fixed test data to stdout and stderr and exits with 43, so expect that exit status from `docker`. The endpoint accepts only this image and only these options. It refuses everything else and leaves the job available. The first accepted command uses up the endpoint. A client has two minutes to start it.

`serve-job` exits with zero after Docker's socket accepted the complete output and exit status, the VM shut down, and the socket and the private files are gone. The exit status of the job doesn't change that. Any other result exits with one and a message on stderr:

- `guest job endpoint not started. Check the bundle, its SHA-256 and the boot inputs`: no URL was printed and no VM started. The preparation has 30 seconds, so a slow volume can also be the reason.
- `guest job endpoint closed, no Docker client used it in time`: no VM started.
- `guest job not confirmed. Do not rely on the output of the Docker client`: the command was stopped, or the job, the client or the shutdown failed. The job may have run.
- `guest job delivered, but its private files were not removed`: the result is complete.

A failure can also end with `Its private files were not removed`. The command never deletes a file or directory that took the place of its own. Remove what is left in the `/private/tmp/sf-docker-*` and `/private/tmp/sf-job-*` directories of this run yourself.

`serve-hello` works in the same way for one published linux/arm64 version of `hello-world`. `BLOBS` is a directory with the manifest, the config and the layer of that version, each named by its SHA-256. Stackfork doesn't download them. The [instructions](../internal/engine/apple/README.md#run-the-official-hello-world-image) list the names. Then use the line for one Docker command:

```sh
docker --host unix:///private/tmp/sf-docker-123/docker.sock run --rm hello-world
```

Expect the text of the official image and exit status 0. The endpoint accepts only this exact name, without a tag, a command or other options. Its messages are the same, except that a refused start also names the image files: `guest job endpoint not started. Check the bundle, its SHA-256, the boot inputs and the image files`.

The command never repeats a job. Start it again for another run. To stop it, press Ctrl-C and wait for it to exit. It doesn't read a checkout or its state, contact a Docker daemon or change your Docker context. `stackfork up` still uses Docker.

### version
Print the version.
```sh
stackfork version
```
