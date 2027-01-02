# PostgreSQL files for the Linux guest

`StagePostgresBase` prepares a private directory for experiments. It accepts
one local OCI manifest for Linux arm64. The single layer contains 516 regular
files selected from Debian trixie on 2026-11-21, including PostgreSQL
17.12-0+deb13u1. The repository ships neither the layer nor a downloader.

The image inspector owns its temporary files. Copying them takes extra
space but lets the inspector discard its tree before the caller receives
anything. The manifest pin covers the original blobs. A separate SHA-256
pin covers the copied file set. Go's `encoding/json.Marshal` encodes a map
from relative paths to lowercase SHA-256 hex strings in sorted key order.
Review both pins when the selection changes. Keep `etc` out of the layer.
The guest supplies its own `passwd` and `group` records after this check.

Keep both parents private, stable and separate from the input and all data
volumes. Remove the returned directory after use. A crash can leave partial
copies in both parents. Discard the private staging space on teardown.
Never recover a base by scanning for a directory. Files have mode 0444.

## Keep the files in a disposable Linux guest

After making the mount tree private, guest PID 1 can call `OpenPostgresBase`.
The 16 MiB fixture mount cannot hold this file set. A separate 96 MiB
tmpfs holds the result. Another 160 MiB tmpfs holds the cache and layer
in separate directories. Each mount has a limit of 1,200 inodes.

The guest drops scratch storage and checks the read-only, noexec, nodev
and nosuid flags before returning the path. Only one base can be open.
Close readers before calling the release function. Retry a busy release
after closing any remaining readers. End the disposable boot on setup
failure or if cleanup cannot finish. The CLI does not start PostgreSQL.

Run `go test ./internal/engine/guest -run TestPostgresBase` on Linux or
macOS to check copying, ownership and rejection with synthetic blobs.

## Read the files from a child

In a fresh disposable boot, call `NewPostgresSupervisor` and start the
built-in `postgres` reader with `NoVolume`. Only one launch is allowed.
The supervisor holds back 256 MiB of its 384 MiB job pool. This covers
both staging mounts during import and leaves room for the original input
after the scratch mount closes. Check both size and inode limits and the
reader's catalog digest whenever the pins change.

The reader gets a read-only overlay with the trusted bootstrap. Binding
`/bin`, `/etc`, `/lib` and `/usr` in the fork thread's private namespace
keeps the package files on their noexec mount. Copying them into the
bootstrap layer would lose that restriction. The reader checks the mount
flags, account files and bootstrap catalog before it signals readiness.
It never starts a database.

A child namespace can keep pages alive after an unmount in PID 1.
Call `Shutdown` even on failure. It drains children before releasing the
base. If a reader still holds the mount busy, close it and retry shutdown.
Discard the boot if shutdown cannot finish.

On Linux, run `go test ./internal/engine/guest -run 'TestPostgres(Mount|Supervisor)'`
for admission and cleanup tests. These tests need no package files.

## Prepare program files for a separate guest boot

The runtime helper starts from a fresh verified copy. It checks the full
set of files under `bin`, `lib` and `usr/lib` before changing any mode.
The shell supports the commands that `initdb` uses to start `postgres`.
Those three programs and the arm64 ELF interpreter get mode 0555.
The helper removes `psql` and its two client-only libraries, readline
and tinfo. The remaining libraries and modules keep mode 0444.
Review the list in `postgresRuntimeFiles` alongside both pins.

The session trial needs a different set of files. It keeps `psql`,
readline and tinfo from the same verified input. Only the server, client
and loader get mode 0555. The trial removes `initdb` and its shell so the
session cannot use the setup tools to create another cluster. Prepare
each profile from a fresh copy. Both profiles check the complete input
before removing any file.

Use `NewPostgresSessionSupervisor` on a separate reopen boot to give
the Go session probe the verified client and server files. The
supervisor reserves the same staging memory as the reader. It accepts
only `StartPostgresSessionProbe` with the stopped volume handoff.
It keeps every package mount read-only and noexec, even for files
with execute bits. A regular storage boot needs no package files.

The version and initialization jobs still use the setup profile.

The data reader keeps every file at mode 0444.

PID 1 keeps its mount read-only and noexec. For the version and
initialization jobs the fork thread allows executable mappings on
`/bin`, `/lib` and `/usr/lib` in its private namespace.
A separate bind for `/usr/lib` keeps `/usr/share` and the catalog under
noexec. The account files also stay under noexec. This avoids a second
copy of the libraries. All mounts retain nodev and nosuid.

The loader can map shared objects even without execute bits. These file
modes alone cannot isolate a workload. The version check uses the same
memory reservation, private mount tree and shutdown
order as the reader. Discard the fork namespace on any bind error.

Run `go test ./internal/engine/guest -run TestPostgresRuntimeFiles` on
Linux or macOS. The test uses inert file contents and needs no VM.

## Ask the server binary for its version

In a fresh diskless guest, `NewPostgresVersionSupervisor` admits one
`RunJob` call. The bootstrap runs the pinned server with `--version`
and only `LC_ALL=C` in its environment. It accepts no paths or arguments
from the caller. It cannot start a database or connect to one.

The version job uses the existing one-shot output pipes and process
limits. Its syscall filter lets PostgreSQL check read and execute
permissions on its own path before printing the version. It also allows
library reads and thread registration for the dynamic loader and C
library. It allows runtime threads but denies
the child process clone used by other fixtures. Sockets stay disabled.
Before exec, the bootstrap checks that code mappings work for the loader
and server and fail for the account file and catalog.

The server cannot signal readiness through a custom pipe. The supervisor
checks both pipe closure and the kernel's process name before reaping.
Otherwise a failed bootstrap could look like a short run. Check the exit
code and both streams in the result. Discard the boot on any error.

Run `go test ./internal/engine/guest -run TestPostgresVersionAdmission`
on Linux to check the entry conditions without running package code.

## Check a private null device

A shell redirection opens `/dev/null` by name. Inheriting a descriptor
for standard input cannot supply that path. Sharing the guest's device
directory would also expose unrelated device nodes.

On the first storage boot, the diskless Go check and the setup probe
each get a private read-only tmpfs at `/dev`. The setup child inherits
the probe's mount and volume A. The fork thread creates the null device
before launch. The mount disappears with the private mount namespace.
The cgroup allows only reads and writes to character device 1, 3.
Neither storage probe runs a shell or a PostgreSQL executable.

1. On Linux, run `go test ./internal/engine/guest -run TestPostgresStorageAdmission`.
   Only the create phase can admit a diskless device check.
2. On Apple silicon, follow the PostgreSQL storage trial in
   [the VM guide](../apple/README.md#postgresql-storage-trial).
   The first boot checks reads, output redirection and read-write opens.

## Reopen the storage probe

On the reopen boot, use `StartPostgresReopenProbe` for volume A.
Pass the locked recovery store, the two keys from the boot identity
and the expected control digest from outside the disk. A plain
`Start` cannot reopen A. Volume B still uses its own storage probe.

Checking the markers and then unlocking the directory would leave a
gap before launch. The supervisor takes the exclusive lease, binds
that directory, checks both stopped records at generation one and
reads the markers through the new mount. It keeps the lease until
cleanup, including when a check fails before fork.

Only the first job on reopen can use `StartPostgresSessionProbe`.
It takes the same lease and gets a private null device. Go uses
`waitid` to wait for a specific child before collecting its status.
This probe and the counter database job get that wait and Unix stream
sockets. The fork thread mounts a small tmpfs at `/run/pgtrial` for
the volume owner.
Putting the socket on the data volume would leave its name behind
after a crash. The tmpfs disappears with the job's mount namespace.

The storage trial uses synthetic markers and a Go reader. Reopening
them checks ownership and continuity. It cannot prove that a database
can start or that a transaction survived.

## Initialize a disposable cluster

This is a guest experiment. PID 1 must provision a fresh disk and verify
both owner records before calling `NewPostgresInitSupervisor`. Give it
a separate boot from the storage probes. Their markers would make the
first volume ineligible.

Call `RunPostgresInit` once. It takes the exclusive lease on volume A.
The bootstrap checks the owner, mount flags and empty directory under
that lease. It runs the pinned `initdb` with a fixed data directory,
locale, encoding, authentication methods and memory settings. The job
keeps the normal sync step. A separate entry point keeps `RunJob`
diskless and prevents a caller from choosing a command or a volume.

The shell and bootstrap server inherit the private null device and
the same job limits. The filter admits specific child creation flags,
blocking waits and shared memory in the private IPC namespace. It reports
`clone3` as unavailable so the C library can use the checked form of
`clone`. The initializer can open a nonblocking
signal descriptor with close-on-exec and use the real-time interval
timer for PostgreSQL timeouts. Sockets remain disabled.

After a successful call, pass the result to `CheckPostgresInit`. Exit
status alone cannot confirm that the bootstrap, catalog and sync steps
finished. The minimal runtime omits the `locale` command. The check
accepts empty stderr or the specific pair of messages from the shell
and server when locale discovery fails. Any other diagnostic fails
the check.

Before starting any other job, verify the owner again and hold the
exclusive lease. Open the volume with `os.OpenRoot` and call
`PostgresControlDigest`. Keep the digest outside the disk. On a clean
reopen, repeat the owner and lease checks and compare the new digest
with the saved one. Refuse any `cluster/postmaster.pid` entry, even a
dangling link. Never remove the entry or signal a process based on it.
The digest checks continuity of the control file
only. It cannot establish database consistency or crash recovery.
Discard the boot and disk on any failure, including cancellation.

The VM test `TestPostgresDisk` uses synthetic files on volume A.
It derives the expected control bytes from the host's disk identity.
This keeps the reference independent of the disk contents. After a
clean reboot, the supervisor checks both stopped records and the
digest under the first probe's lease. After both probes stop, PID 1
takes the lock again and repeats the checks. A server would also need
to hold its own lease from verification through shutdown.

Run `go test ./internal/engine/guest -run TestPostgresInitAdmission`
on Linux to check admission and cancellation without package execution.
On Linux or macOS, run
`go test ./internal/engine/guest -run '^TestPostgres(InitResult|ControlDigest)$'`
to check synthetic results and temporary cluster files.

### Collect session job usage

For jobs under `NewPostgresSessionSupervisor`, PID 1 collects the final
memory peak in bytes and CPU time in microseconds from each job's cgroup.
These counters include descendants. They exclude the rest of the VM and
the host. Memory includes cache charges.

Waiting for the leader can leave descendants running. After killing the
group, the supervisor waits for `populated 0` under the reap deadline.
It reads `memory.peak` and `usage_usec` in `cpu.stat` before removing the
group. Waiting until after cleanup would lose both files.

After successful shutdown, call `Child.Usage` on each retained child.
Missing or invalid usage leaves cleanup available but yields no sample.
Reject a counter receipt if either sample is unavailable. Check both
exit statuses and OOM kill counts separately. A zero running count alone
does not prove cleanup finished.

### Stage the diskless counter

Build the counter from the repository root with Go 1.26.10.

```sh
out=$(mktemp -d) || exit 1
GOENV=off GOFLAGS= GOWORK=off GOTOOLCHAIN=local GOPROXY=off \
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false \
  -ldflags='-s -w -buildid=' -o "$out/visitapp" ./internal/engine/apple/testdata/visitapp
```

The counter imports the guest package through the session protocol.
Changes in that package can alter the linked program even with an empty
build ID. Recheck the digest after guest changes. On Apple silicon,
run `go test -tags enginevm -run '^TestCounterImageBuild$' ./internal/engine/apple`
to check the compiled bytes against the pin and reject a modified copy.

On a fresh boot, pass the program through `LoadCounterImage` before
calling `NewPostgresCounterSupervisor`. The loader verifies its own copy
so changes to the input buffer cannot alter the staged file. Discard
the boot if preparation fails.

The counter uses the immutable job base for `/init` and `/visitapp`.
It has its own image type because a one-shot job would lack the two
pairs of pipes that the app needs. The supervisor reserves 24 MiB for
that base and the input buffers in addition to the 256 MiB reserved
for PostgreSQL. That leaves 104 MiB for both jobs.

### Place the two counter jobs

PID 1 must pass a verified handoff and the accepted boot values to
`StartCounterDatabase`. Only this job gets volume A, the private null
device and the PostgreSQL files. The supervisor checks the stopped
control digest under lease before fork. The database gets 80 MiB.
Its stop writer, request reader and reply writer occupy fds 3–5.

Call `StartCounterApplication` once while the database is registered.
The app gets 24 MiB and no volume. It reads requests on fd 3 and writes
replies on fd 4. The supervisor checks that fds 5 and 6 are the opposite
ends of the database pipes. Checking directions alone would allow an
unrelated session's pipes. Both jobs use 500 millicores and 32 tasks
each and collect usage on retirement.

Use fresh blocking Go pipes. Close the borrowed ends after each start.
Discard the boot on error. The supervisor keeps only the pipe identities
so it cannot delay EOF.

The `pg-counter-app` bootstrap accepts only the prior count in canonical
decimal form. It checks four distinct pipe ends, marks fds 7 and above
close-on-exec and applies the ordinary fixture policy before running
`/visitapp`. The app announces readiness on its reply pipe. The usual
readiness writer on fd 3 would replace its request reader.

The `pg-counter-db` bootstrap accepts only `create` and `open`. It marks
all three job pipes close-on-exec so a server or client cannot delay EOF.
The app receives the final count on fd 5 of the database job. PID 1 must
also receive byte 1 followed by EOF on the separate fd 3 pipe. A leftover
child, socket, lock or server PID file prevents that byte.

The guest init adapter waits up to five seconds for both jobs to exit
after the app session ends. Calling shutdown first could interrupt a
clean stop. Once no children remain, even an open writer on fd 3 means
the boot failed. PID 1 checks both exits, OOM counts and usage samples,
then locks volume A again and checks both owner records before reading
the new control digest. The host still needs to verify the detached disk.

The database job shares the initialization rules for local files,
processes, timers and shared memory. It also needs nonblocking child
collection to check for orphans, a parent death signal, writeback and
blocking Unix streams for the native client and server. Giving the same
rules to the app or the Go probe would let them perform operations
they never need. The app gets no sockets. The probe keeps its narrower
nonblocking stream rules. None can open IP or vsock connections.

On Linux arm64 with seccomp, run
`go test -run '^TestVersionPermissions$' ./internal/engine/apple/testdata/init`
to check each profile in a separate process.

The counter database job uses the session inventory. Its fork thread
allows executable mappings only on the read-only package mounts for
`/lib` and `/usr/lib`. This lets the loader map the pinned server,
client and libraries without giving the app any package files. The
bootstrap checks the mount flags again inside the job. File mappings
alone cannot tell whether an empty `/bin` would allow execution or
whether the library mounts are writable. The job also checks that the
shell and initializer are absent, that it can map the loader and both
programs as code and that it cannot map the catalog, account file or
cluster version file as code. Volume A
stays writable and noexec.

Run `go test -run '^TestPostgresMountSelection$' ./internal/engine/guest`
on Linux to check which jobs get each mount. The test needs no mount
privileges.

### Supply one counter session to the disposable guest

The `postgres-counter` phase reopens an initialized PostgreSQL disk.
It never formats a volume or initializes a cluster. Supply the pinned
program as `/visitapp` and the package inputs under `/source`. The guest
checks the program before mounting the disk. It checks the owner records
and requires an empty volume B before and after the session.

The trusted ramdisk also supplies a single 104-byte `/counter-trial` file.
In order, it contains the 32-byte disk identity used as the relay project,
the eight-byte big-endian reservation generation, the 32-byte stopped
control digest and a fresh 32-byte relay key. Keep this key separate from
the boot key. Omit the one-shot job and hello keys.

The guest consumes the file before accepting a connection. Keeping the
expected values outside the relay lets the guest reject a reservation for
another disk or generation before starting either job. Trusting the disk
alone would allow a stale copy to supply its own expected digest.

The guest allows 45 seconds for the session after accepting the host.
The launcher must bound the whole boot, including the wait for a connection
and cleanup. Discard the boot on failure. No host launcher or CLI command
selects this phase yet.
