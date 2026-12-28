# Offline Compose plans

`FromIsolated` reads the in-memory model returned by `compose.Isolate`.
Supply the trusted checkout root, branch and available guest budget.
The planner checks the derived project name, escaped root label and
project network. It returns services in name order or rejects the whole
project. It does not resolve images, reserve resources or start jobs.

This first profile covers up to 16 independent read-only services on
the default network. Each needs a lowercase DNS label, a repository
path with a SHA-256 digest, one ephemeral IPv4 loopback TCP mapping,
a CPU limit in whole millicores (at least 10), a positive memory limit
in whole MiB written as `64m` or similar, and a positive task limit.
The image reference is a selection key. A caller still needs to verify
the image, enforce launch policy and reserve the budget atomically.

The planner rejects extra fields, including commands, builds, mounts,
environment variables, credentials, health checks, dependencies, restart
policies and custom labels. It cannot detect fields that Compose or
isolation already removed, such as the original published port. Never
use this check as a substitute for validating source files.

The synthetic input in `testdata` uses a placeholder image repository.
From that directory, reproduce the model without pulling an image with
`docker compose -p sample -f compose.yaml config --no-interpolate --format json`.
The tests read the saved output and apply Stackfork isolation. No Docker
daemon is needed. On Apple silicon, `doctor --guest-prepare` uses the
same saved rendering after verifying the exact source file. It never
renders a different project. See the [guest trial](../apple/README.md#check-a-prepared-api-without-booting-a-vm).

The separate build status sample is in `testdata/status`. It has the same
limits and differs only in the service name, image and target port. Run
the same Compose command from that directory to reproduce its rendering.
`doctor --guest-status-prepare` accepts only this source file. See
[Prepare a build status checkout](../apple/README.md#prepare-a-build-status-checkout).

## Evaluate dependencies offline

Use `PlanLaunch` to retain required dependencies from a rendered model.
The original `FromIsolated` entry point still rejects dependencies.
Both profiles keep the same image, port and resource limits. Neither
accepts health check commands. Optional edges, restart rules, cycles
and references to missing services are unsupported.

1. Supply the saved nonzero generation when planning. Keep the returned
   launch handle with the jobs for that attempt, even after a restore.
2. Call `Check` with the current project, generation, target service and
   one fresh snapshot of observations. Record manual stops as `stopped`.
   Only natural exits have an exit code.
3. Check the error first. A foreign launch, duplicate service or invalid
   state invalidates the whole snapshot. Missing observations block
   the corresponding dependencies. Blockers appear in service name order.

`service_started` requires a running process. `service_healthy` also
requires a positive health observation. `service_completed_successfully`
requires a natural exit with code zero. The decision covers direct
dependencies at that instant. The supervisor must enforce each service's
own prerequisites and discard decisions after a state change.

Run `go test -run TestLaunch ./internal/engine/composeplan` to exercise
the offline checks. The application launcher still accepts only the
independent API sample.

The dependency sample uses a placeholder image and does not run it.
To reproduce the fixture, run the following command from
`testdata/dependencies` and compare its output with `rendered.json`.

```sh
docker compose -p sample -f compose.yaml config --no-interpolate --format json
```

This profile checks current state. A service that already exited cannot
satisfy `service_started`, even if it previously ran. Use the completion
condition for a setup job. A trusted observer must supply health.

## Plan a prepared snapshot

Use `FromSnapshot` for a private `compose.json` written by
`stackfork prepare --random-ports`. Check the source files, manifest
identity and saved digest first. The snapshot must use Stackfork's
canonical JSON format and fit in 1 MiB.

Compose can emit null command and entrypoint fields, an empty IPAM
object and a decimal memory limit in bytes. The snapshot reader accepts
these defaults and requires exact whole MiB. Empty command arrays and
custom IPAM settings remain unsupported. The original in-memory planner
still requires the narrower model.

For a single service prepared with a stable port, use `FromStableSnapshot`.
Check the same inputs first. Supply the exact allocation from the trusted
manifest. The snapshot must have one loopback TCP mapping for that
service, target and host port. The planner checks the host port as a
decimal string and returns the same service plan as the random profile.
Reserve the validated host port separately. If it is busy, stop before
launch. The random profile still rejects published ports.

## Plan a prepared project with dependencies

Use `PlanPrepared` for a project of up to 16 services prepared with
stable ports. It combines the snapshot reader with the dependency checks
of `PlanLaunch`. It only plans. No launcher uses it yet, and
`stackfork up` still uses Docker.

1. Check the source files, manifest identity and saved digest.
2. Supply the snapshot, a nonzero generation and all port allocations
   from the manifest. Their order does not matter.
3. Keep the returned value with the jobs for that attempt. `Bindings`
   lists each approved service with its host port, in name order.
   `Launch` returns the dependency graph for that generation.
4. Before a launch, check the image policy, then reserve the budget and
   every host port. If a port is busy, stop. Never pick another one.
5. Call `Check` on the graph before each start, as described in
   [Evaluate dependencies offline](#evaluate-dependencies-offline).

Every service needs exactly one allocation and one mapping. The service,
target and host port must all match. Services can share a target, but not
a host port. A missing, extra, repeated or stale allocation rejects the
whole project. So does a service without a published port. The planner
never fills in a port or drops a mapping that has no match.

Health check commands remain unsupported in the model, so a trusted
observer must supply health. Stable ports outside Stackfork's allocation
range are not refused here. A caller that needs that range must check it.

Run `go test -run TestPrepared ./internal/engine/composeplan` to exercise
these checks offline.
