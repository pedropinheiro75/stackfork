# Guest wake admission

The supervisor owns one gate per project and generation. Bind the
approved host and service to the project and volume before opening it.
Use a private recovery store. All changes to that project must go through
the gate while it owns the route.

For an explicit start, reserve `Starting` in the journal before launch.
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
Keep the returned control client for observations and shutdown. If the
connection fails, drain the gate, wait for the launcher and retire the
boot. The relay and the boot share one close of the transport.

A valid status outside the expected profile saves a stop. If startup
loses the connection without a verdict, the gate preserves the saved
intent. This also covers a failed handshake. Whether the socket closes
first or the child exits first, `Wait` reports `ErrStartupLost`. Reconcile
the interrupted record before trying again. Never retry the handshake
on the same transport.

A failed spawn attempts to save a stop. A stop during startup aborts
the child. After readiness, send the normal shutdown request over the
control connection. Keep the launch context alive until `Process.Wait`
returns. After readiness, retirement alone leaves time for shutdown,
even on an interrupt or journal failure. Cancel the context if the
control link fails. Cancellation or expiry kills a remaining child and
leaves the last saved intent for recovery. Drain the route and wait for
the process before reusing the disk or listener.

If the supervisor observes an exit while admission is still open,
`Wait` reports `ErrUnexpectedExit` even for status zero. The gate retires
and leaves the saved intent for recovery. Reconcile before restarting.
Check the last saved value before attempting another write.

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
