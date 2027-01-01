# PostgreSQL session trial

This package exercises one session with simulated replies and stand-in
processes. Only tests and the guest fixture supply a launcher. No CLI command or guest starts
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

The storage trial runs both attempts in one job on the reopen boot.
The supervisor verifies the stopped handoff on volume A before the
first launch. Each simulated server and client runs the guest fixture
again. Each client opens a Unix stream in the job's private
`/run/pgtrial` directory. Both ends check peer credentials before
exchanging data. Only the simulated server handles the row file.
A fresh client asks for the value after a server restart in the
same job. The job removes the file and checks for leftover children
and sockets before reporting success.

If a session fails, the host test prints the first 240 bytes of the
error and up to 512 bytes each from the end of the captured server
and last client stderr. It replaces nonprintable bytes with spaces.
Only the trusted stand-ins supply these messages. The fixture sends
one hex record before the failure marker so the launcher can read
it in full. This keeps marker text in stderr from changing the boot
result. The launcher forwards neither stdout nor the full console.

This exercises child supervision within the guest budget and lease.
Running the stand-ins separately on the host would miss the guest's
wait restrictions. Only the session fixture gets the additional
wait for a specific child's exit that Go uses before collecting it.
The stream carries fixed test requests and cannot demonstrate
PostgreSQL authentication or SQL durability.

A real server would need PostgreSQL peer authentication and a
verified client. Keep the disk lease and job budget until
all descendants exit. The adapter alone cannot confirm that the job is
empty or that it stayed within its memory budget.

Run `go test -count=1 -v ./internal/engine/pgtrial` from the repository
root. On Linux and macOS, the test binary also plays the server and client
roles in temporary directories. The tests do not execute SQL or verify
the diagnostic against a real client.
