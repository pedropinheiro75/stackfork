# Project page: API contract and file ownership

The design is in `design.md` and `prototype/` (the prototype's `data.js` is the
shape every UI part renders). This file fixes the JSON the server returns so
the parts can be built in parallel. Field names are snake_case. Times are RFC 3339.

## Routes

| Route | Owner | Returns |
|---|---|---|
| `GET /api/project?name=NAME` | B | `Project` (below) |
| `GET /api/project/resources?name=NAME&range=15m\|1h\|6h` | A | `Resources` (below) |
| `GET /api/project/resources?project=PROJECT&range=…` | A | the same, for the repository of one environment. The page of a branch uses it. Unknown environment: 404 |

`GET /api/project` also takes `checkout=KEY` (a checkout `key`) (default `main`): the checkout whose run history fills `recent_runs`.

`NAME` is the repo name as the Repos list shows it (`repos.Repo.Name`); when two
repos share a name, `path=` (the main checkout path) disambiguates. Unknown
project: 404 `{"error": "..."}`. Both routes are read-only GETs with the
dashboard's usual Host check; no token needed (same as `/api/instances`).

The page view is `#project/NAME` (query part after `?`: `mode=container|hybrid`,
`checkout=<checkout key>`). The Repos list links each repo name to it.

## Project

```json
{
  "name": "acme-web", "path": "/abs/main/checkout", "default_branch": "main",
  "default_mode": "container", "modes": ["container", "hybrid"],
  "knowledge": {"state": "verified|draft|borrowed|none", "from": "worktree name when borrowed", "verified_at": "..."},
  "live": {"on": false, "state": "off|on|paused", "reason": ""},
  "entry": {"state": "recorded|guessed|none", "target": "app:5173 on host|nginx:80/", "url": "http://…"},
  "checkouts": [Checkout],
  "branches_not_checked_out": [{"branch": "backup/x", "upstream": "none|ahead N behind M"}],
  "workflow": {"container": Graph, "hybrid": Graph},
  "config": {
    "secrets": [ {"name","reference","status","source","from","hint"} ],
    "env_overrides": [ {"service","name","value","masked","checkout"} ],
    "branch_cleanup": "off|suggest|auto"
  }
}
```

`Checkout`:
```json
{"key": "<main, or the worktree path>", "branch": "feature/invoices", "path": "…", "main": false,
 "changes": true, "ahead": 3, "behind": 12, "upstream": "origin/feature/invoices",
 "mode": "hybrid", "state": "running|partial|starting|stopped|no-stack", // what runs; view has every state
 "project": "sf-…",                      // instance name, "" when no stack
 "lane": 2,                               // the colour of the branch, 1 to 4; absent for the branch that the others fork from
 "view": View,                            // absent when no stack
 "open_url": "http://…",                  // Open App target, "" when none
 "last_run": {"id": 44, "command": "start-env", "outcome": "succeeded|failed|running", "mode": "hybrid",
              "failed_step": "", "started_at": "…", "duration_ms": 52000,
              "steps": {"<step id>": {"state": "succeeded|failed|skipped|running|pending", "ms": 4200, "reason": "",
                          "log_tail": "last 30 lines, failed steps only (logs are redacted when written)"}}}}
```

`View` is the server's decision about the instance (`inventory.Decide`). The page shows it and decides nothing:
```json
{"state": "running|partial|starting|changing|unconfirmed|unknown|sleeping|stopped|missing-checkout|missing-branch",
 "tone": "ok|busy|attention|failed|off", "glyph": "◐", "label": "Partial",
 "reason": "db is down",                 // the second line, "" when the state says it all
 "detail": "step 3 of 6: migrate",       // tooltip
 "problem": "Seed failed",               // a failed operation, beside the state
 "live": true,                           // services run, or may run
 "blocked": "Docker does not answer",    // only open and run can work now
 "actions": [{"id": "up|down|restart|wake|open|run|clean", "label": "Start", "url": "wake and open", "service": "host:web, the one app a restart is about", "run": 7}]}
```
The first action is the row's button. The rest go in its menu.

`Graph` (one per mode; built by `lifecycle.PlanGraph(plan, mode)` from the same
rules the runner uses: `Plan.ForMode`, seed decision, host steps, derived plan
when no knowledge):
```json
{"nodes": [
   {"id": "start", "kind": "terminal"},
   {"id": "secrets", "kind": "step", "step_kind": "secrets", "where": "stackfork|docker|host",
    "service": "", "title": "secrets", "subtitle": "preflight", "command": "resolve secrets",
    "command_expanded": "", "once": "", "plan_state": "at-start|verified|trusted|draft|untrusted|derived",
    "skip_reason": "", "in_mode": true},
   {"id": "mode", "kind": "decision", "label": "Mode?", "branches": ["container","hybrid"]},
   {"id": "new-volume", "kind": "decision", "label": "New data volume?", "branches": ["yes","no"]},
   {"id": "ready", "kind": "terminal", "entry_url": "…"}],
 "edges": [{"from": "start", "to": "secrets", "label": ""},
           {"from": "mode", "to": "up", "label": "container"}],
 "parallel": [["api","app"]]}
```
A step node also carries `"recent_runs": [{"id": 44, "state": "failed", "ms": 4200, "started_at": "…", "reason": ""}]`,
the last 3 runs that ran that step (newest first) for the `checkout=` checkout, omitted when none.

When the plan has two modes, each mode branch ends on its own terminal: `ready` (first mode) and `ready-<mode>` (the others), each `in_mode` only in its mode.

Host apps that start together are listed in `parallel`. An unlabelled predecessor links to every member with the label "start together". A decision (Mode, New data volume) links to the group through its first member only, with the decision's own branch label (`yes`, `no`, a mode name); the rest of the group follows from `parallel`.

Every step node has `in_mode` (false = shown dimmed on the inactive branch).

## Resources

```json
{"range": "6h", "since": "…", "interval_s": 10, "short_history": true,
 "machine": {"cores": 10, "memory_bytes": 34359738368},
 "totals": {"cpu_pct": 110.5, "mem_bytes": 3758096384, "disk_bytes": 4187593113,
            "volumes_bytes": 2147483648, "images_bytes": 1932735283},
 "series": [ {"project": "sf-acme-web-88aaf640eb6f", "checkout": "main", "kind": "app|database|host-app|utility",
              "service": "app", "where": "docker|host",
              "points": [[unix_seconds, cpu_pct, mem_bytes], …]} ],
 "services": [ {"project": "sf-acme-web-88aaf640eb6f", "checkout": "main", "service": "app", "where": "docker|host", "image": "acme-web-app:dev",
                "pid": 0, "state": "running|stopped|starting",
                "cpu_pct": 6.2, "mem_bytes": 1825361100, "mem_limit_bytes": 2147483648,
                "disk_bytes": 0, "uptime_s": 7200} ],
 "disk": [ {"project": "sf-acme-web-88aaf640eb6f", "checkout": "main", "volumes_bytes": 854589440} ],
 "images": [ {"name": "postgres:17", "bytes": 459276288} ]}
```
`checkout` is the name of the branch. Two worktrees can have the same one, such
as two that are detached at one commit. `project` tells them apart.

A stopped period is a gap: no points for that span (never zeros). An empty
`points` list means "collecting samples".

A running or starting service with no CPU and memory reading has
`sample_missing: true`. Its CPU and memory fields stay at zero for compatibility.
The CPU and memory totals include only services with readings. Hide those
totals if any service in the group has the flag. A measured zero has no flag.

`sampled_at` records the last sampler tick, even when Docker checks pause.
History can include points from before sleep. Docker and host services
keep separate histories even when they share a name. A tick that misses
a service clears its current reading. A change to the host PID or start
time also makes the previous reading unavailable.

A Docker reading belongs to the running containers seen in inventory.
If a container changes or the replica count changes, the dashboard waits
for matching IDs from Docker stats. Missing IDs or an incomplete set
leave a gap in the series. Earlier points stay in the service history.
A cached inventory can still show the previous containers until it refreshes.

If Docker stats fails, `stats_error` warns that the dashboard can still
show the last reading for an active Docker service. That reading expires
six hours after collection or when the container IDs change. Cards with
active Docker services omit memory during the failure.

When `disk_deferred` is true, the dashboard skips the Docker disk query.
Sizes come from the last available reading. A zero total in this state can
mean there is no reading yet. The field is absent during normal polling.

## File ownership (each agent edits only its files; shared files below are done)

- **A (metrics backend):** new `internal/metrics/` (sampler, ring buffer, docker stats, volume and image sizes, host app samples via the existing host process code), `internal/dashboard/project_resources.go` (`handleProjectResources`, starts/stops the sampler with the server).
- **B (project read model):** new `internal/lifecycle/plangraph.go` (+ tests), `internal/dashboard/project.go` (`handleProject`).
- **C (page shell, checkouts, config):** `internal/dashboard/static/project.js`, `internal/dashboard/static/project.css`, the `#view-project` markup in `templates/index.html.tmpl` (already stubbed), the Repos list link to the page (`templates/repos.html.tmpl` name cell only).
- **D (workflow canvas):** `internal/dashboard/static/project-workflow.js`, `project-workflow.css`. Exposes `window.sfProjectWorkflow.render(el, project, {mode, checkout, onSelect})`.
- **E (resources charts):** `internal/dashboard/static/project-resources.js`, `project-resources.css`. Exposes `window.sfProjectResources.render(el, resources, {range, onRange})`.

Shared, already in place: routes in `dashboard.go`, stub handlers, the empty
static files and their `<script>`/`<link>` tags, `<main id="view-project">`.
C wires D and E into the page.
