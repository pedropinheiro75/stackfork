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

If a listener already accepts requests for the next generation but no
request has woken the project, use `StopArmed` for a manual stop. It saves
`Stopped` at the listener's generation in one update. This keeps recovery
inactive and lets the next explicit start use a newer route. An ordinary
stop without an armed route keeps the current generation.

For a URL request, call `Wake` with the sleeping record observed by the
request. Only one caller can reserve that generation. A stopped or active
record returns `ErrNotSleeping`. Any superseded record returns `ErrStale`.
Never substitute an explicit start on refusal. The supervisor must
coordinate waiters, check readiness against the reservation and retire
the route on stop. If a manual stop loses a race with a wake, reload
the record, stop the new generation and tear down any job that started.
A crash after reservation follows the normal recovery rules for a
starting job.

Use `OpenCommitted` for an explicit takeover that requires a clean
journal. It checks for a pending write under the writer lock and refuses
to proceed if one exists. Ordinary `Open` discards a valid temporary file.

The store writes and syncs a temporary file, renames it over the
committed record and syncs the directory. If the last sync fails, the
commit outcome is uncertain and the writer closes. A checksum detects
accidental damage. It cannot authenticate the disk or distinguish a
restored snapshot from an earlier generation. The caller must isolate
restored disks from old writers and outstanding requests.

Run `go test -race ./internal/engine/recovery` on macOS or Linux.
The Apple silicon volume test also checks guest interruption and a full
filesystem. These records do not track host processes or live containers.

## Offline disk copies

1. Stop the guest cleanly and wait for the launcher to exit. Exclude
   writers and keep both directories private and stable.
2. Call `InspectDisk` on the detached disk. Keep the size and SHA-256
   separately from the backup in trusted storage.
3. Use `CopyDisk` to make a backup at a new path. To restore, call it
   again with the same expected identity and another unused path.
4. Check the restored file with `InspectDisk` before boot. Isolate it
   from the original VM and outstanding requests.

Use private regular files with mode 0600 and a destination directory
with mode 0700. The filesystem must support hard links and directory
sync. Allow space for the full image, including sparse regions. A copy
error can leave a published file if the last directory sync fails.
Check the file before deciding whether to use it. An interrupted copy
can leave a temporary file whose name starts with `.disk-`.

This is an internal helper for a detached guest disk. It does not
quiesce a VM, encrypt data, establish publisher trust or provide live
snapshots. A digest from an untrusted backup cannot establish integrity.
