# PostgreSQL session trial

This package defines the order of one guest session. Only the in-memory
test adapter exists. No CLI command, VM bootstrap or database uses it yet.

The guest supervisor already owns the disk lease and the job budget.
A future adapter must keep both until the server and its children exit.
Use a new adapter for each attempt. Give each call a deadline.

1. Call `Create` on a fresh cluster. Only the initial connection can
   retry, and only when the adapter reports that the socket is unavailable.
   The identity query checks the pinned server version, database, role
   and local transport.
2. The writer passes a random value as a quoted psql variable. A separate
   client must return exactly that row. Keep the value outside the disk
   after a successful stop.
3. On a clean reboot, check the stopped volume under its lease. Call
   `Reopen` with the saved value. The read client never receives that
   value and cannot recreate a missing row.

A lost reply can follow a successful commit. Discard the trial disk on
any error. Never retry the transaction. A failed stop also invalidates
the result. The supervisor must handle forced cleanup separately.

Run `go test -count=1 -v ./internal/engine/pgtrial` from the repository
root. The tests check the client requests and simulate responses and
failures. They do not execute SQL or establish persistence.
