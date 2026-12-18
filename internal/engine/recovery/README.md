# Guest launch records

The test supervisor keeps one record per single-volume project. The
supervisor must own a dedicated, stable directory with mode 0700.
Open it by absolute path. Only one writer can hold the directory lock.
Jobs must never receive that directory or its file descriptor.

1. Create a record only when provisioning a new volume. Supply the
   permanent project identity and volume number on each boot. A missing
   or invalid record on an existing volume requires manual recovery.
2. On a fresh boot call `Recover` once per volume, before launching jobs.
   Start a job only if the call succeeds and returns `Starting`.
   Sleeping and stopped records stay inactive.
3. For an explicit start, update a stopped or sleeping record to
   `Starting` first.
   This reserves a new generation. Use the returned record to mark the
   job ready only after it reports readiness.
4. Record sleep or stop before tearing down a job. Treat stale updates
   as errors. After a failed commit, check the saved record
   before retrying. Reopen the store if it closed.

The store writes and syncs a temporary file, renames it over the
committed record and syncs the directory. If the last sync fails, the
commit outcome is uncertain and the writer closes. A checksum detects
accidental damage. It cannot authenticate the disk or distinguish a
restored snapshot from an earlier generation. The caller must isolate
restored disks from old writers and outstanding requests.

Run `go test -race ./internal/engine/recovery` on macOS or Linux.
The Apple silicon volume test also checks guest interruption and a full
filesystem. These records do not track host processes or live containers.
