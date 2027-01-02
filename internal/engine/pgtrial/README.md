# PostgreSQL session trial

This package exercises one session with simulated replies and stand-in
processes. Only tests and the guest fixture supply a launcher. No CLI command or guest starts
a database through this package.

Use a fresh runtime and a deadline for each attempt. Call `CheckIdentity`
to check the pinned version, database, role and local transport before
the trial table exists. It stops the server without reading or writing
the table. A failed stop invalidates the check.

Each new server must pass its own identity check. Only the identity
query can retry. The client must exit with code 2, write nothing to
stdout and report exactly one of two errors on the private socket.
Either the socket is missing or the server is still starting.

1. Call `Create` on a fresh cluster.
2. The writer passes a random value as a quoted psql variable. A separate
   client must return exactly that row. Keep the value outside the disk
   after a successful stop.
3. Record the new stopped control file digest. On a clean reboot, check
   the volume against this digest under its lease. Call `Reopen` with the
   saved value. The read client never receives that value and cannot
   recreate a missing row.

If the host keeps the expected value, call `Read` in the new guest.
It runs the identity and read queries on separate connections. It accepts
one nonzero value of 64 lowercase hexadecimal digits followed by a newline.
It returns the decoded bytes only after a clean stop. Compare the result
on the host before accepting the disk. This keeps the expected value out
of the new guest and avoids a second write if the row is missing.

A lost reply can follow a successful commit. Discard the trial disk on
any error. Never retry the transaction.

The adapter uses Go's `os/exec` to drain each pipe and wait for each
direct child. A shell would add another process between the supervisor
and the server. Each stream has the guest job output limit. An early exit,
overflow or forced stop invalidates the result.

Each client runs until it finishes, the caller cancels or the server
exits. The launcher must use `exec.CommandContext` so the adapter can
interrupt a blocked client and collect its exit status. The adapter
waits for that client before it returns. It never repeats the write.

The storage trial checks identity, creates a row and reopens it in
three successive server sessions in one job on the writer boot.
The supervisor verifies the stopped handoff on volume A before the
first launch. Each simulated server and client runs the guest fixture
again. Each client opens a Unix stream in the job's private
`/run/pgtrial` directory. Both ends check peer credentials before
exchanging data. Only the simulated server writes and reads the row file.
A fresh client asks for the value after a server restart in the
same job. The writer leaves the file on the disk. The host makes a
backup after shutdown and keeps the row digest outside the guest.

Separate guests call `Read` on the original disk and a restored copy.
The test selects the reader at build time so a missing row cannot
trigger another write. Each reader removes the file after a successful
read. Each job checks for leftover children and sockets before it
reports the row digest. The host compares both replies with the writer's.

If a session fails, the host test prints the first 240 bytes of the
error and up to 512 bytes each from the end of the captured server
and last client stderr. It replaces nonprintable bytes with spaces.
Only the trusted stand-ins supply these messages. The fixture sends
one hex record before the failure marker so the launcher can read
it in full. This keeps marker text in stderr from changing the boot
result. The launcher forwards neither stdout nor the full console.

This exercises child supervision within the guest budget and lease.
Running the stand-ins separately on the host would miss the guest's
wait restrictions. The session fixture and the counter database job
can both wait for a specific child's exit before Go collects it.
The stream carries fixed test requests and cannot demonstrate
PostgreSQL authentication or SQL durability.

A real server would need PostgreSQL peer authentication and a
verified client. Keep the disk lease and job budget until
all descendants exit. The adapter alone cannot confirm that the job is
empty or that it stayed within its memory budget.

Run `go test -count=1 -v ./internal/engine/pgtrial` from the repository
root. On Linux and macOS, the test binary also plays the server and client
roles in temporary directories. The tests do not execute SQL or verify
the diagnostics against a real client.

## Count visits in one session

`ServeVisits` models the counter from `examples/node-postgres`. It keeps
one server running under the caller's deadline and exclusive disk lease.
The trial uses the existing local client so the application needs no
database driver or credentials. Each visit starts a new client and counts
the whole table. Use this only for small, trusted trials.

Set `fresh` only for a new project. The first session creates the table
and checks that it is empty. Later sessions read the count and fail if
the table is missing. Check the count in `Ready` against the last known
total before accepting requests. This probe never records a visit.

Return one request at a time from `Next`. The trial commits one insert
and checks the new total before calling `Reply`. A lost response can
hide a committed visit. End the trial on error and never replay the
request. Return false and no error from `Next` to shut down cleanly.

The tests script client replies. No guest or CLI command serves visits.

## Drive the counter over private pipes

On Linux or macOS, use two anonymous pipes between a trusted
supervisor and a single database job. Pass the request reader and reply writer to
`ServeVisitPipes`. Pass the opposite ends and the last confirmed total
to `DriveVisits`. Both calls take ownership of their ends and require
a deadline. Give each session new pipes that support deadlines. Keep
them out of the server and client processes.

Each frame carries a one-byte tag and an eight-byte big-endian count.
The supervisor checks readiness (`R`) against the saved total before
calling the application. A visit (`V`) names the current count. Its
receipt (`A`) must name the next count. This rejects stale requests
without forwarding SQL or credentials. Only one visit can be in flight.

To stop at any count, the supervisor sends `S` and closes the request
pipe. The job checks for EOF and stops the server before sending `D`
and closing its reply pipe. Both stop frames carry the final count.
The supervisor still needs to check job exit and volume state before
reusing the disk. A failed exchange can hide a committed visit. Never
retry it. The guest launcher and CLI do not yet supply these pipes.

## Request visits from the host

Use a fresh authenticated `relay.OpenSeries` link for each trusted trial.
The guest calls `ServeVisitRelay` with a session deadline and the supervisor
ends of the job pipes. One host event loop calls `OpenVisitClient`, then
`Visit` for each admitted request, then `Stop`. Both sides supply the last
confirmed total. Opening the client checks that total against the running
database without inserting a row.

Slot 2 keeps all turns in order. Reserve one turn for readiness and one
for shutdown. The remaining 30 turns are available for visits. Stop early
when idle. Never fill unused turns with requests. Each call uses the relay's
three-second budget, so prepare the guest before opening the client.

A failed exchange closes the link. Reconcile the database before admitting
more traffic. Never retry an uncertain visit. A successful stop confirms
database shutdown. The caller still needs to verify job exit, finish the
lifecycle exchange and close the link.

Tests use in-memory links, anonymous pipes and scripted SQL replies.
The guest launcher and CLI do not yet expose this path.

## Run the counter as a separate application

The Linux arm64 fixture in `internal/engine/apple/testdata/visitapp`
returns the JSON body from the visit counter in `examples/node-postgres`.
It needs no disk or database credentials. It uses the database job's
private pipes so that only that job runs SQL.

The supervisor must start the application in its own diskless job as
`/visitapp COUNT`, with the last confirmed count in decimal. Descriptors
3 and 4 receive requests from the supervisor and send replies back.
Descriptors 5 and 6 send requests to the database job and receive replies.
Use four distinct anonymous pipes. Close the unused ends after launch.

Call `ServeVisitAppRelay` in the supervisor. On the host, open the client
as above and use `VisitJSON` for each request. A JSON request carries
`J` and the current count. The application waits for a confirmed insert
before returning a body such as `{"visits":3}`. Both the supervisor and
the host require the exact next count. The direct database route refuses
JSON requests and the application route refuses direct visits.

Readiness and shutdown use the same frames as the database job. Verify
both job exits after stopping. A lost response ends the session.
The fixture has no HTTP listener. The launcher and CLI do not start it yet.

## Serve a visit on the host

Reserve a loopback port with `forward.Reserve`. For each generation,
call `visithttp.New` with that port, its route, the last confirmed
count and a callback that calls `VisitJSON` once. Activate the returned
handler on that route. The handler checks the request before calling
the owner so a probe cannot wake the guest or record a visit.

Send an empty HTTP/1.1 POST to the reserved address. For example, with
`address` set to the port's `127.0.0.1:PORT` address, run
`curl --noproxy '*' --http1.1 -X POST -H 'X-Stackfork-Visit: 1' "http://$address/"`.
A fresh counter returns `{"visits":1}`. Use POST because a client can
retry a GET on a broken connection. The header distinguishes an explicit
visit from a probe. Any local process can send it. Use disposable data.

Each connection serves one request. Headers have an 8 KiB limit and two
seconds to arrive. A competing visit gets 409 without recording a visit. The owner has up to eight
seconds to return the exact next count and must budget separately for
guest shutdown. Use the private readiness exchange to check the count.

Keep the session returned by `New` with its handler. The supervisor
calls `RetireIfIdle` on its idle check after the guest is ready. The
quiet interval starts at session creation and resets after each complete
HTTP response to a visit. Pass zero for a planned stop between requests.
A full session retires without waiting for the interval. This preserves
the shutdown turn after 30 visits.

If the call returns false and no error, keep serving. A visit can still
be writing its response after the database confirms the insert. A timer
on the database call alone could interrupt that write. A true result
closes admission and gives the supervisor the final count. Late visits
get 503 while the handler is still active. Drain the route, call `Stop`
and verify both jobs and the launcher exited before reusing the disk
and count for a new generation.

Watch `Session.Failed()`. If it closes or retirement fails, drain the
route and reconcile the disk before another launch. Even a successful
socket write cannot confirm delivery. Never repeat a visit on a lost
reply. The tests use loopback ports and scripted SQL replies. No CLI
command publishes this route.

## Wake a sleeping counter on the same port

On macOS or Linux, pass a verified sleeping record, its confirmed count,
the reserved port and a positive idle interval to `visithttp.ServeSleeping`.
Keep exclusive ownership of the journal, volume and port. Monitor
`port.Wait`, cancel the supervisor on listener failure and close the
port when the supervisor returns.

Only an admitted visit can request a launch. The launch function has
up to seven seconds to authenticate the guest and open a fresh client
against the prior count. It must clean up a failed start. The startup
context expires independently of the guest lifetime.

The wake gate tracks database calls. A reply can still be in flight
when a call ends, so the HTTP session decides when to close admission.
The supervisor saves sleep and drains the route before stopping the
database. The guest adapter must reap both jobs and the launcher and
check the detached disk before returning success. During teardown the
port stays bound but drops new connections. Never replay a lost reply.

Cancel between visits to save a manual stop and get the confirmed
count. If the supervisor deadline expires, even during shutdown, the
loop returns an error and withholds the count. Interrupting an active
visit can leave an uncertain commit. On any error, reconcile the disk
and journal before restarting. The tests use scripted guests. This
loop does not provision a volume, start a VM or expose a CLI command.

## Pass the counter state at boot

A trusted launcher can supply one session record to both guest jobs.
This keeps the expected count and table operation together. A list of
build-time stages would require a new binary for each new count. An
empty table can also come from a backup, so zero alone cannot authorize
table creation.

1. Reserve volume 1 in the private journal. Keep the writer lock and
   serialize launches until the guest exits.
2. Call `VisitBoot.Encode` with the current starting record, the last
   confirmed count and the stopped control file digest. Set `Fresh` only
   for the first table creation at generation 2. Later launches reopen.
3. Protect the record as part of the trusted boot input. Call
   `DecodeVisitBoot` with the independently expected route for service 1.
   The record provides no authentication. Use a separate relay key.
4. Check the control digest under the volume lease. Pass `Fresh` to the
   database job and `Prior` to the application and relay. Open the host
   client against the original count. Stop on any mismatch.

The tests use a real journal and relay with scripted SQL. The VM launcher
and CLI do not yet supply these records.

### Transfer the record on the relay

Use a fresh series link and a launch context with a deadline on each
side. The lifecycle stream carries the record and the supervisor's
readiness byte, leaving the full request budget on slot 2. Give the
exchange exclusive use of this stream until the host opens its client.

1. On the host, call `VisitBoot.OpenClient` with the current reservation.
   It checks the journal before sending any bytes.
2. In the guest, call `ReceiveVisitBoot` with the expected route and
   stopped digest from the launcher. The comparison checks the transfer.
   Verify the actual control file under the disk lease before starting jobs.
3. After starting both jobs, pass the supervisor's application pipes and
   the expected count to `ServeVisitAppSession` with a session deadline.
   Close the link if setup fails before the session takes over.

`RunVisitApp` checks the database count before reporting its own.
The supervisor reads that report once and checks it before sending
`VisitBootReady`. This keeps database startup outside the first call's
timeout. The first call still checks the host's count against the
confirmed value. A second pipe read would block until the first visit.
Use `ServeVisitAppRelay` only when the host expects no readiness byte.

The exchange clears its deadline on success. Set a separate deadline
for the next operation. On failure, discard the link and reconcile the
disk and journal before another launch. Never repeat an uncertain visit.

### Confirm a stopped counter

Use `StopWithReceipt` in place of `Stop` on the host to collect the
two jobs' resource usage and the new control file digest. The last
request already confirms the final count. The receipt travels on the
same authenticated lifecycle stream so it needs no extra request slot
or console parser. Both sides need a deadline and exclusive use of the
stream until it closes.

After `ServeVisitAppSession` returns successfully, the trusted supervisor
must reap both jobs, check their statuses and read each job's cgroup
counters before removing the groups. Reacquire the volume lease and
hash the stopped control file. Call `ReportVisitExit` with those results.
Close the link on any earlier failure.

The trial accepts clean exits without OOM kills and positive measurements.
The database limits are 80 MiB peak memory and 25 CPU seconds. The
application limits are 24 MiB and 20 CPU seconds. These measurements
exclude the rest of the VM and the host.

The host acknowledges the receipt only if the digest changed and both
samples are in range. Both sides close the link. Keep the receipt
provisional until the launcher exits successfully and the detached disk
passes verification. On uncertainty reconcile the disk before reuse.

### Supervise one guest session

Call `ServeVisitGuest` on the guest event loop with a fresh link, the
trusted route and digest, a session deadline and a `VisitJobs` adapter.
It validates the boot record and allocates four fresh pipes before
calling the adapter. Keeping pipe creation in the supervisor prevents
an adapter from choosing the relay endpoints or reusing another
session's pipes.

1. `StartDatabase` checks the disk under lease and starts the database
   with its request reader and reply writer. Reserve descriptor 3 for
   the job report and pass the pipes as descriptors 4 and 5.
2. `StartApplication` starts the diskless app with its request reader,
   reply writer, database request writer and database reply reader
   as descriptors 3 through 6.

Both calls must finish transferring the files before they return. The
supervisor closes its copies immediately so a spare writer cannot keep
a reader waiting for EOF. Only the app reads database readiness. Only
the supervisor reads app readiness.

The host can disappear while the supervisor is starting the jobs or
waiting on a pipe. The relay reports that loss independently of any
request. The supervisor cancels the session and calls the adapter
serially so only one thread of execution owns child cleanup.

After a confirmed stop, `Finish` waits for normal exits and checks the
stopped disk. The supervisor sends a receipt only for a changed digest
and two valid job results. If startup, service or retirement fails,
`Abort` has a separate five-second deadline to clean up partial work.
A failed acknowledgement after retirement cannot trigger a second
cleanup. Reconcile any uncertain result before starting another session.

The tests use real pipes and a relay with scripted jobs. The disposable
Linux guest calls the job adapter in its [counter phase](../guest/README.md#supply-one-counter-session-to-the-disposable-guest).
The host still needs to supply the ramdisk inputs, wait for a clean
unmount and verify the detached disk before accepting the receipt.
