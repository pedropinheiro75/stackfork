# Guest wake admission

The supervisor owns one gate per project and generation. Bind the
approved host and service to the project and volume before opening it.
Use a private recovery store. All changes to that project must go through
the gate while it owns the route.

For an explicit start on a dedicated port, reserve the approved listener
and call `PrepareStart` with the exact `Stopped` record. Only a supervisor
acting on a start request can do this. Never call it for incoming traffic.
It reserves the next generation, activates the handler and starts the
deadline. A failed activation attempts to save a stop at the new generation.
Reload the journal before another explicit attempt. Use `Launch` and
`Connect` as for a replacement. Incoming requests must use `DispatchService`
on the gate supplied to the handler. On failure, stop and drain as below.

When stopping an armed sleep before traffic, `Stop` saves the generation
already installed by `Arm`. Drain that route before reusing the listener.
Read the resulting stop from the store for the next explicit start. The
supervisor must keep the approved volume and service slot together for
the lifetime of the port.

For an explicit start without a supervised launcher, reserve `Starting`
in the journal before launch.
After checking guest identity and service readiness, pass that reservation
to `PublishStart`. It commits `Ready` and starts the idle clock. A stale
or already published reservation fails. The supervisor owns the startup
deadline and recovery on failure. Continue at step 4.

For a request that wakes a sleeping project, use the same gate from
reservation through readiness.

1. Call `Open` for a sleeping project. Give the gate a startup timeout.
2. For a dedicated service port, call `Arm` with the observed sleep
   record, reserved listener and next route. The handler must validate
   each request before it calls `Join`. Have the supervisor wait in
   `Claim` with its own context. The first join signals it, even if that
   client later disconnects. Only one claim can succeed. Without
   `Arm`, the first caller of `Join` must signal the supervisor itself.
3. Monitor `Done` before and during launch. Abort on cancellation.
   After authenticating the guest and checking service readiness,
   call `Ready` with the reservation. Call `Stop` on startup failure.
4. Call `Dispatch` for each admitted request with its own deadline.
   Cancelling a client leaves other clients and the launch alone.
   The callback must honor cancellation. It can already be running
   when the supervisor stops the project.
5. Call `Sleep` or `Stop` before teardown. Both cancel active work.
   For an armed gate, call `Drain` after retirement. Retry a timed-out
   drain. It cancels the handlers and keeps the listener bound.
   Finish draining and stop the job before arming the next gate.
   A manual stop can supersede a completed sleep. A stale stop
   cannot change a newer reservation.

If `Claim` cannot read the journal, it retires the gate and cancels its
timer. The saved record can still say `Starting`. Drain the route and
reconcile the journal before another launch. Do not assume that the
timeout or a later `Stop` on this gate will change the saved record.

## Supervising a launcher

For a dedicated VM, use `Launch` in place of a separate `Claim`. Supply
the expected starting record and a context with a deadline that covers
shutdown. The trusted supervisor must verify the launcher, prepare a
private directory and set an explicit environment. Use an absolute path
with `exec.Command`. The first argument must match that path exactly.
Leave the standard streams unset and pass the control socket in
`ExtraFiles`. Do not use a command from project data.
The launcher must stay in the foreground and start no descendants.

Pass the session boot that owns the host end of the private socket to
`Launch`. Give the launcher the other end. Finish file delivery, then
call `Process.Connect` once with fresh control and relay keys. A direct
`Gate.Ready` cannot publish a supervised claim. The owner opens the
single-service relay on that boot, authenticates control and requests
a fresh status. The pinned guest challenges its API before serving
control and checks the executable at each sample. This profile expects
two running jobs and memory use within the 512 MiB VM. It spends no
application request on the check.

Call `DispatchService` for requests waiting on that launch. It supplies
the same authenticated link to each handler after the journal commits.
Use the returned control client for observations. Leave shutdown to
`Process.Finish`. The relay and the boot share one close of the transport.

A valid status outside the expected profile saves a stop. If startup
loses the connection without a verdict, the gate preserves the saved
intent. This also covers a failed handshake. Whether the socket closes
first or the child exits first, `Wait` reports `ErrStartupLost`. Reconcile
the interrupted record before trying again. Never retry the handshake
on the same transport.

### Shutdown and recovery

A failed spawn attempts to save a stop. A stop during startup aborts
the child. After a successful spawn, close admission with sleep, stop
or interruption, then call `Process.Finish` with a deadline. Keep the
launch context alive through shutdown. An unexpected exit also closes
admission. In that case `Wait` reports `ErrUnexpectedExit` even for
status zero.

`Graceful` drains the current route, requests authenticated shutdown
of a ready guest, waits for the child and retires the boot. Use
`Disconnect` to close the connection without a shutdown request in
an interruption trial. The listener stays reserved. The first deadline
bounds graceful shutdown. Expiry forces the child to exit. A caller
whose wait times out can call `Finish` again with the same mode and a
new deadline. This joins the same cleanup and preserves the failure.
A handler that ignores cancellation can keep cleanup pending.

## Explicit recovery

After an interruption, wait for the child to exit and both the route and
the boot to drain. To stop instead of restarting, save `Stopped` against
the interrupted record with `Store.Update`. The old gate can no longer
write a stop.

For one supervised retry, call `Process.PrepareReplacement`. It compares
the exact saved record, reserves one new generation and installs the
handler on the original listener. The handler can run immediately. Use
the gate passed to the handler, validate the request and call
`DispatchService` before accessing the guest. Never replay a previous
request. If activation fails, the supervisor tries to save a stop.

Use the returned gate and `Starting` record to call `Launch` with fresh
boot inputs, then `Connect` before the startup deadline. This path needs
no incoming traffic. It refuses a plain `Claim` or `Ready`. If preparation
succeeds but no process starts, stop the gate and drain the route.
If the boot was revoked and the interrupted gate refuses the stop,
drain the route and use `Store.Update` to save `Stopped` against the
returned reservation. Reconcile any error before trying again.

For a reservation alone use `Process.Recover` instead. Publish that
reservation with `PublishStart` only after verifying the replacement.
Neither recovery method starts a child or schedules a retry.

A failed stop or sleep write requires separate
reconciliation. A failed transport close blocks reuse. Check the last
saved value before attempting another write.

## Automatic sleep

For automatic sleep, call `SleepIfIdle` on a supervisor tick with a
positive interval. The clock starts at readiness. Each dispatch blocks
sleep while waiting or running. An admitted callback resets the clock
on return, even after a client disconnect. Use `Observe` for inventory
reads. They can be cancelled by sleep and never reset the clock. When
the tick returns true, sleep is already saved. Drain the route and stop
the job as for explicit sleep. Stop ticking when `Done` closes. A tick
after sleep returns `context.Canceled`. The gate does not schedule ticks.

A reservation from `Join` alone does not count as traffic. Sleep can win
before `Dispatch` takes the lock. Refuse that request without replaying
it. A failed attempt to save sleep closes admission, even if the store
failed while reading the prior record.

Each dispatch reads the saved record. A failed read rejects only that
request. A different record retires the old gate. The supervisor must
reconcile a failed write before it attempts another state change.

A startup timeout attempts to persist a manual stop. A failed write
closes admission even if the previous record remains on disk. Check
the error and reconcile the store before restarting. Never infer
readiness from a previous boot. The gate cannot roll back a request
already sent to a service.

Run `go test -race ./internal/engine/wake` on macOS or Linux. This
package does not authenticate HTTP clients or select a container engine.
