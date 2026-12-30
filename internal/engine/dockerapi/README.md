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

A refused create request can take 10 seconds in total, for its body and the
reply. An incomplete body gets the same 400 as any other unsupported request,
after 5 seconds. These limits replace the server's own read and write timeouts.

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

## Run one approved Compose job

`ComposeJob` answers a single `docker compose up` with the result of a Go
function. It starts no container and has no access to files, commands or the
network. No product command uses it yet, and nothing connects it to a guest.
A successful run shows only that the installed client accepts the protocol.
Docker stays the default for `stackfork up`.

The owner calls `NewComposeJob` with a context, a `ComposeProject` and the
function. The project has three values:

- **Name.** The Compose project name.
- **Directory.** The absolute path of the directory with `compose.yaml`. The
  handler can't look at the disk, so the owner must resolve symbolic links.
- **Image.** The digest of the image config that the owner chose for
  `hello-world`. The handler doesn't check that this image exists.

The function gets only a context. No value from the client reaches it. It
returns stdout, stderr and an exit code, with the same limits as `Job`.

### What Compose can send

The only accepted project file is this one, with the approved name:

```yaml
name: my-project
services:
  hello:
    image: hello-world
    pull_policy: never
    network_mode: none
```

Run plain `docker compose up` in the approved directory, with no override
file. The profile was captured from Docker CLI 29.8.2 and Compose 5.5.0 on
API 1.51. The client puts its own version in the create request, so another
Compose version is refused.

Every accepted method and target is on a fixed list, and a request must match
it byte for byte. The create body has only one accepted form. It holds the
project name, the directory, the image digest and the hash that Compose
computes for the service. Another image, option, service, project or directory
is refused with an error. A refused request doesn't use up the job.

The headers that decide how a request is read must also match. Create needs
exactly one `Content-Type`, `application/json`. Attach needs exactly one
`Upgrade: tcp` and one `Connection: Upgrade`. Every other request, including
create and discovery, must have no `Upgrade` header, not even an empty one. A
second value is refused, even if it repeats the first.

The client gets the container ID, its name, its state and the five labels that
it needs. The replies leave out the directory. Networks and volumes are always
empty. In a terminal, Compose first asks for the engine information and gives up
without it. The reply has only a version, an operating system and an
architecture.

### Order of events

1. The client creates the container and attaches to its output. Each step is
   accepted once.
2. The client sends the start request and opens the event stream, in any order.
   The start reply waits for the event stream. Without that stream, nobody
   would learn how the job ended, so the start gets an error. A client that
   closes its side of the start request during this wait also gets an error. The
   job doesn't start, and another start request can still follow.
3. The function runs once.
4. The handler sends the output and closes its side of the stream. It then
   waits until the client closes the other side.
5. The handler sends the `die` event. The client answers it with an inspection
   and gets the exit code there.
6. The job ends without an error only after the socket takes that inspection
   reply.

Step 4 is necessary. Compose stops reading the output as soon as it sees the
`die` event. In a trial without the wait, it printed less than 16 KB of 1 MiB
and still exited with 0.

### What the owner can conclude

A nil `Err` means that the handler saw these three things, in this order:

- The socket took the complete output.
- The peer that attached had closed its side of the stream.
- The socket took an inspection reply with the exit code.

Compose closes the stream after it has read the output, and asks for the
inspection after the `die` event. Another program can close the stream with
unread bytes in the socket. The inspection can also come from a different peer
than the one that attached, because the handler can't tell the peers of a
socket apart. So a nil `Err` doesn't prove that the original client read the
output or the exit code, or that it displayed them.

### Limits and failures of a Compose job

The limits of `Job` also apply here, except for the output. The client has 30
seconds to read all of it, because Compose is slow with many short lines. It
then has 5 seconds to ask for the exit code.

| What happens | What the client shows | `Err` |
|---|---|---|
| The function returns exit code 0 | exit 0 | nil |
| The function returns another exit code | `exited with code 17`, but exit 0 | nil |
| The function or its output fails | `job failed`, exit 1 | the reason |
| Ctrl-C with redirected output | `Stopped`, exit 130 | client disconnected or stopped the job |
| Ctrl-C in a terminal | `job was stopped`, exit 1 | client stopped the job |
| The `d` key in a terminal | exit 0 | client disconnected |
| The client is killed | nothing | client disconnected |

The `d` key detaches the client. No job can go on without its client, so the
function is canceled, although Compose exits with 0.

**Don't use the exit code of `docker compose up` as the result.** Plain `up`
exits with 0 even when the container fails. The owner's function knows the exit
code. `Err` tells whether the job went through every step above.

After Ctrl-C, Compose looks for the container and sends a stop request. With
redirected output, it closes the event stream first. The lost stream and the
stop both cancel the function. One list still shows the container of a canceled
job, or Compose would not send the stop.

`Err` gives the first reason. If a stop, a lost client or the owner ends the job
while the client is still reading the output, the broken stream doesn't replace
that reason. If the delivery fails first, a later stop doesn't replace the
delivery error.

The stop gets a success reply only after `Done` closes. If the function is
still running after 5 seconds, the stop gets an error and `Done` stays open. A
client that closes its side of the stop request before `Done` gets the same
error at once, but the job is still canceled. A server that shuts down at
`Done` must let active requests finish, or the client can lose this reply.

A job never runs twice. After it ends, another `docker compose up` fails before
it creates anything. Create a new `ComposeJob` for another run.

Every process that can open the socket has the same rights. The owner must keep
the socket private. Two owners need two jobs and two sockets. A handler refuses
the names and IDs of the other.

### Why it works this way

- **An exact profile.** Parsing the options and rejecting the unsafe ones would
  accept more Compose versions. It would also need a rule for each new field.
  An exact comparison refuses what it doesn't know.
- **An error at the inspection.** A `die` event with a nonzero code leaves the
  client at exit 0. Closing the event stream gives exit 1, but the message is
  only `EOF`. An error for the inspection gives exit 1 and a clear message.
- **A separate type.** `docker run` waits on its own request, and Compose uses
  the event stream. Both types share the one-use stages, the limits and the
  cleanup. `Job` accepts no Compose request.

These are still unsupported: `up --detach`, `down`, `ps`, `logs`, `run`,
`exec`, more services, builds, pulls, ports, volumes, networks, environment
variables, other images and other Compose versions.

### Test the Compose job

Run `go test -race ./internal/engine/dockerapi` for the protocol, refusal,
limit and two-owner tests. They use in-memory connections.

With the Docker CLI and `docker-compose` on macOS or Linux, run
`go test -race -tags enginecli -count=1 -run TestDockerComposeJob ./internal/engine/dockerapi`.
It runs `docker compose up` with a temporary home directory, project, Docker
configuration and socket. It checks the output, exit codes, refused projects, a
failed function, Ctrl-C, a killed client, a second run and two owners.
`-run TestDockerComposeTerminal` runs the client in a terminal of its own, with
the system's `script` command. It checks one complete run and the Ctrl-C key.
