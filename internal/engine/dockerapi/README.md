# Docker client discovery experiment

`Handshake` is a test peer for the Docker CLI. It advertises API 1.51
for the experimental Linux arm64 guest. Ping and version discovery
are its only operations. It cannot see any containers, start the VM or forward
requests to another engine. This package never opens a socket. The only
listener in the product is the one that you start for
[one approved job](#run-one-approved-job).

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

## Run one approved job

`Job` answers a single `docker run --rm <image>` with the result of a Go
function. It starts no container, pulls no image and runs no command.
A successful run shows only that the client protocol works. It says
nothing about support for real containers. The product uses `Job` only for
[`stackfork engine serve-job`](../apple/README.md#serve-the-job-from-the-ordinary-cli)
and [`stackfork engine serve-hello`](../apple/README.md#run-the-official-hello-world-image).

The owner calls `NewJob` with a context, one exact image reference and
the function. The reference needs a registry host or namespace and a
sha256 digest, without a tag. The function gets only a context. No value
from the client reaches it. It returns stdout, stderr and an exit code.
Each stream can hold up to 1 MiB.

`NewHelloJob` is the only exception to the digest. It accepts the literal name
`hello-world`, which is what the client sends for `docker run --rm hello-world`,
and no other spelling. A name says nothing about the content, so the owner must
choose and check the image itself. `NewJob` still refuses the name.

### What the client can send

The accepted create body is the exact one captured from Docker CLI
29.8.2 on API 1.51. Any other body is refused with 400, including one
with a changed option, an extra or duplicate field or another image. A
refused create doesn't consume the job. Another client version can send
a different body and be refused.

Only the console size can vary. The client sends `[0,0]` when its output
is redirected and `[rows,columns]` when it runs in a terminal. A terminal
size needs two numbers from 1 to 65535, in plain decimal without leading
zeros. The size is checked and then dropped. The function never gets it.
The job has no terminal of its own, so the `-t` option is still refused.

The client must then attach, wait for removal and start, in that order.
Each step is accepted once. A repeated or early request gets 409 and
leaves the job as it was. After an accepted create, the job can't be used
again, even if it never ran. Create a new `Job` for another run.

The function runs only after the attach reply, the wait headers and the
start reply are sent. A request that arrives before an earlier reply is
sent can't run it early.

### Limits and failures

| Step | Limit |
|---|---|
| Receive the create body | 5 seconds |
| From create to start | 10 seconds |
| Run the function | 30 seconds |
| Send the output, and each reply | 5 seconds |

What the client shows depends on where the job fails:

- **The create request is refused.** The client exits with 125 and prints
  the reason for the refusal, such as
  `unsupported container options or image`. That request can't run the
  function.
- **The function or its output fails, and the wait reply arrives.** The
  client exits with 125 and prints `job failed`. The output stream closes
  before this reply is sent. The client can already have part of the output.
- **The wait reply is lost, or the job ends before the function runs.** The
  client may never show `job failed`. Don't rely on its message, exit code
  or output.

The client never gets the owner's private reason. After an accepted create,
the owner must check `Err` once `Done` closes. The exit code is sent only
after the socket accepts the complete output. This doesn't prove that the
client printed it.

`Withdraw` ends a job that no client has created yet, with the reason
`ErrWithdrawn`. After an accepted create it does nothing. An owner can use
it to stop waiting for a client without a risk to a job that has begun.

The job stops when the owner cancels the context or the client closes
its wait connection. Before wait, a lost client can go unnoticed until
the setup limit. The handler refuses `kill`, so Ctrl-C in the client doesn't
reach the function. The function continues until it returns, the client
exits or the run limit ends.

`Done` closes after the job ends, every accepted request has left its
handler and the function has returned, if it ran. A reply that the client
doesn't read can delay `Done` until its limit in the table. If the function
ignores cancellation, a client that is still waiting gets its error on
time, but `Done` stays open. `Done` doesn't cover refused requests or the
HTTP server, which can still be closing a connection.

After `Done` closes, `Err` gives the reason for a failure. A nonzero exit
code is not a failure.

### Test the job

Run `go test -race ./internal/engine/dockerapi` for the lifecycle and
refusal tests. They use in-memory connections and compare the create body
with digests of the redirected and terminal captures.

Use the opt-in Docker CLI command above with `-run TestDockerJob` to run
the installed client against a private socket and an empty configuration.
It checks output and exit codes, refused options, a failed function and a
killed client. `-run TestDockerHello` checks only a successful run and refused
requests for the literal name `hello-world`. Output is redirected in both
tests, so they don't cover a client in a terminal.
