# PostgreSQL session trial

This package exercises one session with simulated replies and stand-in
processes. Only tests supply a launcher. No CLI command or guest starts
a database through this package.

Use a fresh runtime and a deadline for each attempt.

1. Call `Create` on a fresh cluster. The identity query checks the pinned
   version, database, role and local transport. Only this query can retry.
   The process adapter recognizes one simulated missing socket diagnostic
   with exit code 2 and empty stdout. Any other diagnostic fails the trial.
2. The writer passes a random value as a quoted psql variable. A separate
   client must return exactly that row. Keep the value outside the disk
   after a successful stop.
3. Record the new stopped control file digest. On a clean reboot, check
   the volume against this digest under its lease. Call `Reopen` with the
   saved value. The read client never receives that value and cannot
   recreate a missing row.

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

A guest integration must supply a fresh private socket directory, peer
identity and a verified client. Keep the disk lease and job budget until
all descendants exit. The adapter alone cannot confirm that the job is
empty or that it stayed within its memory budget.

Run `go test -count=1 -v ./internal/engine/pgtrial` from the repository
root. On Linux and macOS, the test binary also plays the server and client
roles in temporary directories. The tests do not execute SQL or verify
the diagnostic against a real client.
