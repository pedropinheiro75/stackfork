# Docker client discovery experiment

`Handshake` is a test peer for the Docker CLI. It advertises API 1.51
for the experimental Linux arm64 guest. Ping and version discovery
are its only operations. It cannot see any containers, start the VM or forward
requests to another engine. There is no listener in the product.

Run `go test ./internal/engine/dockerapi` for the in-memory protocol tests.
On macOS or Linux with the Docker CLI, run the opt-in check with
`go test -tags enginecli -count=1 -run TestDockerClient ./internal/engine/dockerapi`.
It uses a temporary Unix socket and an empty Docker configuration.
The client must ping, fetch the version at the negotiated path, report
an error for a forced older version and refuse a container listing.
The check expects a client that supports both 1.50 and 1.51.

## Read a single project snapshot

`ProjectView` adds a read-only list to the handshake. The caller must
authorize the project and supply one trusted snapshot. A snapshot holds
up to 16 services. It never refreshes, joins projects or contacts the
host daemon. Discard it when the project changes.

This experiment covers the fields used by Stackfork inventory and
cascade checks. It returns names, IDs, Compose project and service
labels, running or exited status and an optional TCP mapping on IPv4
loopback. The root label is present with an empty value to keep host
paths private. Image details, timestamps and resource usage
are outside the profile. Ignore other CLI columns that display defaults.

A running service can have an observed health state of `starting`,
`healthy` or `unhealthy`. Without an observation, inspection omits
`State.Health`. The handler never runs a check or returns its output.
The inventory reader can request details for an unhealthy service by
short ID. The handler refuses that lookup, so the detail stays empty.

Use `GET /v1.51/containers/json` to list the snapshot. The default is running
services. The endpoint accepts `all=1` and the Docker CLI's canonical
label equality filters for a project and a service. It also accepts a
check for the Compose config hash label. It rejects other
encodings and options. A foreign project filter returns an empty list.

Use the same opt-in command with `-run TestDockerList` to check the
running list, all services, ports, exit status and filters. All records
are synthetic. Only the opt-in test opens a private socket.

Run `go test -race -tags enginecli -count=1 -run TestEngineInventory ./internal/inventory`
to exercise the existing inventory and cascade readers with the same CLI.
The test checks running and exited services, port mappings, project
filters and the difference between an empty project and a failed query.
It uses a private Unix socket and a temporary client configuration.

## Compose status

Compose can inspect a container returned by the list using
`GET /v1.51/containers/<full-id>/json`. Both calls see the same snapshot.
Inspection includes only the ID, name, public labels, state, exit code,
observed health status when available and loopback ports. Short IDs,
names and foreign IDs get 404. There is no lookup outside this view.
The view cannot filter by checkout path, so it cannot replace the
existing checkout guard.

With the standalone `docker-compose` CLI available, run
`go test -race -tags enginecli -count=1 -run TestComposePS ./internal/engine/dockerapi`.
The test exercises the project's status parser against Compose output
from a private test socket. Only the synthetic API service has the
config hash label. The CLI should find that service and its loopback
mapping. A different project should have no rows.

## Check one running service

On macOS and Linux, a trusted supervisor can build one `LaunchView` for
an admitted single-service plan. It must associate the plan with the
correct boot, route and wake gate. The client cannot select that route.
Each view gets a fresh container ID, even if a restored journal repeats
a generation. Keep the same view for the life of the launch.

A list or inspection checks the boot and saved ready generation before
and after a running check. The check must honor cancellation and has a
three-second budget. Cancel queued checks on retirement. If cancelling
a status exchange would close a shared connection, drain the exchange
within that budget and discard the result. If the observation fails or
the launch retires, the request gets 503. A response admitted before retirement can
finish. A replacement view returns 404 for the previous ID.

The view reports only a running service. It has no port mapping, health,
exit history or Compose config hash. Use the opt-in Docker CLI command
above with `-run TestDockerLaunch` to check that sleep makes a list fail
instead of returning stale rows.
