# Guest session lifetime

Use one host per supervisor. Keep the boot handle with its requests.
The supervisor owns the journal, the processes and the boot keys.

1. Check the saved launch records. Call `Begin` with a new transport
   and one or two approved routes. Generate fresh keys for every boot.
   The transport must interrupt pending I/O when closed.
2. Use `Allows` alongside the journal check for a pending file grant.
   Use `Run` for each operation. Honor cancellation and finish all
   work before returning. A lost reply has an uncertain outcome.
3. On host suspend, call `Suspend` and interrupt each wake gate.
   Shut down the VM through its launcher. Leave project intent intact.
   A late `Gate.Stop` cannot change an interrupted gate. Use `Resume` on
   the latest pause only after the host wakes and teardown completes.
   For normal replacement, call `Retire` on the old boot instead.
4. Reconcile the journal before starting again. A restored disk can
   repeat a generation. The old boot handle remains invalid even if
   the project and generation match. Never restore live keys.

A timeout ends the wait only. Retry with the same handle. A transport
close failure blocks replacement. Reconcile it before discarding the
host. Never wait for retirement from inside a callback it must drain.

Run `go test -race ./internal/engine/session` to check cancellation,
a lost reply, stale handles and concurrent retirement.

For a replacement inside a running guest, close the old gate, drain its
port and wait for the guest to reap the job. Call `Boot.Advance` with
the same project and service and the next generation. A pending
operation on that route blocks the change. The peer can keep serving.
The supervisor must still reserve the new launch in the journal and
check readiness before dispatch. The session checks each change against
the current generation. The shared wake relay permits one replacement
per boot. A failed exchange ends the series, so discard that connection
before trying another launch.
