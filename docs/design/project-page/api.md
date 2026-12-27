# The page of a repository: its API

The JSON that the tabs Startup and Resources read. The server writes the rest of
the page (`GET /fragments/repository`). Field names are snake_case. Times are RFC 3339.
`design.md` and `prototype/` are the first design of the page, before it had tabs.

## Routes

| Route | Returns |
|---|---|
| `GET /api/project?name=NAME` | `Project` (below) |
| `GET /api/project/resources?name=NAME&range=15m\|1h\|6h` | `Resources` (below) |
| `GET /api/project/resources?project=PROJECT&range=…` | the same, for the repository of one environment. The page of a branch uses it. Unknown environment: 404 |

`GET /api/project` also takes `checkout=KEY` (a checkout `key`): the checkout whose earlier runs fill `recent_runs`. Without
it the server takes the one with the newest run that ended. An empty `checkout=` takes none. `checkout` in the answer says which one it is.

`NAME` is the repo name as the Repos list shows it (`repos.Repo.Name`); when two
repos share a name, `path=` (the main checkout path) disambiguates. Unknown
project: 404 `{"error": "..."}`. Both routes are read-only GETs with the
dashboard's usual Host check; no token needed (same as `/api/instances`).

The page is `#project/NAME`, `/startup`, `/resources` and `/configuration`. Its query has
`path=`, `mode=container|hybrid`, `checkout=<checkout key>` and `step=` for Startup, and
`range=` for Resources. The Repos list links each repo name to it.

## Project

How the repository starts in each mode, and the last run of each checkout. What the page
shows of a branch, a secret or a setting is not here: the server writes it.
```json
{
  "name": "acme-web", "path": "/abs/main/checkout",
  "default_mode": "container", "modes": ["container", "hybrid"],
  "checkout": "main",                      // whose earlier runs the steps carry, or ""
  "checkouts": [Checkout],
  "workflow": {"container": Graph, "hybrid": Graph}
}
```

`Checkout`:
```json
{"key": "<main, or the worktree path>", "branch": "feature/invoices",
 "project": "sf-…",                      // instance name, "" when no stack
 "lane": 2,                               // the colour of the branch, 1 to 4; absent for the branch that the others fork from
 "last_run": {"id": 44, "command": "start-env", "outcome": "succeeded|failed|running", "mode": "hybrid",
              "failed_step": "", "started_at": "…", "duration_ms": 52000,
              "steps": {"<step id>": {"state": "succeeded|failed|skipped|running|pending", "ms": 4200, "reason": "",
                          "log_tail": "last 30 lines, failed steps only (logs are redacted when written)"}}}}
```

`Graph` (one per mode; built by `lifecycle.PlanGraph(plan, mode)` from the same
rules the runner uses: `Plan.ForMode`, seed decision, host steps, derived plan
when no knowledge):
```json
{"nodes": [
   {"id": "start", "kind": "terminal"},
   {"id": "secrets", "kind": "step", "step_kind": "secrets", "where": "stackfork|docker|host",
    "service": "", "title": "secrets", "subtitle": "preflight", "command": "resolve secrets",
    "command_expanded": "", "once": "", "plan_state": "at-start|verified|trusted|draft|untrusted|derived",
    "source": "", "skip_reason": "", "in_mode": true},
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
A step that both modes have after they part has a node in each branch. The one of the viewed mode has the id of the step, as a run has it. The other one is `<id>-<mode>`.
The id of a step can be any text, so an id that a step has already (`ready`, `mode`) gets a `-` at its end on the other nodes.

Host apps that start together are listed in `parallel`. An unlabelled predecessor links to every member with the label "start together". A decision (Mode, New data volume) links to the group through its first member only, with the decision's own branch label (`yes`, `no`, a mode name); the rest of the group follows from `parallel`.

Every step node has `in_mode` (false = shown dimmed on the inactive branch).
A derived step has `source`: where stackfork found it, such as `adapter .stackfork/app.compose.yaml`.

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
 "images": [ {"name": "postgres:17", "bytes": 459276288} ],
 "branches": [ {"project": "sf-acme-web-88aaf640eb6f", "branch": "main", "lane": 0, "state": "running",
                "tiles": {"app": "node", "db": "postgres"}} ]}
```
`branches` has every environment of the repository, also one that is stopped.
`lane` is its colour, as in the tree: 0 for the trunk, 1 to 4 for the others.
`state` is the one of its view, and `tiles` has the kind of each container.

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

When `disk_pending` is true, the first count of the sizes is on its way, which
can take many seconds after the dashboard starts. When `disk_failed` is true,
it failed, and the next try comes a minute later. In both cases the sizes are
zero and say nothing. Sizes from an earlier count stay when a later one fails.

## Where it is

- `internal/metrics/` and `internal/dashboard/project_resources.go`: the samples and the sizes.
- `internal/lifecycle/plangraph.go` and `internal/dashboard/project.go`: the steps and the last runs.
- `internal/dashboard/repository.go`, `templates/repository.html.tmpl` and `static/repository.js`: the page and its tabs.
- `static/project-workflow.js` draws the tab Startup, and `static/project-resources.js` the tab Resources and the measures of one branch.
