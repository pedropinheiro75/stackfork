# Apple silicon VM integration test

Exercise the guest control protocol in a disposable Linux VM. This test is
opt-in. It runs on an Apple silicon Mac with Virtualization.framework, the
Swift compiler, Go and cpio. It compiles a temporary launcher and gives that
launcher an ad hoc signature with the virtualization entitlement. It adds no
certificates, login items or trust settings.

Supply the uncompressed Linux arm64 kernel as `Image` and the five uncompressed
kernel modules listed in the test. Use Debian's arm64 installer kernel and
matching modules from linux-image-6.12.117+deb13-arm64. The test checks every
input against its pinned SHA-256 digest and never downloads anything.

```sh
STACKFORK_VM_INPUTS="$input_dir" go test -tags enginevm -count=1 -v ./internal/engine/apple
```

The guest has two virtual CPUs, 512 MiB of RAM, a console, entropy and one
virtio socket device. It has no external network adapter or shared
directories. The basic control and readiness tests run without a disk. Go runs as PID 1.
The test exchanges authenticated status messages,
requests shutdown and waits for the guest to power off. It never starts a
container or uses the active Docker context.

On a dedicated cold or prepared launch the test checks that the gate
refuses the retired URL while the listener is still active. The launch
owner then drains the route, shuts down or disconnects the guest, waits
for the launcher and retires the session. The next generation uses the
same reserved port. Shared guests keep their separate shutdown path.

The throwaway initramfs contains random keys used only for this run.
The test removes the initramfs as soon as the first status reply arrives.
A forced termination of the test process can leave its private temporary
directory behind. This delivery method is suitable for disposable tests only.

## Verify the build status image

The build status program has its own executable and image digests.
The loader checks both and discards the staged files. A separate supervisor
boots this program in the VM test and in the local
[create-status trial](#store-one-build-status-record). The normal CLI can
[prepare and check a checkout](#prepare-a-build-status-checkout) for it.
Three explicit options run the helper. They can
[store a record](#store-a-record-with-the-normal-cli),
[read it again](#read-a-record-with-the-normal-cli) and
[serve a few reads of it](#serve-a-record-with-the-normal-cli).

On Apple silicon with Go 1.26.10, run these checks from the repository
root. They need no kernel, disk image or Docker daemon.

```sh
go test -race -count=1 ./internal/engine/apple/testdata/status
go test -race -tags enginevm -count=1 -run '^TestStatusImage$' ./internal/engine/apple
```

The first test command exercises the session over local pipes. The
second builds the Linux arm64 program twice in private directories,
checks the image and rejects a swap with the API image in either
direction. Neither command boots the new program.

The full `.harness/check.sh --engine-vm` suite requires the session
and image checks. It also cross-compiles the Linux arm64 standard
input and output fixture without running it.

`TestGuestBuildStatus` boots the pinned program in three disposable VMs.
The first job stores a synthetic build result on a fresh ext4 disk and
reads it back. After shutdown the host copies the disk. The second job
reads the original. The third reads a restored copy 32 times. Each boot
has one job, a read-only root and a private data mount.

After the first authenticated status check the host sends the build
record on relay slot 1 during creation only. It waits for the reply
before reading on slot 2. Each read carries a fresh host challenge.
The supervisor and the host both check the full 110-byte reply against
the request and expected build. An interrupted write has an unknown
outcome. The host never retries it. The host checks the job count and
guest memory on the control stream before and after the calls, then
requests shutdown.

Each boot uses a fresh relay key. The route binds the trial owner, build
record, image digest and launch generation. The disk marker binds the
same owner, record and image across all three boots.

The host side of a boot is in `status_session_darwin_arm64.go`, behind the
`enginevm` tag. The caller supplies one record. The guest input, the
identity and the reply checks all use it. A matching reply shows that the
guest returned that record. It does not verify the build. The VM test
supplies a synthetic record. The create-status and read-status trials use
the same code with a record from their caller.

Run this command on Apple silicon to check the encoding, invalid input,
bad replies, crossed routes, lost replies and cancellation. It uses local
pipes and does not boot a VM.

```sh
go test -race -tags enginevm -count=1 -run '^TestStatus(Relay|Session.*)$' ./internal/engine/apple
```

This covers clean shutdown and restart. It does not cover a crash during
a write, a project build or automatic wake of this workload.

### Build and verify the status files

Use the [local build prerequisites](#verify-the-local-boot-files-too)
and the trusted formatter from the disk tests. Set `$status` to a new
private directory path outside the checkout. Use absolute physical paths.

```sh
scripts/build-guest-trial.sh --status "$status" "$STACKFORK_VM_MKE2FS" || exit 1
"$status/stackfork-guest" check-status-inputs -boot-inputs "$inputs"
```

The script builds the status program, Linux init, Swift launcher and a
helper with only the five status commands. It also formats a blank 32 MiB
disk. On success the helper prints `verified local status files`. It
checks the program against the source pin and the other three files
against digests recorded at build time. Discard partial output on error.

The second command repeats those checks and verifies the external
kernel and modules. Expect `verified status boot inputs`. Both checks
read the files as they are at that moment. Neither starts a VM or
prepares a checkout. Use a separate build without `--status` for the
API commands below.

### Prepare a build status checkout

Use the normal Stackfork CLI on Apple silicon. You need no Docker
client or VM files, and the commands do not call Git.

1. Create a disposable Git checkout on `main`. Copy the pinned
   [status Compose file](../composeplan/testdata/status/compose.yaml)
   to its root as `compose.yaml`.
2. Set `root` to the absolute physical path of the checkout, without
   symlinks. Run the following in Bash.

   ```sh
   state=$(stackfork doctor --guest-status-prepare "$root") || exit 1
   printf 'Trial state in %s\n' "$state"
   stackfork doctor --guest-status-check "$root" "$state"
   ```

3. Expect `Prepared guest status at 127.0.0.1:PORT. Startup was not checked.`
   with the port saved for this checkout.
4. Remove only that state directory when you finish.

Each prepare creates a new directory under `/private/tmp` and leaves
earlier ones alone. It tries an exclusive bind on loopback in 20000–25999
and releases the port immediately. Startup can still fail if the port
becomes busy. The check reads the branch, source file, manifest
and snapshot. It writes nothing and does not test the port.

Both commands accept only the pinned source, image, target port 18081,
resource limits and the `status.localhost` name. They refuse the API
sample. The API commands refuse the status sample and its state.
These commands do not start the build status program.

### Store one build status record

This experimental trial boots one private VM. It stores one record on a
new disk, reads it back with a fresh challenge and shuts the VM down.
Only the helper from the `--status` build does this work. The normal CLI
can [run that helper for you](#store-a-record-with-the-normal-cli).

You need the [status build](#build-and-verify-the-status-files) and an
unused [preparation](#prepare-a-build-status-checkout). Trust the local
build and the kernel files. Keep the bundle outside the checkout and the
state directory. Keep other writers out of all three.

1. Set `record` to the 32 lowercase hex characters that
   `buildstatus.Record.Encode` returns. The normal CLI can
   [prepare them](#prepare-a-record-from-its-fields). For a synthetic
   failed build, use `01020f1e2d3c4b5a0001117100000000`.
2. Run the following in Bash. Send exactly 32 bytes and EOF within five
   seconds. The command refuses a trailing newline.

   ```sh
   printf '%s' "$record" |
     "$status/stackfork-guest" create-status -boot-inputs "$inputs" "$root" "$state"
   ```

3. Expect exit status zero and only `status record stored and read back`.
   The output never includes the record. The work has a 60-second limit.
   Printing the result comes after it and has no limit.

The result means that the guest stored the supplied record, returned it
and released the disk. It does not show that a build ran or that the
result is true.

The error message tells you if the preparation is still usable.

- `guest status create refused` means that this call did not start an
  attempt. Correct the input, the files or a busy port and run it again.
  A preparation that already has a `guest-status` directory always gets
  this answer. Make a new preparation in that case.
- `guest status create failed, do not retry this preparation` means that
  the attempt started and its outcome is unknown. The disk may or may not
  hold the record. Keep the directory as evidence or remove the whole
  state directory. Use a new preparation for the next trial.

The helper catches signals only during the work. If nobody reads its
output, a signal such as Ctrl-C ends it. A closed output pipe can end it
too. In both cases the exit status is not zero and the message may be
missing. Look in the prepared project directory. Without a `guest-status`
directory, no attempt started. With `guest-status/stored.json`, the only
attempt stored its record. Otherwise treat the attempt as unfinished.

The helper checks the bundle, kernel files, checkout, manifest and private
directories. It reserves the saved port, checks the preparation again and
creates `guest-status` in the prepared project directory. That directory
is the only claim. The helper never removes it, so a lost reply cannot lead
to a second write. A copy of the whole state directory is a separate
preparation with its own disk.

The helper holds the port until the launcher exits and the disk is
detached. The port serves nothing. The guest runs one job. A changed
checkout, an unexpected reply, a signal, host sleep or a failed port
listener ends the attempt and stops the launcher.

The helper then closes the port and writes the receipt only if the listener
closed without an error. The receipt does not reserve the port.

On success `guest-status` holds three files.

- `volume.img` is the detached disk. The helper checks that it is the
  original file with no other link, and hashes it after the launcher exits.
- `volume-00000001` is the launch journal. It says stopped after both a
  success and a controlled failure.
- `stored.json` appears only after a success. It has the digests of the
  manifest and the disk, and one digest over the owner, record and image.
  Without this file, treat the attempt as unfinished.

The [read-status trial](#read-a-stored-build-status-record) checks this
disk later. A forced kill of the helper can leave boot
files, including the boot keys, in `guest-status/boot`. Check that the
launcher has exited before you remove them. This trial does not cover host
power loss, a crash during a write, traffic on the port or wake on demand.

`TestStatusCreateHelper` runs the real helper and needs the VM inputs.
The other cases use a stand-in for the launcher and start no VM. Run them
on Apple silicon with Go 1.26.10.

```sh
go test -race -tags enginevm -count=1 -run '^TestStatusCreate(Refusals|Identity|Once|Unfinished|Reservation)$' ./internal/engine/apple
```

### Read a stored build status record

This experimental trial confirms a stored record after the writer has
exited. It boots a new private VM on a copy of the disk. Use it only with
a disposable preparation on Apple silicon. Only the helper from the
`--status` build does this work. The normal CLI can
[run that helper for you](#read-a-record-with-the-normal-cli).

You need a preparation with a finished `create-status` attempt, its
unchanged checkout, and the same record. Trust the local build, the kernel
files and the state directory. Keep other writers out of all of them. The
[normal CLI](#store-a-record-with-the-normal-cli) can also be the writer.

1. Set `record` to the 32 characters that you stored.
2. Run the following in Bash. The input rules match `create-status`: exactly
   32 bytes and EOF within five seconds.

   ```sh
   printf '%s' "$record" |
     "$status/stackfork-guest" read-status -boot-inputs "$inputs" "$root" "$state"
   ```

3. Expect exit status zero and only `status record verified`. The work has
   a 60-second limit.
4. Run it again if you want. Each run is a new process, VM and challenge.

The result means that a new guest found your record on a copy of the disk
and returned it. It does not show that a build ran or that the result is
true. The digests in `stored.json` find damage and mixed files. They do not
prove who wrote them.

A failed verification prints `status record not verified` and exits with
status 1. This covers a wrong record, a changed checkout, unfinished or
changed files, a running writer or reader, and a failed or interrupted boot.
It does not mean that the record is gone. The helper never retries or
repairs anything. Correct the cause and run the command again.

Two other failures are not failed verifications.

- A wrong command line, such as one without `-boot-inputs`, prints a usage
  line with exit status 2. The helper read no input and no files.
- The helper can verify the record and then fail to print the result. It
  prints `status record verified, but the result was not printed` with exit
  status 1. If standard output is a closed pipe, SIGPIPE ends it without a
  message. A signal can also end it while it waits to print. Run the command
  again with a working output.

Before the boot the helper takes the lock on `guest-status` and holds it
until the end. It accepts only this state:

- The directory holds exactly the three files of a finished attempt. All
  are private regular files with one link.
- The journal says stopped, for this owner, in generation two. Creation
  saves generation one and its only boot uses generation two.
- `stored.json` has the exact bytes that the writer produces for this
  manifest, record and disk.

The helper copies the disk to a new `/private/tmp/sf-read-PID-*` directory,
where `PID` is its process ID. Only that copy gets a link in the boot
directory. The guest mounts it for writing, so its filesystem metadata can
change. The read uses the relay's resume route and one read slot. It never
opens the write slot.

The helper checks the checkout and the three original files again right
before it starts the VM and before the guest gets its challenge. The guest
must unmount the copy and the launcher must exit without an error. The
helper then repeats the check. The files must keep their bytes, inodes, link
counts and modification times. The helper removes the copy before it reports
success. It never writes to the preparation.

The read opens no listener. It does not check or reserve the saved port,
and it works while another process uses that port.

A signal during the work stops the launcher and removes the copy. A forced
kill can leave the copy and its boot keys behind. Check that no helper has
that process ID and that the launcher has exited, then remove the directory.
The original files stay as they were.

`TestStatusCreateHelper` also covers this command with the real helper and
VM. The other cases use a stand-in for the launcher and start no VM.

```sh
go test -race -tags enginevm -count=1 -run '^TestStatusRead' ./internal/engine/apple
```

This trial does not cover restoring the disk, wake on demand or traffic.
Docker stays the default.

### Prepare a record from its fields

`stackfork doctor --guest-status-record` encodes the revision, number and
result of one build. It works offline on every platform. It needs no
checkout, Docker or Git and starts no VM.

1. Run the following in Bash with the fields of your build. These values
   are synthetic.

   ```sh
   revision=0f1e2d3c4b5a build=70001 result=failed
   record=$(printf '%s %s %s\n' "$revision" "$build" "$result" |
     stackfork doctor --guest-status-record) || exit 1
   ```

2. Continue only if the command exits with status zero. `record` then has
   the 32 characters for the store, read and serve commands.

The input is one line that ends in a line feed, followed by EOF. It has
three fields in this order, with exactly one space between them.

- The short revision has 12 lowercase hex digits that are not all zero.
- The build number is from 1 to 4294967295 without a leading zero.
- The result is `passed` or `failed`.

Send the fields only on standard input. The command accepts no other
arguments. When it is called correctly, it waits up to five seconds for the
whole input and EOF, and up to five seconds for each write.

Success prints exactly 32 bytes with no newline. Keep them private. They
repeat your fields and do not show that a build ran or that the result is
true. On failure the exit status is 1. No message includes a field.

- `guest status record not prepared`: the input was malformed, late or could
  not be read. Nothing was printed on standard output.
- `guest status record not printed`: the write to standard output failed or
  took too long, for example because the reader of a pipe had closed it.
  Discard anything that came out.

### Store a record with the normal CLI

An ordinary Stackfork build on Apple silicon can run the same trial. It
starts a private copy of the helper, never the file in your bundle.
Follow the requirements and record format of the
[direct command](#store-one-build-status-record).

1. Record the helper digest right after you build the bundle from trusted
   source. Keep it apart from the bundle and the checkout. Never take it
   from the project or from a bundle you no longer trust.

   ```sh
   pin=$(/usr/bin/shasum -a 256 < "$status/stackfork-guest") || exit 1
   pin=${pin%% *}
   ```

2. [Prepare the record](#prepare-a-record-from-its-fields) in `record` and
   check that the command succeeded. Each preparation takes only one record.
3. Send exactly 32 bytes and EOF within five seconds. Use absolute
   physical paths, in this order and with no other flags.

   ```sh
   printf '%s' "$record" |
     stackfork doctor --guest-status-create "$root" "$state" "$status" "$pin" "$inputs"
   ```

4. Expect exit status zero and only `status record stored and read back`.

The CLI checks the record and the preparation, then copies the helper,
init, launcher, status program and blank disk to a new private directory.
It checks the helper's digest and Go build information in that copy, and
checks that the preparation is still the same one. The helper runs with an
empty environment and gets the record only on standard input. It checks
the other files and the preparation again. The digest is the only proof
that the helper is yours. It runs as a normal program with your access.

Success needs exit status zero and exactly the expected line from the
helper. The CLI never repeats the helper's output, the record or a path.
On failure the exit status is 1 and the message says what is known.

- `guest status create refused, this call started no attempt` applies only
  to this call. If you know the preparation is unused, correct the input,
  the files or a busy port and try again. A preparation that already has
  a `guest-status` directory always gets this answer.
- `guest status create has an unknown outcome. Do not repeat
  --guest-status-create on this preparation. Check the original record with
  --guest-status-read` means the helper started but the CLI could not
  confirm the result. This can happen if you interrupt the command as
  the helper finishes.
- `guest status record stored, but the result was not printed`: the record
  is stored. Standard output was closed.
- `guest status record stored, but the private helper copy was not removed`:
  the record is stored. Remove the copy yourself.

If the outcome is unknown or the CLI exits without a message, wait for the
helper and launcher to exit. Use [`--guest-status-read`](#read-a-record-with-the-normal-cli)
with the original 32 bytes, the same trusted bundle and the digest you saved
at build time. A failed read does not prove that the write failed. Use a new
preparation for any new write.

The CLI interrupts the helper after 70 seconds, or when it receives a
signal such as Ctrl-C. It kills the helper eight seconds later if it is
still running. It removes the copy only after the helper exits. If you kill
the CLI itself, the helper can finish alone and its copy stays in a
`/private/tmp/sf-status-*` directory. Check that the helper and the
launcher have exited before you remove it.

The CLI never retries, removes a claim or starts this trial from another
command. `stackfork up` still uses Docker.

These tests use stand-ins for the helper and start no VM. They also cover
the read and serve options.

```sh
go test -race -count=1 -run '^TestStatusCommand' ./internal/engine/apple
go test -race -count=1 -run '^TestGuestStatus(Create|Read|Serve)' ./internal/cli
```

### Read a record with the normal CLI

An ordinary Stackfork build on Apple silicon can also run the
[read trial](#read-a-stored-build-status-record). Use it after the writer has
exited. The same requirements apply. You also need the helper digest from
[the steps above](#store-a-record-with-the-normal-cli). Record it when you
build the bundle, never at the time of the read.

1. Set `record` to the 32 characters that you stored.
2. Send exactly 32 bytes and EOF within five seconds. Use absolute
   physical paths, in this order and with no other flags.

   ```sh
   printf '%s' "$record" |
     stackfork doctor --guest-status-read "$root" "$state" "$status" "$pin" "$inputs"
   ```

3. Expect exit status zero and only `status record verified`.
4. Run it again if you want. Each run boots a new VM on a new copy of the
   disk.

The CLI checks the input and the preparation, and stages and starts the
helper, in the same way as for a new record. The helper gets the record only
on standard input. Success needs exit status zero and exactly the expected
line. The result means the same as for the direct command. It does not show
that a build ran or that the result is true.

On failure the exit status is 1. The CLI never repeats the helper's output,
the record or a path.

- `guest status record not verified`: the CLI has no confirmation. The cause
  can be the input, a changed checkout or bundle, a preparation without a
  finished attempt, a helper without this command, or an interrupt. It does
  not mean that the record is gone. Correct the cause and run it again.
- `guest status record verified, but the result was not printed`: standard
  output was closed.
- `guest status record verified, but the private helper copy was not removed`:
  remove the copy yourself.

A wrong command line also gives exit status 1. The message is the usage line
or `invalid guest trial SHA-256`. A signal that arrives while the CLI prints
can end it without a message.

The read never writes to the preparation. An unused preparation stays unused
and can still take its one record. The saved port can be busy.

The time limits match the store option. The CLI interrupts the helper after
70 seconds or on a signal, and kills it eight seconds later. After a forced
kill of the CLI or the helper, look for `/private/tmp/sf-status-*` and
`/private/tmp/sf-read-PID-*`. Check that the helper and the launcher have
exited before you remove them.

No other command starts this read, and Stackfork never does it on its own.

### Verify a stored record on request

`ServeStatus` in `status_demand_darwin_arm64.go` is an internal experiment
behind the `enginevm` tag. Only the
[serve-status trial](#serve-a-stored-record-with-the-helper) calls it. The
normal CLI can run that helper, but does not contain this code. It repeats the
[read trial](#read-a-stored-build-status-record) for one to eight GET requests
to one private URL, with a new VM and a new copy of the disk each time. A
caller can ask for [warm visits](#keep-the-guest-between-visits) instead. The
steps below are the ones without them.

The caller supplies the record, the same paths as `ReadStatus`, the number of
visits, whether to wait for the port, whether to keep a guest between visits,
and a writer for the URL. The call runs
in the foreground. It refuses any other number before it looks at the files.

1. It makes every check of the read trial and locks `guest-status`.
2. It takes the saved port on 127.0.0.1, then compares the original files
   and the checkout with step 1. A busy port is refused at once, unless the
   caller asked for a wait.
3. It writes one line, `http://127.0.0.1:PORT/PATH`, with a new random path.
   A short or failed write withdraws the URL and ends the call.
4. It waits without a VM or a copy of the disk.
5. On a valid GET it makes the same comparison, copies the disk and boots
   the copy. It repeats the comparison right before the VM starts, before
   the guest gets its challenge and after the VM exits. It removes the copy
   and checks for a cancellation. Only then does it reply
   `status record verified`.
6. After the last reply it closes the port and then releases the lock.

A valid request is an HTTP/1.1 GET with the exact numeric host, port and
path. It has no query, body, upgrade or prefetch header. Other complete
requests get an empty 404, HEAD included. A malformed or oversized request
gets no reply. A header name with a space, such as `Sec-Purpose :`, is
malformed. None of them starts a VM or uses up a visit. During a boot,
another valid GET gets an empty 503. It does not join the boot or wait for
the next one.

The first failed check ends the call with an error and an empty 500 reply.
There is no retry. After a cancellation the call starts no reply and admits
no request. No reply contains the record, a digest, a path or a reason. As
with the read trial, a verified record does not show that a build ran.

Know these limits before you build on it:

- The whole call has one minute, including the checks, every wait and every
  boot. More visits do not extend it. The limit also cuts off a boot that is
  already running. Time during which the Mac sleeps may not count while the
  call waits.
- Any local process can connect. The URL is the only credential, so keep it
  out of logs. The writer must be trusted and must not block, because a
  cancellation cannot interrupt it.
- A connection has two seconds to send at most 4096 bytes. The port admits
  64 connections at a time, so a local process can still crowd out others.
- A client that disconnects during a boot does not stop it and has used its
  visit. If the reply cannot be written, the call ends with an error. A
  written reply does not prove that the client read it.
- A reply has two seconds, or less when the minute ends first. A
  cancellation interrupts it. The call then returns an error, even if the
  client got the whole reply.
- After each complete `status record verified` reply, the call keeps the
  connection open for up to 20 ms, so that the client can close first. The wait
  also ends at the limit of the reply or of the minute, or when the client
  sends more data. Nothing during the wait changes the result of the visit. A
  cancellation does not cut it short. The next valid GET can enter during the
  wait, but its boot starts only afterward. No other reply gets this time.
- After a session, macOS can still
  [refuse the port for a while](#let-the-client-close-first). By default the
  call does not wait for it. The one-shot read does not need the port.
- With a wait, the call tries the same port again for up to 35 seconds of its
  minute. It keeps `guest-status` locked and checks the checkout and the
  preparation before every try and after a successful one. It compares the
  saved files only before it writes the URL. A program that accepts
  connections on the port ends the wait at once. It gets one connection
  without data.
- A forced kill can leave a `/private/tmp/sf-read-PID-*` directory, as in
  the read trial. The original files stay as they were.

`TestStatusDemandVM` uses the real status files and boots a VM for each
visit. It needs the VM inputs. The other cases use the stand-in launcher.

```sh
go test -race -tags enginevm -count=1 -run '^TestStatusDemand' ./internal/engine/apple
```

`TestStatusWarmVM` does the same for warm visits, in the test process and
through the built CLI. The other `TestStatusWarm` cases use the stand-in
launcher.

```sh
go test -race -tags enginevm -count=1 -v -run '^TestStatusWarm' ./internal/engine/apple
```

### Serve a stored record with the helper

This internal trial runs the [operation above](#verify-a-stored-record-on-request)
in the helper from the `--status` build. The normal CLI can
[run that helper for you](#serve-a-record-with-the-normal-cli). The
requirements of the [read trial](#read-a-stored-build-status-record) apply.
The saved port must also be free.

1. Set `record` to the 32 characters that you stored.
2. Run the following in Bash. The input rules match `create-status`: exactly
   32 bytes and EOF within five seconds.

   ```sh
   printf '%s' "$record" |
     "$status/stackfork-guest" serve-status -boot-inputs "$inputs" "$root" "$state"
   ```

3. Expect one line, `http://127.0.0.1:PORT/PATH`. The helper keeps running.
   Any local process with this URL can use up a visit. Do not log standard
   output or share it.
4. Send two GET requests to that URL from the same Mac, one after the other.
   Each boots a new VM and gets `status record verified`.
5. Expect the last line `status record verified on two visits` and exit
   status zero. The helper has closed the port and released the lock by then.

Require the URL, the exact last line and exit status zero together. The URL
alone, or any other exit status, is not a success. After an error, treat the
URL as withdrawn, even if it arrives late.

The input, the checks, both waits and both boots share one minute. The helper
stops waiting for each line that it prints after three seconds. This also
covers usage and error lines, so a full pipe cannot keep the port or the lock.
It does not change the flags of an inherited pipe. Stopping a VM and removing
its copy can add a short time.

The number of visits is always two here, and a busy port is refused at once.
A `-visits`, `-wait-port` or `-warm` flag is a wrong command line.

- `status record not served` with exit status 1 covers a refused input, a
  busy port, a failed visit, the time limit, a signal and a URL that was not
  printed. The helper has withdrawn any URL. Correct the cause and run it
  again. You get a new path.
- `status record verified on two visits, but the result was not printed` with
  exit status 1 means that both visits succeeded.
- A wrong command line prints a usage line with exit status 2. The helper
  read no input and no files.

No message includes the record, the URL or a file name. A message can be
missing when its output is closed or full. While the helper prints its last
line or an error, a signal or a closed pipe can end it. The exit status is
then not zero.

If you start this command from another program, the helper does not notice
when that program dies. It then keeps the port until a signal, the visits or
its minute ends it.

The serve cases of `TestStatusCreateHelper` run the real helper and VM. They
also cover the [owned command](#serve-a-record-with-the-normal-cli) that the
CLI uses. They need the VM inputs.

### Serve a record with the normal CLI

An ordinary Stackfork build on Apple silicon can also run the
[serve trial](#serve-a-stored-record-with-the-helper). This is an experiment
for disposable preparations. Use it after the writer has exited. You need the
same status build, boot inputs and unchanged checkout, and the helper digest
from [the store steps](#store-a-record-with-the-normal-cli). Record the
digest when you build the bundle, never at the time of the serve. The saved
port must be free, or [free soon](#wait-for-the-saved-port).

1. Set `record` to the 32 characters that you stored.
2. Send exactly 32 bytes and EOF within five seconds. Use absolute
   physical paths, in this order. The only other flags are `--visits`,
   `--wait-port` and [`--warm`](#keep-the-guest-between-visits).

   ```sh
   printf '%s' "$record" |
     stackfork doctor --guest-status-serve "$root" "$state" "$status" "$pin" "$inputs"
   ```

   The URL closes after two visits. For another number, put `--visits N`
   directly after `--guest-status-serve`. `N` is one digit from 1 to 8.

   ```sh
   printf '%s' "$record" |
     stackfork doctor --guest-status-serve --visits 3 "$root" "$state" "$status" "$pin" "$inputs"
   ```

3. Expect one line, `http://127.0.0.1:PORT/PATH`, while the command keeps
   running. `PORT` is the saved port. Any local process with this URL can use
   up a visit. Do not log standard output or share it.
4. Send that number of GET requests to the URL from the same Mac, one after
   the other. Each boots a new VM and gets `status record verified`.
5. Expect the last line `status record verified on two visits` and exit
   status zero. For one visit the line ends with `on one visit`. For three or
   more it ends with the digit, such as `on 3 visits`.

If you know how many reads you need, choose that number instead of starting
another session after two. A new session needs the saved port again, and macOS
can refuse it [for a while](#let-the-client-close-first). All visits still
share one minute. Eight is a limit on the work of one session. It does not
promise that eight boots fit.

Require the URL, the exact last line and exit status zero together. The URL
alone proves no visit. After an error, treat the URL as withdrawn, even if it
arrives late. A verified record does not show that a build ran.

The CLI checks the input and the preparation, and stages and starts the
helper, in the same way as for a new record. It passes the URL on as soon as
the line is complete and has the exact address of this preparation. It prints
the last line only after the helper reported exactly that number of visits,
wrote nothing to standard error and exited with status zero, and its private
copy is gone. Any other output from the helper makes the session fail. The CLI
never repeats it.

To withdraw the URL, interrupt the CLI and wait for it to exit. The helper
then closes the port and releases the lock. Closing the reader of standard
output is not enough. The CLI notices a closed reader only when it writes
there again, which is after the last visit. Until then the URL can still work.

The CLI waits up to three seconds for each write of its two lines. If the
write of the URL line fails or does not finish, it interrupts the helper. A
pipe can accept the whole line although nobody reads it. The URL then stays
active.

The limit does not cover the error message. If standard error is full, the
CLI can wait there without a limit. By then the helper has exited and the CLI
has tried to remove its copy. Read standard error, or send another signal to
end the CLI.

On failure the exit status is 1. No message includes the URL, the record or
a path.

- `guest status port is busy. Wait for the port or use --guest-status-read`:
  the saved port was in use, so the CLI printed no URL. The holder can be
  another program or an old connection from an earlier session. The CLI does
  not name it. Run the command again when the port is free, or
  [let it wait](#wait-for-the-saved-port). You can also use the
  [read option](#read-a-record-with-the-normal-cli) now. It does not need the
  port. With `--wait-port`, the message means that the last try found the port
  in use, or that a program accepts connections on it. The port can become
  free after that try, before the message appears.
- `guest status record not served`: the CLI has no confirmation of all
  visits. A client may already have a verified reply. The cause can be the
  input, a changed checkout or bundle, a failed visit, the time limit, an
  interrupt or a URL that was not printed. Correct the cause and run it
  again. You get a new path.
- `guest status record not served, and the private helper copy was not removed`:
  the same, and a `/private/tmp/sf-status-*` directory is still there. Check
  that the helper and the launcher have exited, then remove it yourself.
- `guest status record verified on two visits, but the result was not printed`:
  standard output was closed or full, or a signal arrived before the last
  line. With another number of visits, this message and the next one name it.
- `guest status record verified on two visits, but the private helper copy was not removed`:
  remove the copy yourself. The last line is not printed in this case.

A wrong command line also gives exit status 1. The message is the usage line
or `invalid guest trial SHA-256`.

The helper has one minute for the input, the checks, every wait and every
boot. The CLI interrupts it after 70 seconds or on a signal, and kills it
eight seconds later.

If the CLI dies, even from a forced kill, the helper withdraws the URL, closes
the port, releases the lock and exits. Stopping a VM can add a short time.
Nobody removes the CLI's private copy in that case. After a forced kill of the
CLI or the helper, look for `/private/tmp/sf-status-*` and
`/private/tmp/sf-read-PID-*`. Check that the helper and the launcher have
exited before you remove them.

For this the CLI runs `serve-status-owned`, an internal command of the helper.
It works like `serve-status`, but also needs the read end of a pipe as file
descriptor 3. The CLI holds the only write end and never writes to it. The
helper stops when that end closes, on any data or on a read error, also while
it waits for the record. Without the pipe it refuses to serve. If the saved
port is in use, it prints only `status port is busy` to standard error and
exits with status 1. The CLI accepts that answer only as the whole output and
without an interrupt. With a helper that lacks the command or the new
answer, the CLI reports `guest status record not served`.

For two visits the CLI starts this command as before. For another number it
adds `-visits N`. The helper then confirms that number in its last line. The
CLI accepts no other number. An older helper refuses the flag, so the
session fails before it prints a URL. The CLI never falls back to two visits.
For `--wait-port` it adds `-wait-port`. An older helper refuses that flag too,
and the CLI never falls back to a session without the wait. The same applies
to `--warm` and `-warm`.

Build the CLI and the bundle from the same revision. The direct commands never
look at descriptor 3.

The serve never writes to the preparation. You can repeat it or use the
[read option](#read-a-record-with-the-normal-cli) afterward. No other command
starts this serve, and `stackfork up` still uses Docker.

#### Let the client close first

On macOS, the side that closes a TCP connection first keeps it in TIME_WAIT
for a while. If that side is the helper, the next session can find the saved
port busy.

After each complete `status record verified` reply, the helper therefore
waits up to 20 ms for the client to close. The wait is shorter if the reply
reaches its two-second limit or the session reaches its minute. `curl` stops
at `Content-Length` and needs no change. The wait applies to every visit, also
the last one. It never changes the result of a visit.

This makes a busy port less likely. It does not promise a free one. The port
can still be busy in these cases:

- The client reads until EOF, or takes longer than the wait to close. It gets
  the complete reply, but the helper closes first.
- The client sends more data after its request. That ends the wait.
- The helper refuses a request. The empty 404, 503 and 500 replies have no
  wait. A malformed request, or a connection above the limit of 64, gets no
  reply and no wait. A browser can cause a 404 when it asks for an icon.
- The helper cannot send the whole reply, or an interrupt or the end of the
  minute comes before the reply is complete.
- A connection without a complete request is still open when it reaches its
  two-second limit or the session ends.
- Another program uses the port, or an older connection still holds it.

One such connection is enough. Send only the GET requests that you need, and
use `--wait-port` to start another session on the same port. It gets a new URL.

The helper contains this wait, so build the bundle from the revision of the
CLI. An older helper closes without waiting for the client.

#### Wait for the saved port

After a session, macOS can refuse the saved port although no program listens
on it. In two trials this lasted about half a minute. The time can differ, and
the trials did not show the cause. The helper now
[lets the client close first](#let-the-client-close-first), but the port can
still be busy. To wait for the port, add `--wait-port`. Without it the command
refuses a busy port at once.

1. Put `--wait-port` directly after `--guest-status-serve`. With `--visits N`,
   put it after the number. No other order works.

   ```sh
   printf '%s' "$record" |
     stackfork doctor --guest-status-serve --visits 1 --wait-port "$root" "$state" "$status" "$pin" "$inputs"
   ```

2. Expect no output during the wait. It lasts up to 35 seconds.
3. Expect the URL line soon after the port is free. The port is the same and
   the path is new. Continue as in a session without the wait.

The wait is part of the one minute of the session and does not extend it. A
long wait leaves less time for the visits. Choose a small number. The option
does not promise that the port becomes free or that all visits fit.

The helper tries the port about twice a second. It never uses another port or
shares this one. Before every try it checks the checkout and the preparation
again. A change ends the session. The helper compares the saved files again
before it prints the URL. If a program accepts connections on the port, the
wait ends at once. That program gets one connection without data.

If the time is over and the last try found the port in use, the command ends
with the busy port message and prints no URL. To stop earlier, interrupt the
command and wait for it to exit. The message is then
`guest status record not served`.

The helper keeps the preparation locked while it waits. The
[read option](#read-a-record-with-the-normal-cli) fails during that time. To
read the record without the port, let the command end first or interrupt it.

The CLI and the bundle must both know the option. With an older bundle the
command ends with `guest status record not served` and prints no URL. Rebuild
the bundle from the revision of the CLI, or leave out `--wait-port`.

#### Keep the guest between visits

By default each visit boots a VM and gets its reply after that VM has shut
down. With `--warm`, a guest stays after a reply and can answer the next visit
too. This is an experiment for reads that follow each other closely.

1. Put `--warm` after `--visits N` and `--wait-port`, if you use them. No other
   order works.

   ```sh
   printf '%s' "$record" |
     stackfork doctor --guest-status-serve --visits 3 --warm "$root" "$state" "$status" "$pin" "$inputs"
   ```

2. Send two GET requests, one right after the other. The first boots a VM. The
   second uses the same VM if it arrives within one second of the first reply.
3. Wait a few seconds and send the third request to the same URL. It boots a
   new VM on a new copy of the original disk.
4. Expect the same last line as without the option, and exit status zero.

A reply and the last line prove different things:

- A reply `status record verified` means that the running guest returned the
  record for a new random challenge. The helper checked the guest's job after
  that, and the saved files and the checkout before and after. The guest has
  not shut down yet, so the reply does not cover its shutdown.
- The guest program reads the record from the private copy when it starts. A
  later visit to the same guest shows that this program still has the record.
  It does not read the disk again. The helper never stores or repeats a reply.
- The last line with exit status zero also means that every guest shut down
  cleanly and released its disk copy, the saved files did not change, and the
  copies are gone. If any of this fails, the session ends with
  `guest status record not served`, even after good replies to all visits.

Know the limits:

- The second counts from the end of the last reply, even if the client keeps its
  connection open. A guest also gets no new visit ten seconds after its launch,
  however busy it is. The rest of its 15 seconds is for the visit in progress
  and the shutdown.
- The helper checks both limits when it takes up a request. On a busy Mac, a
  request that arrived in time can therefore still get a new VM.
- A guest in this mode shuts down cleanly only after exactly 32 reads. Before
  the shutdown the helper makes the reads that no visit used. Each has its own
  challenge and must return the record. They add work to every shutdown, do not
  count as visits and never appear in a reply.
- A valid request that arrives during a shutdown waits for it and then gets a
  new VM. Another request at that time gets an empty 503. If the shutdown fails,
  the waiting request gets an empty 500 and the session ends.
- A changed file, a lost guest or a failed read ends the whole session. So does
  a Mac that sleeps while a guest runs. Nothing is retried on another guest.
- The helper does not notice a sleep while no guest runs, such as after an idle
  shutdown. That sleep does not end the session by itself. If the session still
  has time, the next visit gets a new VM. The same applies between two visits
  without `--warm`.
- The whole session still has one minute, and the number of visits stays the
  same. A request that is not valid never starts a VM or keeps one running.
- While a guest is idle, its VM and its 32 MiB copy of the disk stay on the Mac.

Both the CLI and the bundle must know the option. With an older bundle the
command ends with `guest status record not served` and prints no URL. To go
back, leave out `--warm`. The default session is the same as before.

### Run the whole cycle without Docker

`TestStandaloneStatusCLI` runs the CLI steps above once, from a compiled
sample to a last read. It is opt-in and needs no Docker client or daemon. Run it
alone with the command below, or use the
[project check](#check-the-cli-trials-together) for all CLI trials. The build
tags are the ones of the live handoff, but the test does not need
`STACKFORK_LIVE` or a socket.

You need:

- An Apple silicon Mac with Go 1.26.10 on an absolute PATH entry, Git and the
  Swift compiler. Trust the local toolchain and this source tree.
- `STACKFORK_VM_INPUTS`, the absolute path of the directory with the pinned
  kernel and [all 13 modules](#verify-the-local-boot-files-too).
- `STACKFORK_VM_MKE2FS`, the absolute path of the trusted
  [`mke2fs`](#volume-recovery) from the disk tests.

Export both variables and run this command from the repository root.

```sh
go test -race -tags enginevm,enginecli,enginehandoff -count=1 -timeout 15m \
  -v -run '^TestStandaloneStatusCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass. It means that the name, the tags or the platform
is wrong.

The test creates a temporary checkout with an empty home, and Git uses no user
settings or hooks. It builds the ordinary CLI and a matching `--status` bundle
from this source tree. All builds use the Go toolchain that runs the test, work
offline and start with an empty cache in a private home. They get none of your
environment variables, shell startup files or Go settings. The test then does
each step once:

1. Commit a fixed Go sample with the pinned status Compose file and compile it
   offline. The sample never runs.
2. Encode its commit, build number 1 and `passed`. The output must be exactly
   the expected 32 bytes.
3. Prepare a disposable state directory and store the record.
4. Serve with `--visits 1` and send one GET. Require the verified reply, the
   exact last line, exit status zero and no listener on the port.
5. Serve again with `--visits 1 --wait-port`. Require the same port and a new
   path. The first path must get an empty 404 and must not use up the visit.
   One GET to the new path must verify the record. The session must end as in
   step 4.
6. Read the record with `--guest-status-read`, which needs no port.

The saved disk, journal and receipt must stay the same from step 3 to the end.

Expect `--- PASS: TestStandaloneStatusCLI`. The `-v` output has a fixed line for
each finished part. It never shows the record, a private URL or the state
directory.

Know the limits:

- Each session has [one minute](#serve-a-record-with-the-normal-cli) for its
  checks, the wait and its visit. The wait takes up to 35 seconds of it. The
  test does not require the port to stay busy for any time.
- The test never repeats a CLI command, a write or a request. If the port stays
  busy for longer than the wait, the test fails. You can run it again. Each run
  uses a new checkout and state directory.
- The 15 minutes cover the builds and all steps. The run usually ends much
  earlier.
- A pass covers only this fixed status sample. The record does not show that a
  build ran. The test does not cover automatic sleep, wake on demand or your own
  project. [Another test](#check-both-idle-wakes-without-docker) covers sleep and
  wake for the pinned API. `stackfork up` still uses Docker.

The test removes its temporary files. It removes the state directory only if it
is still the one that it created and matches the checkout. Otherwise the test
fails and keeps the directory.

The test also keeps the directory if it cannot confirm the store. A confirmed
store needs exit status zero, the exact success line and matching saved files.
Without them the test fails with `kept guest state without a confirmed store`.
The message does not show the path. The disk may or may not hold the record.
The temporary checkout is gone, so the CLI cannot read this directory again.
Keep it as evidence until you know why the store failed, and do not store to it
again.

If the test is killed or reaches its 15 minutes, no cleanup runs. In all these
cases:

1. Check that the CLI, the helper and the launcher have exited.
2. Look in `/private/tmp` for `sf-guest-state-*`, `sf-status-*` and
   `sf-read-PID-*` directories. The temporary checkout and builds are in a
   `TestStandaloneStatusCLI*` directory in `$TMPDIR`.
3. Remove only the directories that you know are from this run, when you no
   longer need them as evidence.

There is nothing else to roll back. The test installs nothing and changes no
other checkout or Stackfork state.

### Check the CLI trials together

The standalone check runs sixteen tests in five groups.

- `TestStandaloneBuildIsolation` checks that the private builds ignore your
  settings and shell startup files.
- `TestStandaloneStatusCLI` is the [build status cycle](#run-the-whole-cycle-without-docker).
- `TestStandaloneIdleCleanup` checks the cleanup rules on synthetic files.
- `TestStandaloneIdleCLI` is the [idle trial](#check-both-idle-wakes-without-docker).
- `TestStandaloneIdleReadURLCLI` is the
  [idle trial with one read URL](#check-the-shared-read-url-without-docker).
- `TestStandaloneCheckpointCLI` is the
  [idle trial with a checkpoint](#check-the-idle-checkpoint-without-docker).
- `TestStandaloneRecoveryCLI` is the [recovery trial](#check-the-recovery-without-docker).
- `TestStandaloneRecoveryReadURLCLI` is the
  [recovery trial with one read URL](#check-the-shared-read-url-and-its-receipt-without-docker).
- `TestStandalonePairOutput` checks the errors for missing or incomplete URL
  lines and verifies that the next byte stays available to the caller.
- `TestStandalonePairCLI` is the [trial of two projects](#check-the-pair-without-docker).
- `TestStandalonePairIdleCLI` is the
  [trial of two projects with one idle wake](#check-the-idle-pair-without-docker).
- `TestStandalonePairReopenCLI` is the
  [reopen of both finished pairs](#check-the-reopened-pairs-without-docker).
- `TestStandalonePairServeCLI` is the
  [serve of both finished pairs](#check-the-served-pairs-without-docker).
- `TestStandalonePairWarmCLI` is the
  [warm session of both finished pairs](#check-the-warm-pairs-without-docker).
- `TestStandalonePairSaveCLI` is the
  [save of a pair before the first visit](#check-the-saved-pair-without-docker).
- `TestStandalonePairVerifyCLI` is the
  [verification after a lost result](#check-the-verified-pairs-without-docker).

You need the [prerequisites of the build status cycle](#run-the-whole-cycle-without-docker)
and the preflight tools: Node.js, actionlint and Gitleaks. Docker and
`docker-compose` can be absent. Export `STACKFORK_VM_INPUTS` and
`STACKFORK_VM_MKE2FS` as absolute paths and run the check from the repository
root.

```sh
.harness/check.sh --engine-standalone
```

Expect exit status zero and a `--- PASS` line for each of the sixteen tests.
The check also requires all five cases of `TestStandalonePairOutput`. A
missing input, a failed test or a missing or skipped test fails the check. The
first group runs twelve tests. Each of the last four tests runs separately.
The check prints the output of each group when it ends.

Know the limits:

- The first twelve tests share one limit of 15 minutes, and each of the last four
  has its own 15 minutes. In the first part, the limits of the builds, boots, blocked
  lines and port waits add up to more than that. Each of the two recoveries and
  the two resumes can wait up to 90 seconds for its port. So a slow run can reach
  the shared limit without a fault in one step. No cleanup runs then. Never count
  such a run as a pass.
- The check does not run the [live Docker handoff](#live-docker-handoff), and it
  ignores `STACKFORK_LIVE`. No other `.harness/check.sh` mode runs the
  thirteen CLI trials.
- The trials run only the fixed build status program and the pinned API from
  this source tree. A pass does not cover your own project. In regular use,
  `stackfork up` starts your Compose services with Docker, and the CLI never
  selects the guest in its place.

The check adds no cleanup of its own. If a trial fails or the check is killed,
follow the cleanup steps of the [build status cycle](#run-the-whole-cycle-without-docker),
of the [idle trial](#check-both-idle-wakes-without-docker) and of the
[recovery trial](#check-the-recovery-without-docker). The recovery trial with one
read URL and the idle trial with a checkpoint have the same steps. The trials of
two projects have [their own](#check-the-pair-without-docker).

## Live Docker handoff

This separate test uses a real local Docker daemon. Use the
[prepared checkout prerequisites](#prepared-checkouts) and set
`socket_path` to the absolute path of a local Docker Unix socket serving
Linux arm64. Run from the repository root with the guest inputs exported.

```sh
STACKFORK_LIVE=1 STACKFORK_HANDOFF_SOCKET="$socket_path" \
  go test -race -tags enginevm,enginecli,enginehandoff -count=1 -timeout 15m \
  -v -run '^TestTrustedHandoff$' ./internal/engine/apple
```

Each case gets a disposable checkout, private Docker config
and new project. The test imports a local scratch image and creates a
network and a named volume. The Docker program uses the guest application's
Go storage code with an HTTP entry point. The guest keeps its original
pinned executable and pipe protocol.

The built CLI starts the Docker service. The test writes one value, restarts
the container and reads it back. After `down` retains the volume, the test
prepares the pinned guest API on the same checkout. It allows up to 90 seconds
for an exclusive bind on the same service port. Each attempt checks the
branch, manifest, Compose source and prepared snapshot. The owner checks them
again after binding. A changed input aborts the launch. No write is retried.
The two build status cases use the build status guest on a separate port.
They leave the Docker service port free.

- `recover` uses the test harness and a host proxy. One listener stays
  reserved through four boots and proxy withdrawal. After a forced shutdown
  the first guest value must match Docker's. The test restores a backup
  and checks the guest's later value on a read-only wake.
- `wrong-owner` checks that the harness refuses a foreign project.
- `foreground` runs `stackfork doctor --guest-handoff`. Its verified
  helper owns the disk, listener and two boots without a host proxy.
  The test sends the PUT and GET, waits for idle shutdown and uses the
  fresh wake URL to read the value acknowledged by Docker.
- `foreground-reads` adds `--read-url` to the CLI handoff. It uses the
  same GET address on both wakes and between them. Each reply must
  include a different challenge and the original Docker value.
- `foreground-renew` opens three successive read sessions with one
  foreground owner. After the explicit last read, it requires a clean
  stop before returning to Docker.
- `foreground-checkpoint` runs the CLI handoff with `--read-url --checkpoint-after 3`.
  The CLI verifies the checkpoint before and after a busy port
  prevents resume. Once the port is free, a new owner must read the
  original value on a fresh URL before the test returns to Docker.
- `foreground-cancel` runs the same checks but cancels the checkpoint
  while the test listener still holds the port. It checks the stopped
  record and unchanged disk. Verification, cancellation and resume must
  all refuse the spent receipt before the test returns to Docker.
- `foreground-session` requests extra reads. It checks nine distinct
  replies on the first wake and the same sample on the next wake.
- `foreground-recover` uses `handoff -recoverable`. After the second
  idle shutdown the test kills only the sleeping foreground owner.
  It runs `stackfork doctor --guest-recover` with the receipt and checks
  that a new GET on the same port returns the original Docker value
  without another write.
- `foreground-cancel-recovery` loses the sleeping owner in the same way,
  then gives up the last guest read. Verify, recover and cancel must all
  refuse the receipt while the owner is alive. After the loss,
  `stackfork doctor --guest-recover cancel` must succeed while a test
  listener holds the port. The guest disk must stay unchanged. All three
  commands must then refuse the spent receipt, also with the port free
  and the old proof file put back. Before the test starts Docker again,
  it checks that the project has no containers or network. The original
  volume must still exist and no container may use it.
- `foreground-manual` starts the CLI handoff with `--recoverable` and
  interrupts it at the second sleep. The CLI must refuse recovery
  before Docker returns.
- `foreground-status` stores and verifies a
  [build status record](#store-a-record-with-the-normal-cli) between the two
  Docker runs. See [the steps below](#build-status-reads-around-a-docker-return).
- `foreground-shared-status` gives the guest the build record that Docker
  returned after restart. See [the shared record test](#check-the-same-build-record-on-docker-and-the-guest).
- `foreground-refusal` sends the wrong project to `doctor --guest-handoff`.
  It must refuse the transfer before creating a journal or starting a VM.
- `foreground-changed` waits for the guest started by `doctor --guest-handoff`
  to save the value and shut down on idle. The test changes one byte
  on the detached guest disk.
  The next GET must fail. The command must leave the journal stopped
  and release the port before the test starts Docker again.

In every case the test prepares Docker again on the same checkout. A new
container must serve the original value on the original URL from the
retained Docker volume. The test removes its own containers, volume,
network and image. The test controls the return to Docker. The guest
never mounts the Docker volume or copies changes back.

### Build status reads around a Docker return

Run only this case with the same prerequisites and variables. It builds its
own `--status` bundle with the formatter in `STACKFORK_VM_MKE2FS`.

```sh
STACKFORK_LIVE=1 STACKFORK_HANDOFF_SOCKET="$socket_path" \
  go test -race -tags enginevm,enginecli,enginehandoff -count=1 -timeout 15m \
  -v -run '^TestTrustedHandoff$/^foreground-status$' ./internal/engine/apple
```

Before Docker starts, the test puts the pinned
[status Compose file](../composeplan/testdata/status/compose.yaml) in the
checkout as `compose.yaml`. The Docker service uses only `docker.yaml`.
Neither file changes after that.

The test also writes a fixed, minimal Go program there. It commits the program
with the status file, then compiles it offline with the local Go toolchain.
The compiled file stays outside the checkout and never runs. The record has the
first 12 digits of that commit, build number 1 and `passed`. If the program
does not compile, the test stops before Docker starts.

1. Docker stores a value, restarts and returns it. `down` keeps the volume.
2. The built CLI encodes the three fields with
   [`doctor --guest-status-record`](#prepare-a-record-from-its-fields). The
   output must be exactly the expected 32 bytes and EOF.
3. `--guest-status-prepare` runs on the same checkout. The new state directory
   must have a different port from the Docker service.
4. `--guest-status-create` stores the output of step 2. `--guest-status-serve`
   verifies it on two GET requests and must confirm both before it exits.
5. The project must still have no container or network, and the Docker volume
   must be unattached and the same as before.
6. The test starts Docker again. A new container must return the original
   value on the original address from the original volume.
7. The CLI encodes the same fields again while the Docker service runs. The
   output must match step 2. `--guest-status-read` verifies the stored record
   with this new output and the same preparation. The service must not restart.

The saved disk, journal and receipt must stay the same from step 4 to the end.
The build is a synthetic sample, separate from the program in the Docker
service. The CLI and the guest only carry its fields. They do not check the
commit or show that the build ran.

The guest record and the Docker value are separate. Nothing copies one to the
other. The CLI runs these guest commands with an empty environment, so they get
no Docker socket. Only the test starts Docker. Stackfork does not fall back to
it or migrate data.

The `-v` output has one line for each guest verification. It never shows the
record, the private URL or the state directory. The test removes only the state
directory of its own project. If it reports a killed CLI, look for
`/private/tmp/sf-status-*` and `/private/tmp/sf-read-PID-*`. Check that the
helper and the launcher have exited before you remove them.

To check only that the test refuses unexpected encoder output, run this
command. It starts no VM and uses no Docker, CLI or guest inputs.

```sh
go test -race -tags enginevm,enginecli,enginehandoff -count=1 \
  -v -run '^TestStatusHandoffRecord$' ./internal/engine/apple
```

### Check the same build record on Docker and the guest

Use the same prerequisites as for `foreground-status`.

```sh
STACKFORK_LIVE=1 STACKFORK_HANDOFF_SOCKET="$socket_path" \
  go test -race -tags enginevm,enginecli,enginehandoff -count=1 -timeout 15m \
  -v -run '^TestTrustedHandoff$/^foreground-shared-status$' ./internal/engine/apple
```

This case builds the same sample and encodes its record before the first
Docker write. A test HTTP server in the Docker container uses the same
`buildstatus.Store.Serve` code as the guest. It must refuse a short write,
store the record once and refuse a second write with a different result.

After restart, the test sends a fresh challenge to Docker. It checks the
whole reply against the challenge and the expected build, then encodes the
returned record for the guest. After `down`, the test passes those 32 bytes
to `--guest-status-create` on standard input. Steps 3 to 7 above still apply.
Each Docker read has its own challenge. Only the test transfers a record.
The guest disk and Docker volume stay separate.

To check the HTTP server and reply validation without Docker or a VM on
the same Mac, run both commands.

```sh
go test -race -count=1 ./internal/engine/apple/testdata/dockerstatus
go test -race -tags enginevm,enginecli,enginehandoff -count=1 \
  -run '^TestAcknowledgedStatus$' ./internal/engine/apple
```

## Check a prepared API without booting a VM

On Apple silicon, the normal Stackfork CLI can check the prepared API.
The separate trial command uses the same check. To build that command,
choose an existing disposable output directory for `$out` and run
`go build -tags enginevm -o "$out/stackfork-guest" ./cmd/stackfork-guest`
from the repository root. Stackfork still uses Docker for `up`.

For a trusted, disposable Git checkout on `main`, use the pinned
[Compose file](../composeplan/testdata/compose.yaml) as `compose.yaml`.
Use a private home. For this exact file you can prepare the trial without
the Docker or Git client. Set `root` to the absolute physical checkout path
and run the following in Bash.

```sh
state=$(stackfork doctor --guest-prepare "$root") || exit 1
printf 'Trial state in %s\n' "$state"
stackfork doctor --guest-check "$root" "$state"
```

The command checks the branch and file digest, then isolates the saved
rendering built into the CLI. Each call creates a private directory under
`/private/tmp`. Keep its path for the rest of the trial. The command probes
a loopback port in 20000–25999. It does not reserve the port or consult
other state directories. Launch can still fail if the port is busy.
Remove only that trial directory after the owner exits and you no longer
need its disk or checkpoint. Temporary storage may disappear on reboot.

To exercise Docker Compose rendering instead, use a fresh private state
directory. Run the ordinary CLI's `learn` and
`prepare --hostname stable.localhost -f compose.yaml` with that state
directory and `STACKFORK_PORT_RANGE_END=25999`. Then run
`stackfork doctor --guest-check "$root" "$state"` with the absolute checkout
and state directories. You can also use
`"$out/stackfork-guest" check "$root" "$state"` for the same inputs.
The state argument is the parent of the project directory. The command
prints the prepared loopback address on success.
It reads the current branch, source, private manifest and snapshot. It
does not call Git or Docker, test the listener, start a guest or write state.

Use resolved paths without symlinks and a single worktree. The command
accepts only the pinned API, its resource limits and one stable allocation.
Any extra manifest fields, including secret references and startup intent,
invalidate the check. The check describes one point in time. Keep other
writers out of the trial. The stable test repeats the check before and
after reserving the port and refuses a changed allocation.

### Verify the local boot files too

Run the following from a trusted Stackfork source tree with Go 1.26.10
on an absolute PATH entry. Choose a new directory outside the application
checkout for `$bundle`. Use its absolute physical path for both commands,
without symlinks. On macOS, use `/private/tmp` in place of `/tmp`.
Set `$inputs` to the resolved directory containing the pinned
kernel and all 13 modules, including the disk modules.

```sh
scripts/build-guest-trial.sh "$bundle" || exit 1
pin=$(/usr/bin/shasum -a 256 < "$bundle/stackfork-guest") || exit 1
pin=${pin%% *}
"$bundle/stackfork-guest" check -boot-inputs "$inputs" "$root" "$state"
```

The script builds the Linux init and API and signs the Swift launcher
locally. It verifies the signature and the single virtualization entitlement
before recording the launcher and init digests in the trial command.
Trust the local toolchain, Stackfork source and resulting command. Keep
the build directory private. A failed build can leave partial files there.

Expect `verified guest boot files` followed by the recorded address.
The command checks the three files next to itself and the kernel and
modules in the supplied directory. The API must match the guest's own
binary pin. An ordinary build without the embedded digests refuses
`-boot-inputs`. The check never executes these files. It cannot guarantee
they stay unchanged or that this Mac will boot the VM.

### Run a diskless probe

Use the same disposable checkout, private state, inputs and local build
as above. Keep other writers out of the checkout and state directory.
Leave the prepared service port free. Run this in Bash on the Mac.

Use the normal CLI with the helper digest you recorded at build time.
The helper runs on your Mac. Keep the digest separate from the bundle
and the disposable project. Never use a value supplied by the project
or recompute it from a bundle you no longer trust. Keep the bundle
outside the checkout and state directory. The build script creates a
private directory and four files owned by you, all with mode 0700.

Stackfork checks the prepared input and makes a private copy of the
four files. It verifies the helper's SHA-256 and Go build information
before running that copy with an empty environment. The helper checks
its boot files, reserves the prepared port and checks the allocation
again. An occupied port can receive an empty TCP connection. Keep
other writers out of the trial until the command exits.

```bash
set -o pipefail
stackfork doctor --guest-probe "$root" "$state" "$bundle" "$pin" "$inputs" |
  while IFS= read -r line; do
    case "$line" in
      http://127.0.0.1:*) /usr/bin/curl -q --noproxy '*' -fsS "$line" || exit 1; echo ;;
      stopped) echo stopped ;;
      *) exit 1 ;;
    esac
  done
```

You can still invoke the same probe directly with
`"$bundle/stackfork-guest" probe -boot-inputs "$inputs" "$root" "$state"`.
The command starts a private VM and prints two one-use loopback URLs
after the guest authenticates and checks the API. Fetch both immediately.
The window lasts up to eight seconds and ends at most eleven seconds
after launch to leave time for shutdown. Each response should be `api:` followed by the last path
component. Expect `stopped` and exit 0 after both replies, guest shutdown
and port release. A missing reply, cancellation or occupied port fails
the probe. A recent connection can delay exclusive port reuse on macOS.
The command never selects another port.

The journal under `guest-probe` in the prepared project directory is
private to the trial. Another invocation requires a recorded stop.
Losing the launcher or putting the Mac to sleep interrupts the trial.
After an interruption, check that the launcher has exited and discard
the disposable trial before starting fresh. A forced exit may leave a
private `/private/tmp/sf-guest-*` directory with boot material or a
`/private/tmp/sf-probe-*` directory with a copy of the local build. Remove
only the directory that belongs to that trial.

This is a bounded check of the pinned API. The VM has no persistent
volume. It does not sleep on idle or retry a launch. The standard CLI
continues to use Docker.

### Keep one value across idle shutdown

Use a fresh disposable preparation as above. Give the trusted build
script an absolute path to the local `mke2fs` from the disk test.
It formats a new 32 MiB file in the private build directory and pins its
digest in the command. The command never runs the formatter. It copies
the checked image once into `guest-cycle` under the prepared project
directory. Keep the state on the same filesystem as `/private/tmp`.
The command refuses an existing trial directory, even an empty one.

Run this in Bash on the Mac with a new bundle directory. The two
initial requests and the wake request each use a fresh URL. The PUT
saves the random last path component as the entire application value.

```bash
set -eo pipefail
scripts/build-guest-trial.sh "$bundle" "$STACKFORK_VM_MKE2FS"
"$bundle/stackfork-guest" cycle -boot-inputs "$inputs" "$root" "$state" |
  {
    read -r write
    read -r readback
    /usr/bin/curl -q --noproxy '*' -fsS -X PUT "$write"
    echo
    /usr/bin/curl -q --noproxy '*' -fsS "$readback"
    echo
    read -r wake
    /usr/bin/curl -q --noproxy '*' -fsS "$wake"
    echo
    read -r result
    test "$result" = stopped
  }
```

Send both initial requests within the probe window. The second reply
checks the live API. After both replies and a second of inactivity the
owner shuts down the VM, keeps the listener and prints the wake URL.
Use it within 12 seconds. Only that GET can start a new VM. Its reply
must be `api:<wake token>:<saved PUT token>`. The guest checks the
project and previous generation before starting the API, closes the
write pipe and checks the saved file's identity and timestamps at exit.

The wake updates the disk's generation marker. The application value
itself stays unchanged.

The owner stops after that read. The private disk and journal stay in
the disposable state directory. Use a new preparation to repeat the
trial. This command cannot recover a lost supervisor or import a Docker
volume. It does not change the normal CLI's idle policy.

### Read across two idle shutdowns

Use the same new checkout and disk build as `cycle`. Run `repeat` to
keep one foreground owner and one loopback port through three VM boots.
The command prints five one-use URLs in order. Send the first request
as a PUT and the other four as GETs.

```bash
set -eo pipefail
"$bundle/stackfork-guest" repeat -boot-inputs "$inputs" "$root" "$state" |
  {
    for method in PUT GET GET GET GET; do
      read -r url
      /usr/bin/curl -q --noproxy '*' -fsS -X "$method" "$url"
      echo
    done
    read -r result
    test "$result" = stopped
  }
```

The first two requests work as in `cycle`. The third request wakes the
API. After that reply the owner prints the fourth URL for a warm read
from the same running API. Fetch it within the eight-second read window.
After both reads and another second of inactivity the VM shuts down.
The fifth URL wakes the API once more. Use each wake URL within 12
seconds. All three reads after the initial shutdown return their own
token and the original saved value. Neither wake can write the value.

The whole trial has a 70-second limit. The owner stops after the last
read. Interrupting the command while it waits for a read also saves a
stop and exits with an error. This bounded trial uses a new disposable
disk. It cannot reopen a previous trial or run an arbitrary service.

#### Allow an unused warm URL to expire

Use `repeat -auto-idle` when the client may stop reading after the
first wake. The fourth URL is optional. After one second without a
claim on that URL the owner expires it and shuts the VM down. If the
GET wins the race, the owner waits for its reply and starts a new
quiet second. An admitted request that fails ends the trial.

In either case use the fifth URL for the next wake. An expired URL
cannot wake the VM. Without `-auto-idle` the fourth request is required
and a missed read window stops the trial with an error.

To skip the warm read through the ordinary CLI, use a fresh preparation
and a new private bundle directory outside the checkout and state.
The CLI runs the same local helper as the diskless probe. Build it
from trusted source with the formatter this time. Keep the digest
separate from the bundle. Never use a digest supplied by the project.

The CLI stages a private copy of the 32 MiB template alongside the
verified helper. The helper checks the template digest before creating
the trial disk. Allow space for both copies in addition to the bundle.
Keep the state on the same filesystem as `/private/tmp`. Run this in Bash.

```bash
set -eo pipefail
scripts/build-guest-trial.sh "$bundle" "$STACKFORK_VM_MKE2FS"
pin=$(/usr/bin/shasum -a 256 < "$bundle/stackfork-guest")
pin=${pin%% *}
stackfork doctor --guest-idle "$root" "$state" "$bundle" "$pin" "$inputs" |
  {
    for method in PUT GET GET; do
      read -r url
      /usr/bin/curl -q --noproxy '*' -fsS -X "$method" "$url"
      echo
    done
    read -r unused
    read -r wake
    /usr/bin/curl -q --noproxy '*' -fsS "$wake"
    echo
    read -r result
    test "$result" = stopped
  }
```

Expect the original PUT value at the end of both wake replies. The
command exits after the second wake. It leaves the disk and journal
in `guest-cycle` under this disposable preparation. A new run needs a
fresh preparation. This command has no recovery option and cannot
change how Docker environments sleep or wake. To use one address for both wakes,
[add `--read-url`](#keep-one-read-url-in-the-idle-trial).

Read stdout and stderr separately until the command exits. If a full pipe blocks
a line for up to three seconds, the helper
[ends the trial](#if-the-idle-trial-cannot-print-a-line) with an error.

#### If the idle trial cannot print a line

This applies to `--guest-idle`, with or without `--read-url`, and to
`--guest-recoverable --read-url`. It also applies to the standalone
`repeat -auto-idle`, unless you add `-recoverable` without `-read-url`. The helper
limits how long it waits for stdout:

- The first two URLs, for the PUT and the confirmation GET, share three seconds.
  The time starts when the helper begins to write the first one. A slow first URL
  leaves less time for the second, because the VM is already running.
- Each later URL, event or receipt has its own three seconds.
- The final `stopped` also has its own three seconds. They start after the
  cleanup, even if the 70 seconds of the trial are over.
- With [`--checkpoint-after`](#keep-a-checkpoint-in-the-idle-trial), the final
  `checkpoint` line has the same limit in place of `stopped`.

The end of the 70-second trial or a signal can end the wait for a URL, an event or
a receipt earlier. The time of the trial does not limit the wait for `stopped`. A
signal during that wait can end the helper at once. The wait for the `checkpoint`
line is different: a signal does not end it, and a closed pipe gives exit status 1.

If the final `checkpoint` line fails, the checkpoint stays on disk
[without its receipt](#keep-a-checkpoint-in-the-idle-trial). If another line times
out or its write returns an error, the helper ends the trial. It withdraws an
issued receipt, saves a stop, shuts down a running VM, closes the port and releases
the journal lock. A storage or shutdown error can still prevent a clean stop.

In both cases the helper then exits with status 1 and prints nothing more, not even
a reason on stderr. The disk stays in the state directory, but no command can
continue the trial.

The CLI discards the stderr of the helper. For every failure of the trial it
prints only `guest API idle trial failed` on its own stderr. With
`--checkpoint-after` the message also gives
[the next steps](#keep-a-checkpoint-in-the-idle-trial).

A missing `stopped` alone does not tell you what happened:

- If the helper got as far as writing `stopped`, the last read is complete, the
  stop is saved and the port is closed. The helper exits with status 1 after a
  timeout or a returned write error. If the reader has closed the pipe, SIGPIPE
  can end the helper instead.
- The line is also missing if you did not send the last read in time, if the
  helper was lost or if it could not save the stop. The stop is then not
  confirmed, and the helper or the launcher can still be running.

You cannot tell these cases apart from the output. Always check the processes
before you remove files.

Know the limits:

- The limits cover only the wait for stdout. They do not cover the copy of the
  build, a boot, a read or the shutdown after a failed write.
- The message of the CLI on stderr has no time limit. Read stderr separately
  until the command exits. With `2>&1` into a full pipe that nobody reads, the
  CLI can wait forever.
- A line can still arrive late if something reads the pipe before the helper
  exits. A late URL can work until the helper closes its listener. Keep it
  private and do not use it, even after a timeout. A receipt that arrives late
  does not work once the helper has withdrawn it. Require `stopped` and exit
  status zero together before you count the trial as complete.
- The helper does not change the flags of an inherited pipe and never repeats a
  line.
- The limits are in the helper. The CLI also accepts an older bundle, which can
  wait until the CLI kills it. Build the bundle from the same revision.
- `--guest-recoverable` without `--read-url`, `--guest-handoff`, `--guest-probe`
  and the other standalone trials have no such limits for their lines. `recover`
  and `resume` have [their own](#if-a-recovery-url-is-not-printed).

After a failure, [clean up the trial](#clean-up-a-failed-read-url-trial). The same
steps apply without `--read-url`. Then fix the reader and use a fresh
preparation.

To go back to the earlier behavior, revert the change and build the bundle and
its digest again. The saved files have the same format, so there is nothing to
convert.

#### Check both idle wakes without Docker

`TestStandaloneIdleCLI` runs the sequence above once with the ordinary CLI,
from a new checkout to the final stop. It is opt-in and needs no Docker client
or daemon. Run it alone with the command below, or use the
[project check](#check-the-cli-trials-together) for all CLI trials. The build
tags are the ones of the live handoff, but the test does not need
`STACKFORK_LIVE` or a socket.

It has the same prerequisites as the
[build status cycle](#run-the-whole-cycle-without-docker). Export
`STACKFORK_VM_INPUTS` and `STACKFORK_VM_MKE2FS` as absolute paths and run this
command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandaloneIdleCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test creates a temporary checkout, the ordinary CLI and a matching API
bundle from this source tree. The builds and Git have the same isolation as in
the build status cycle. The test then does each step once:

1. Commit the pinned [Compose file](../composeplan/testdata/compose.yaml) on
   `main`.
2. Run `--guest-prepare` and `--guest-check`. Require one new private state
   directory for this project and the exact port in the check.
3. Start `--guest-idle` and read the first two URLs. The journal must be ready
   at generation 2. A GET on the write URL must get a 404. Then send the only
   valid PUT and read the second URL.
4. Send nothing and wait for the wake URL, which must take at least a second.
   The journal must be asleep at generation 2, and no boot may have a link to
   the disk. A PUT on the wake URL and a GET on each earlier URL must get a 404
   and leave the disk and the journal unchanged.
5. Send one GET to the wake URL. The reply must end with the value from step 3.
6. Do not visit the warm URL. Repeat the checks of step 4 on the last URL, now
   at generation 3 and with the same disk file. The expired warm URL must also
   get a 404.
7. Send one GET to the last URL. The reply must end with the same value.
8. Require `stopped` as the last output, exit status zero and no listener on
   the port. The journal must be unlocked and stopped at generation 4.

The checkout and the prepared files must stay the same from step 2 to the end.

Before step 2, the test runs three shorter trials with a full stdout pipe that
nobody reads. Each has its own preparation of the same checkout and sends its own
PUT, if it gets that far. The pipe is full at the first URL, at the wake URL or
at the last line. For each one, the test requires that:

1. The journal or a reply shows that the helper got as far as that line.
2. The helper waits for its output and then gives up. The journal must be stopped
   at generation 2, 3 or 4, in that order.
3. The CLI exits with status 1 and prints only its usual failure.
4. The port is closed, the journal is unlocked and no boot has a link to the disk.
5. The pipe got nothing from the helper.

If a helper does not give up in time, the test first empties the pipe and then
interrupts the CLI, so that the guest can stop. Only then does the case fail. It
removes its state only after it has confirmed the stop.

Expect `--- PASS: TestStandaloneIdleCLI` and a pass for each `full_pipe_at_*`
case. The `-v` output has a fixed line for each finished part. It never shows a
URL, the value or the state directory.

Know the limits:

- The helper has 70 seconds for the whole idle trial. The test interrupts a CLI
  that still runs after 90 seconds and kills it 15 seconds later. It never kills
  the CLI of a full pipe case. If that CLI does not stop, the test keeps the
  state.
- The full pipe cases do not cover a closed pipe or a write that fails at once.
  They also do not cover a slow first URL before a blocked second one.
  `TestIdleOutputDeadlines` below does.
- No trial repeats a CLI command, a write or an accepted read. If the test
  fails, find the cause before you run it again. Each run uses a new checkout
  and state directory.
- A pass covers only the pinned API and a CLI that stays in the foreground. It
  does not cover a Docker handoff or your own project.
  [Another test](#check-the-recovery-without-docker) covers recovery.
  `stackfork up` still uses Docker.

The test removes its temporary files. It removes the state directory only if it
is still the one that it created and matches the checkout. The directory must
also hold exactly the expected files:

- If the idle trial did not start, only the prepared manifest and snapshot.
  A `guest-cycle` directory is unexpected here. This rule also applies if
  `--guest-prepare` failed before it printed the directory.
- If the test confirmed the stop in step 8, the same two files and `guest-cycle`
  with only the journal record and the disk.

In all other cases, such as a trial without a confirmed stop, the test fails
with a message that starts with `kept`. A guest could still use the disk, or the
files could be evidence. The test removes the expected files one by one, so an
unexpected file that appears during the removal also stays. The message
`found no guest state` means that the test could not find the directory. This is
normal if `--guest-prepare` failed and removed it, but an unreadable directory
gives the same message.

No message shows the path. The temporary checkout is gone, so the CLI cannot use
a kept directory again.

Two messages come from code that this test shares with the build status cycle:

- `status trial build failed` after `cannot build the API bundle` is about the
  API bundle. No guest has started at that point.
- `killed a CLI that did not stop` names `sf-status-*` and `sf-read-*`. This test
  creates neither. Look for the directories in step 2 below. Others with those
  two names belong to other runs or, in the project check, to the build status
  cycle.

If the test keeps the state, finds none, is killed or reaches its 15 minutes:

1. Check that the CLI, the helper and the launcher have exited.
2. Look in `/private/tmp` for `sf-guest-state-*`, `sf-guest-*` and `sf-probe-*`
   directories. After a killed test, the temporary checkout and builds are in a
   `TestStandaloneIdleCLI*` directory. Look in `$GOTMPDIR` if the test had that
   variable, otherwise in `$TMPDIR`, or in `/tmp` without either.
3. Remove only the directories that you know are from this run, when you no
   longer need them as evidence. A matching name alone does not show that.

To check only these cleanup rules, run this command on Apple silicon. It uses
synthetic files in temporary directories. It needs no guest inputs, builds no CLI
and starts no VM or Docker client. It does not stop a real guest or search
`/private/tmp`.

```sh
go test -race -count=1 -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandaloneIdleCleanup$' ./internal/engine/apple
```

There is nothing else to roll back. The tests install nothing and change no
other checkout or Stackfork state.

To check only the time limits of the lines, run this command on Apple silicon. It
uses a fake clock and a slow writer in place of the pipe. It needs no guest
inputs and starts no VM, helper or Docker client. The standalone check does not
run it.

```sh
go test -race -count=1 -tags enginevm \
  -v -run '^TestIdleOutputDeadlines$' ./cmd/stackfork-guest
```

Expect `--- PASS: TestIdleOutputDeadlines` and a pass for each of its four cases.
One case delays the first URL for 2.8 seconds and blocks the second. The helper
must give up 200 milliseconds later. Another case checks that each later line has
its own three seconds.

#### Keep one read URL in the idle trial

Add `--read-url` to read the sample on the same private loopback URL after both
shutdowns. This needs no handoff record, standard input or Docker.

You need the same trusted disk build, digest and fresh preparation as the
[idle trial](#allow-an-unused-warm-url-to-expire). Build the CLI and the bundle
from the same revision. An older bundle refuses the option before it uses the
preparation.

Put the option directly after `--guest-idle`. Only
[`--checkpoint-after N`](#keep-a-checkpoint-in-the-idle-trial) can follow it. The
standalone equivalent is `repeat -auto-idle -read-url`. For a receipt at the second
shutdown, use
[`--guest-recoverable --read-url`](#keep-one-read-url-with-a-recovery-receipt).
Run this in Bash.

```bash
set -eo pipefail
stackfork doctor --guest-idle --read-url "$root" "$state" "$bundle" "$pin" "$inputs" |
  {
    for method in PUT GET; do
      read -r url
      /usr/bin/curl -q --noproxy '*' -fsS -X "$method" "$url"
      echo
    done
    read -r shared
    /usr/bin/curl -q --noproxy '*' -fsS -H 'Stackfork-Read: first' "$shared"
    echo
    for event in warm sleeping; do
      read -r result
      test "$result" = "$event"
    done
    /usr/bin/curl -q --noproxy '*' -fsS -H 'Stackfork-Read: final' "$shared"
    echo
    read -r result
    test "$result" = stopped
  }
```

The command prints these lines in order:

1. A one-use URL for the PUT and another for the confirmation GET. The trial
   saves the token of the PUT URL as its value.
2. The shared URL, after the first shutdown. This is the only line with that URL.
3. `warm`, after the first wake. One more read is available, but you can skip it.
4. `sleeping`, after the second shutdown. The last read is available.
5. `stopped`, after the last read. The helper has then closed the URL.

The trial is complete only if `stopped` is the last line and the command exits
with status zero. The example checks both. After any other ending,
[clean up the failed trial](#clean-up-a-failed-read-url-trial).

Each reply on the shared URL is `api:<challenge>:<value>`, with a new challenge
and the value of the PUT. The [turn labels, HEAD and refusals](#keep-one-read-url-across-two-idle-shutdowns)
are the ones of the handoff. HEAD never wakes the VM. Send `Stackfork-Read` on
each GET, so that a late request for `warm` gets a 409 and cannot use the last
wake. [Extra reads](#request-more-reads-before-shutdown) and
[renewed sessions](#renew-a-session-after-shutdown) follow the same rules as in
the handoff, but must fit in the time limit below. A renewed session can print
`warm` and `sleeping` again.

Know the limits:

- Send the PUT and the confirmation GET as soon as their URLs appear. You have up
  to eight seconds for both, and less if the VM starts slowly.
- The VM sleeps after one second without an accepted read. HEAD does not extend
  this time.
- Use the first and the last read within 12 seconds of their offer. A missed
  offer ends the trial with an error.
- The helper has 70 seconds for the whole trial. The CLI interrupts it after 80.
- Read stdout and stderr separately until the command exits. If a full pipe
  blocks a line for up to three seconds, the helper
  [ends the trial](#if-the-idle-trial-cannot-print-a-line). The first two URLs
  share that time.
- The URL is private but not encrypted or stored. Keep it out of logs. Any local
  process that knows it can take a read. It works until the helper closes its
  listener, which can be after the CLI has exited.
- A busy port, a changed checkout or an interruption also ends the trial. The
  CLI then prints only `guest API idle trial failed`. With `--checkpoint-after`
  it adds [the next steps](#keep-a-checkpoint-in-the-idle-trial).
- Without `--checkpoint-after` there is no receipt or checkpoint. If you lose the
  command, you cannot recover the trial, but the helper can still be running.
- This runs only the pinned API sample from a source tree that you trust. It does
  not isolate an untrusted project or replace Docker. `stackfork up` still uses
  Docker.

To go back to one-use URLs, make a fresh preparation and leave out `--read-url`.
You cannot use the same preparation for two trials. After `stopped` and exit
status zero, remove the old state directory when you no longer need it.

#### Clean up a failed read URL trial

Follow these steps if the command did not print `stopped`, exited with another
status, or was lost or killed. If it printed a complete `checkpoint` line,
[verify that receipt](#keep-a-checkpoint-in-the-idle-trial) first. The helper owns
the listener and the disk, and it can outlive the CLI. Until it exits, a request to
one of its URLs can still wake the VM and change the disk. This includes a URL that
arrived late.

1. Keep every URL of the trial private and send no more requests.
2. Check that the CLI, the helper (`stackfork-guest`) and the launcher
   (`launcher`) of this trial have exited. A closed port alone does not show
   that. If the helper still runs, wait for it. Its time limit normally ends it.
   A helper from an older build can also wait for a full pipe. Read or close that
   pipe first.
3. Remove the state directory of this trial when you no longer need it as
   evidence. Then look in `/private/tmp` for a `sf-probe-*` directory with the
   copy of the build and a `sf-guest-*` directory with boot files. Remove only
   those that you know are from this trial. A matching name alone does not show
   that.

Then make a fresh preparation for the next trial.

#### Check the shared read URL without Docker

`TestStandaloneIdleReadURLCLI` runs that sequence once with the ordinary CLI. It
is opt-in and needs no Docker client or daemon. It has the same prerequisites,
builds and isolation as the [idle trial](#check-both-idle-wakes-without-docker).
Run it with the [project check](#check-the-cli-trials-together), or alone from
the repository root:

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandaloneIdleReadURLCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test does each step once:

1. Prepare and check a disposable state directory with the CLI, as in the idle
   trial. The new helper must refuse `-read-url` without `-auto-idle`, also when
   `-recoverable` is present, and on `cycle`. It must also refuse
   `-checkpoint-after` together with `-recoverable`. No refusal may create a journal.
2. Start `--guest-idle --read-url`. Send the only valid PUT and the confirmation
   GET. Then wait for the shared URL.
3. Require a journal asleep at generation 2 and a detached disk. The two earlier
   URLs must get a 404. HEAD must offer `first`. HEAD, invalid requests and a GET
   for another turn must leave the disk and the journal unchanged.
4. Send one GET for `first`. The reply must have a new challenge and the value of
   the PUT.
5. Require the `warm` offer, but do not use it. Wait for `sleeping`, which must
   take at least a second.
6. Repeat the checks of step 3 at generation 3, with the same disk file. HEAD
   must now offer `final`. A late GET for `warm` must get a 409.
7. Send one GET for `final` on the same URL. The reply must have another new
   challenge and the same value.
8. Require `stopped` as the last output, exit status zero and no listener on the
   port. The journal must be unlocked and stopped at generation 4.

Before step 1, the test runs three trials with a full stdout pipe, like the
[idle trial](#check-both-idle-wakes-without-docker). Here the pipe is full at the
first URL, at `warm` with a running VM or at the last line. The other checks are
the same. No case fills the pipe at the shared URL or at `sleeping`.

Expect `--- PASS: TestStandaloneIdleReadURLCLI` and a pass for each
`full_pipe_at_*` case. The `-v` output never shows a URL, the value or the state
directory.

The test does not use the warm read, extra reads or a renewed session. The
[prepared checkouts](#prepared-checkouts) cover them for the handoff. The time
limits and the [cleanup rules](#check-both-idle-wakes-without-docker) are the
ones of the idle trial. If the test keeps the state or is killed, follow the
numbered cleanup steps there. The temporary directory of this test is
`TestStandaloneIdleReadURLCLI*`.

#### Keep a checkpoint in the idle trial

Add `--checkpoint-after N` to end the command on purpose and read the sample once
more later. The helper exits after `N` renewed sessions and leaves the detached
disk and a one-use receipt. This needs no handoff record, standard input or
Docker.

You need a fresh preparation and the same trusted disk build and digest as the
[idle trial with one read URL](#keep-one-read-url-in-the-idle-trial). Build the
CLI and the bundle from the same revision. An older bundle refuses the option
before it uses the preparation.

Put the option directly after `--guest-idle --read-url`. `N` is a whole number
from 2 to 4294967295. The command refuses a second count and `--recoverable`.
`--guest-recoverable` does not take the option. The standalone equivalent is
`repeat -auto-idle -read-url -checkpoint-after N`.

Only [renewed sessions](#renew-a-session-after-shutdown) count, starting with the
first wake. Send `Prefer: stackfork-reads-v2` on the first read of each session,
and require the same value in `Preference-Applied`. Extra reads in a session do
not count. No request can change `N`.

Set `receipt_file` to a path in a private directory outside the checkout and the
state directory. The file must not exist yet. Write the path down outside this
shell too. Keep shell tracing off and run this in Bash. The outer parentheses
keep your shell and its variables if a step fails.

```bash
(
  set -eo pipefail
  test ! -e "$receipt_file"
  stackfork doctor --guest-idle --read-url --checkpoint-after 2 \
    "$root" "$state" "$bundle" "$pin" "$inputs" |
    {
      for method in PUT GET; do
        read -r url
        /usr/bin/curl -q --noproxy '*' -fsS -X "$method" "$url"
        echo
      done
      read -r shared
      for turn in first next-4; do
        reply=$(/usr/bin/curl -q --noproxy '*' -fsS -i -H "Stackfork-Read: $turn" \
          -H 'Prefer: stackfork-reads-v2' "$shared")
        case "$reply" in
          *'Preference-Applied: stackfork-reads-v2'*) ;;
          *) exit 1 ;;
        esac
        printf 'api:%s\n' "${reply##*api:}"
        read -r result code
        if test "$result" = warm; then read -r result code; fi
        if test "$turn" = first; then test "$result" = sleeping; fi
      done
      test "$result" = checkpoint
      (umask 077 && set -C && printf '%s\n' "$code" >"$receipt_file") || exit 1
      if read -r extra || test -n "$extra"; then exit 1; fi
    }
)
```

Check the exit status of the whole block. It is zero only if every step
succeeded, nothing followed the receipt and the command itself exited with zero.
Each read prints `api:<challenge>:<value>`. The value is the token of the PUT
URL, which the first reply also shows. Note it privately for the last read.

The command prints these lines in order:

1. The PUT URL, the confirmation GET URL and the shared URL, as without the
   option.
2. `warm` and `sleeping` for each session before the last one. `warm` can be
   absent if the owner has no time for an extra read.
3. `warm` for the last session, with the same exception.
4. `checkpoint`, a space and 64 lowercase hex characters. This is always the last
   line. The helper prints it only after it has closed the port, detached the
   disk and released the journal. There is no `stopped`.

To use the checkpoint later:

1. Keep the checkout, the state directory and the bundle unchanged. Keep Docker
   down for this sample.
2. Read the saved code into `checkpoint`. In a new shell, first set
   `receipt_file` and the other private variables again.

   ```bash
   IFS= read -r checkpoint <"$receipt_file" && test "${#checkpoint}" -eq 64
   ```

   If this fails, the file holds no complete code. Do not guess the rest.
3. [Verify the checkpoint](#check-an-unused-checkpoint). Expect only
   `checkpoint verified` and exit status zero. This does not spend the receipt.
4. Run the `resume` command from
   [step 3 of the handoff checkpoint](#keep-a-checkpoint-for-one-later-read). It
   prints a new URL for one GET. Keep the `curl` options of that example. The
   shared URL gets a 404 from the new helper.
5. Require the original value, then `stopped` and exit status zero. The receipt
   no longer works.

If you do not want the last read,
[cancel the checkpoint](#cancel-a-checkpoint-before-returning-to-docker) in place of
step 4. Cancel or resume before you prepare Docker for this checkout.
Then delete the receipt file and remove the old state directory when you no longer
need them.

The trial can also end without a checkpoint:

- If you finish early with `Prefer: stackfork-finish-v2`, or read without a
  renewal, the last line is `stopped`. This is a normal stop with exit status
  zero, so always check the last line.
- The helper still has 70 seconds for the whole trial, and the CLI interrupts it
  after 80. It starts no new session with less than 32 seconds left. It then
  prints `stopped`. A high `N` therefore never gets a checkpoint. Start with 2.
- A missed offer, an interrupt or another failure before the checkpoint saves a
  stop, if storage allows it. The command fails, and nothing can continue the
  trial.

Once the checkpoint is saved, an interrupt can no longer withdraw it. The helper
still tries to print the receipt for up to three seconds. The CLI then exits with
status 1, even if the receipt came out.

If the trial fails on Apple silicon after the CLI has validated the arguments, it
prints this on stderr, as one line:

```text
stackfork: guest API idle trial failed. Do not repeat its requests. Wait for any
helper and launcher to exit. If you have a complete checkpoint line, send only
its code on stdin to doctor --guest-checkpoint verify. Without that line, the
trial cannot be resumed
```

The text is the same if the CLI refuses the prepared files before it starts the
helper. It does not say whether a checkpoint exists. Invalid arguments still print
the usage or `invalid guest trial SHA-256`. After a trial failure:

- If you have a complete `checkpoint` line, wait until the helper and the launcher
  have exited. Then verify the code. If this succeeds, you can resume or cancel.
- If you have no complete line, the helper may have saved a checkpoint that it
  could not print. No command can show the receipt again or use that disk without
  it. Do not repeat a request or edit the files. Follow the
  [cleanup steps](#clean-up-a-failed-read-url-trial). They also apply here.

Know the limits:

- The URLs, the replies and the receipt are sensitive. Keep all of them out of
  logs. The command prints none of them on stderr.
- Read stdout and stderr separately until the command exits. The receipt has its
  own [three seconds](#if-the-idle-trial-cannot-print-a-line).
- The receipt works once, on the same Mac, with the same build, checkout and
  state. It does not cover a power loss or a remount.
- The sample stays on the guest disk. Nothing copies it to a Docker volume.
- An immediate resume can still [wait for the port](#when-a-resume-waits-for-the-port).
- This runs only the pinned API sample from a source tree that you trust.
  `stackfork up` still uses Docker.

To stop using checkpoints, first resume or cancel each one that you still have,
with the build that made it. Then make a fresh preparation and leave out
`--checkpoint-after`. To remove the option itself, do the same, revert the change
and build the CLI, the bundle and its digest again. The saved files have the same
format as a handoff checkpoint, so there is nothing to convert.

#### Check the idle checkpoint without Docker

`TestStandaloneCheckpointCLI` runs that sequence once with the ordinary CLI. It is
opt-in and needs no Docker client or daemon. It has the same prerequisites, builds
and isolation as the [idle trial](#check-both-idle-wakes-without-docker). Run it
with the [project check](#check-the-cli-trials-together), or alone from the
repository root:

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandaloneCheckpointCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test does each step once:

1. Prepare and check a disposable state directory with the CLI, as in the idle
   trial. The new helper must refuse `-checkpoint-after` without `-auto-idle` or
   `-read-url`, with `-recoverable`, with a count of 1 or 4294967296, twice, and on
   `cycle`. No refusal may create a journal.
2. Start `--guest-idle --read-url --checkpoint-after 2`. Send the only valid PUT
   and the confirmation GET.
3. Renew the first session on the shared URL and let the guest sleep. Only one
   optional `warm` may come before `sleeping`. The journal must be asleep at
   generation 3. HEAD must offer `next-4`. Earlier turns must get a 409 and leave
   the disk unchanged. A GET for `next-4` without a choice must then get a 409 and
   leave that turn on offer.
4. Renew the second session on the same URL. Each reply must have a new challenge
   and the value of the PUT.
5. Require exit status zero and one `checkpoint` line at the end of the output.
   Only one optional `warm` may come before it, and nothing may follow it. The
   port must be closed, the journal unlocked and asleep at generation 4, and the
   same disk file detached.
6. Send a wrong code to `verify`, `resume` and `cancel`. All must refuse it. Then
   verify the correct code. None of these commands may change a file.
7. Resume with the correct code. Require a new URL on the same port, no proof on
   disk and an unchanged disk. The earlier URLs must get a 404. One GET to the new
   URL must return the value from step 2.
8. Require `stopped` as the last output, exit status zero, a closed port and a
   journal that is stopped at generation 5.
9. Send the used code to all three actions again. All must refuse it and change
   nothing.

Before the builds, `output_sequences` checks how the test reads the output. It
starts no VM. The session code of the helper runs on a fake clock, once with time
for an extra read and once without. This gives an output with `warm` and one
without. The test must accept both, take no byte of the next line and refuse
everything else. The case also checks on a real pipe that `warm` still fits when
the receipt does not.

Before step 1, the test runs five shorter trials, each with its own preparation
of the same checkout. In the first four the CLI must exit with status 1 and print
exactly [the failure message with the next steps](#keep-a-checkpoint-in-the-idle-trial)
on stderr:

- `interrupt before the checkpoint` interrupts the CLI while the guest sleeps
  between the two sessions. The CLI must fail and print nothing more. The helper
  must save a stop and leave no checkpoint.
- `interrupt after the checkpoint` waits until the helper has released the journal
  and then interrupts the CLI. After the test empties the pipe, the receipt must
  still come out, and the CLI must fail.
- `full pipe at the checkpoint` never empties the pipe. The CLI must fail in time
  without a receipt and change nothing in the saved checkpoint.
- `closed reader at the checkpoint` watches the journal lock from the reply to
  `next-4` until the helper releases it. It then waits for the port to close. The
  checkpoint must be complete while the CLI still runs. The test closes the only
  reader of the pipe. The CLI must fail with the same message and change nothing in
  the saved checkpoint. It must also exit less than three seconds after the test
  last saw the journal locked. The time limit of the receipt cannot cause such an
  exit, because it is also three seconds and starts later.
- `explicit finish at the checkpoint` sends `Prefer: stackfork-finish-v2` with
  `next-4`, where a renewal would save the checkpoint. The reply must confirm the
  finish, with a new challenge and the value of the PUT. The CLI must exit with
  status zero and print only `stopped` after that read. The journal must be stopped
  at generation 4 with new disk content, no proof and a closed port.

The last two trials end without a `checkpoint` line for different reasons. After the
finish, `stopped` and exit status zero mean that there is nothing to resume. After
the closed reader, the failed command leaves a complete checkpoint without its
receipt.

The trials `interrupt after`, `full pipe` and `closed reader` fill the stdout pipe
while the guest still sleeps before the second session. They leave room for `warm`,
but not for the receipt. At the end they verify their checkpoint with the CLI,
cancel it and require that all three actions then refuse the receipt. In the full
pipe and closed reader cases the test works out the code from the saved value. This
is only for the test. No command does it, so a real receipt that did not come out
is lost.

A sixth trial, `three sessions with warm reads`, also runs before step 1 on its own
preparation. It starts with `--checkpoint-after 3` and checks that extra reads do
not count as sessions:

1. Renew `first`, `next-4` and `next-5` on the shared URL. HEAD must offer each
   turn first, and each reply must confirm the renewal.
2. Take two extra reads in each session, such as `warm-3-1` and `warm-3-2`. HEAD
   must offer each one. Before each extra read, a GET for the turn before it must
   get a 409 and leave the offer available. All nine replies must have different
   challenges and the value of the PUT.
3. Require `warm` and `sleeping` after each of the first two sessions. The journal
   must be asleep at generations 3 and 4, with the same disk file detached and new
   content each time. Used turns must get a 409 and leave the disk unchanged. A GET
   for the next turn without a choice must then get a 409 and leave that turn on
   offer.
4. Require the receipt only after the third session, with the journal asleep at
   generation 5 and new disk content.
5. Verify the receipt without a change. Resume and read once as in steps 7 to 9.
   The journal must end stopped at generation 6, and all three actions must refuse
   the used code.

Expect `--- PASS: TestStandaloneCheckpointCLI` and a pass for `output_sequences`
and each of the six trials. Three of them have these log lines:

- Closed reader:
  `the CLI failed on a closed reader before its time limit and left the checkpoint unchanged`.
- Explicit finish:
  `the CLI confirmed an explicit finish with only a stop and kept no checkpoint`.
- Three sessions, at the end:
  `three renewed sessions with two warm reads each kept one checkpoint, and it resumed once`.

The `-v` output never shows a URL, the value, the receipt or the state directory.

Know the limits:

- Old connections can hold the port, so the URL of each of the two resumes can take
  up to two minutes. The test interrupts a resume that still runs after 170 seconds.
- A real VM usually prints `warm`. The trials with two sessions accept an output
  without it. The trial with three sessions requires the line after each of the
  first two. Before the receipt it accepts one `warm` or none.
  `output_sequences` always checks both forms.
- The line does not prove an extra read. In the trial with three sessions, all six
  extra reads must be on offer and succeed, with or without the last `warm`. Each
  offer lasts at most one second.
- The closed reader trial needs its timing evidence. It fails if the test never saw
  the journal locked. It also fails if the port or the CLI takes three seconds or
  more after the last time the test saw the lock. Either can happen on a very busy
  Mac. The test then cannot tell the closed reader from the time limit. Such a
  failure alone does not prove a fault in the CLI.
- After the reader closes, the test cannot look into the pipe. It relies on the
  missing room and the failed command. The CLI hides how the helper ended, so the
  test cannot tell an exit with status 1 from SIGPIPE.
- The test does not cover more than two extra reads in a session, more than three
  sessions, a reader that closes before the checkpoint is saved or a failure to save
  the checkpoint.
- The test never repeats a write, a resume or an accepted read. Find the cause of
  a failure before you run it again.

The [cleanup rules](#check-both-idle-wakes-without-docker) are the ones of the idle
trial. Once a trial has started, the test removes its state directory only after a
confirmed stop. After a resume or a cancellation it also requires the refusals of
the used code. Otherwise it keeps the directory. In that case, or if the test is
killed, follow the numbered cleanup steps there. The temporary directory of this
test is `TestStandaloneCheckpointCLI*`.

### Recover after losing the sleeping owner

To allow recovery through the ordinary CLI, use the trusted disk build
and separate digest from the idle trial above. Start a fresh preparation
with this command in place of `doctor --guest-idle`.

```bash
stackfork doctor --guest-recoverable "$root" "$state" "$bundle" "$pin" "$inputs"
```

The standalone equivalent is `repeat -auto-idle -recoverable`. Use the
same PUT, GET and GET as in the idle trial. Skip the optional fourth
URL. Before the fifth URL the command prints one extra line, `receipt`
followed by a space and 64 lowercase hex characters.
Read that line before reading the last URL. Keep the code separately
from the trial files. Use the fifth URL normally if the owner survives.

Recovery applies only if the foreground process died while waiting
for that last GET. Both VMs must already have exited cleanly. Keep the
same private, trusted checkout, state directory and bundle. If the old
process or a disk writer might still be running, stop here. A receipt
checks identity and accidental changes. It cannot protect against a
writer that can replace trusted state or roll back the whole directory.

The CLI starts a child process that owns the trial. Losing the CLI
alone does not mean the child has exited. An ordinary interrupt revokes
the receipt. Never force a stop to recover data.

With only the hex code in `$receipt`, run this in Bash. Keep shell tracing
off. The CLI passes standard input directly to the verified helper.
It does not need a blank disk to reopen this trial.

```bash
set -eo pipefail
printf '%s\n' "$receipt" |
  stackfork doctor --guest-recover "$root" "$state" "$bundle" "$pin" "$inputs" |
  {
    read -r wake
    /usr/bin/curl -q --noproxy '*' -fsS "$wake"
    echo
    read -r result
    test "$result" = stopped
    if read -r extra || test -n "$extra"; then exit 1; fi
  }
```

The last check fails if anything follows `stopped`. With `set -e`, a failure can
close this shell, so keep the receipt outside it too.

For the standalone equivalent, replace the `stackfork doctor` line with
`"$bundle/stackfork-guest" recover -boot-inputs "$inputs" "$root" "$state" |`.

Send the code and EOF within five seconds. The new owner requires the
saved sleep, the original preparation and the same detached disk. A live
owner, pending update or manual stop blocks recovery. Reclaiming the
original port can take up to 90 seconds while TCP connections expire.
A conflicting listener fails the command. An interruption or timeout
during port reclaim leaves the receipt available for another attempt.

On a controlled exit the original owner clears its proof even if the
journal directory refuses a new stop record. If the storage itself
fails or the volume was remounted, discard the disposable trial.

Recovery consumes the local proof before printing one fresh URL.
Only a GET on that URL within 12 seconds can boot the final VM. Expect
the new token and the original saved value. The application write is
never replayed. A second owner loss after consumption ends the trial.
If the command cannot print the URL within three seconds, it
[gives up the last read](#if-a-recovery-url-is-not-printed).
The whole command has a 140-second limit. This cannot recover a running
VM, an interrupted write or a host power failure.

#### Keep one read URL with a recovery receipt

Add `--read-url` to read the sample on one private loopback URL after both
shutdowns and still get a receipt at the second one. This needs no handoff
record, standard input or Docker.

You need a fresh preparation and the same trusted disk build and digest as above.
Build the CLI and the bundle from the same revision. An older bundle refuses the
option before it uses the preparation.

Put the option directly after `--guest-recoverable`. The command accepts no other
option. The standalone equivalent is `repeat -auto-idle -read-url -recoverable`,
which refuses `-read-url` without `-auto-idle`.

Set `receipt_file` to a path in a private directory outside the checkout and the
state directory. The file must not exist yet. Write the path down outside this
shell too, because you need it if you lose the shell. Keep shell tracing off and
run this in Bash. The outer parentheses keep your shell and its variables if a
step fails.

```bash
(
  set -eo pipefail
  test ! -e "$receipt_file"
  stackfork doctor --guest-recoverable --read-url "$root" "$state" "$bundle" "$pin" "$inputs" |
    {
      for method in PUT GET; do
        read -r url
        /usr/bin/curl -q --noproxy '*' -fsS -X "$method" "$url"
        echo
      done
      read -r shared
      /usr/bin/curl -q --noproxy '*' -fsS -H 'Stackfork-Read: first' "$shared"
      echo
      read -r result
      test "$result" = warm
      read -r result code
      test "$result" = receipt
      (umask 077 && set -C && printf '%s\n' "$code" >"$receipt_file")
      read -r result
      test "$result" = sleeping
      /usr/bin/curl -q --noproxy '*' -fsS -H 'Stackfork-Read: final' "$shared"
      echo
      read -r result
      test "$result" = stopped
      if read -r extra || test -n "$extra"; then exit 1; fi
    }
)
```

Check the exit status of the whole block. It is zero only if every step
succeeded, nothing followed `stopped` and the command itself exited with zero.

The command prints these lines in order:

1. A one-use URL for the PUT and another for the confirmation GET. The trial
   saves the token of the PUT URL as its value.
2. The shared URL, after the first shutdown. This is the only line with that URL.
3. `warm`, after the first wake. One more read is available, but you can skip it.
4. `receipt`, a space and 64 lowercase hex characters, after the second shutdown.
   Save the code before you read on. If the write fails, do not count on the
   file, even if it exists.
5. `sleeping`. The last read is available on the shared URL.
6. `stopped`, after the last read. The helper has then closed the URL, and the
   receipt no longer works.

The trial is complete only if `stopped` is the last line and the command exits
with status zero. The replies, turn labels and HEAD requests are the ones of
[the idle trial with one read URL](#keep-one-read-url-in-the-idle-trial), and so
are the time limits. The helper has 70 seconds for the whole trial, and the CLI
interrupts it after 80. [Extra reads](#request-more-reads-before-shutdown) also
work.

If the helper dies after it printed the receipt and before the last read wakes
the VM, recover the value once:

1. Send no more requests to the shared URL. Make sure that the helper and the
   launcher of this trial have exited. The death of the CLI does not show that.
2. Keep the checkout, the state directory and the bundle unchanged.
3. Read the saved code into `receipt`. The commands below use that variable, and
   the command above never sets it. In a new shell, first set `receipt_file` and
   the other private variables again. Keep shell tracing off.

   ```bash
   IFS= read -r receipt <"$receipt_file" && test "${#receipt}" -eq 64
   ```

   If this fails, the file holds no complete code. Do not guess the rest. You
   cannot recover this trial.
4. [Verify the receipt](#check-an-unused-recovery-receipt). This does not spend
   it. The file alone does not show that the receipt still works.
5. Run `--guest-recover` as in the
   [example above](#recover-after-losing-the-sleeping-owner). It prints a new URL
   for one GET. The shared URL gets a 404 from the new helper.
6. Require the original value, then `stopped` and exit status zero. Do not send
   the PUT or a failed GET again.

Know the limits:

- The two one-use URLs, the shared URL, the replies and the receipt are
  sensitive. Keep all of them out of logs. Any local process that knows the
  shared URL can take a read.
- Read stdout and stderr separately until the command exits. If a full pipe
  blocks a line for up to three seconds, the helper
  [ends the trial](#if-the-idle-trial-cannot-print-a-line) and withdraws the
  receipt. The first two URLs share that time. The receipt, `sleeping` and
  `stopped` each have their own. Without `--read-url`, `--guest-recoverable`
  still has no such limits.
- You cannot [renew a session](#renew-a-session-after-shutdown) or keep a
  checkpoint, before or after a recovery. A request for a renewal gets an ordinary
  read without `Preference-Applied`.
- A normal end, an interrupt or a missed offer withdraws the receipt. The
  receipt works once, and only for a helper that died while the VM was shut down.
- This runs only the pinned API sample from a source tree that you trust.
  `stackfork up` still uses Docker.

If the command failed and you cannot recover, follow the
[cleanup steps](#clean-up-a-failed-read-url-trial). Delete the receipt file when
you no longer need it.

To go back to one-use URLs, make a fresh preparation and leave out `--read-url`.
To remove the option itself, revert the change and build the CLI, the bundle and
its digest again. The saved files have the same format, so there is nothing to
convert.

### Check an unused recovery receipt

Recovery spends the receipt before it prints a URL. To check the receipt
first, run this in Bash with the same build, preparation and private variables.

```bash
printf '%s\n' "$receipt" |
  stackfork doctor --guest-recover verify "$root" "$state" "$bundle" "$pin" "$inputs"
```

Expect exit status zero and only `recovery receipt verified` on stdout.
The standalone equivalent is
`"$bundle/stackfork-guest" verify-recovery -boot-inputs "$inputs" "$root" "$state"`.
Build the CLI and the bundle from the same revision. An older bundle
refuses this check and does not start a recovery in its place.

The command holds the journal lock while it checks the boot files,
checkout, sleeping record, disk and receipt. It changes none of them and
the receipt stays unused. It never contacts the service port, needs no
blank disk and starts no VM. Send the code and EOF within five seconds.

A successful check applies only at that moment. It does not show that the
port is free or that the API will start. Another process can still use the
receipt or change the files. Recovery makes every check again.

If the check fails, the CLI prints `guest API recovery receipt not verified`
and no reason. The first owner or another command may hold the journal, the
files may have changed, or the receipt may be wrong, spent, cancelled or
revoked by a manual stop. A checkpoint code also fails here. Use
[`--guest-checkpoint verify`](#check-an-unused-checkpoint) for that one.
The message is the same when the check succeeds but its line
[cannot be printed](#if-a-receipt-confirmation-is-not-printed).

#### Check the recovery without Docker

`TestStandaloneRecoveryCLI` loses the owner of a sleeping guest once and reads
the saved value through the ordinary CLI. It is opt-in and needs no Docker
client or daemon. It has the same prerequisites, builds and isolation as the
[idle trial](#check-both-idle-wakes-without-docker). Run it with the
[project check](#check-the-cli-trials-together), or alone from the repository
root:

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandaloneRecoveryCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test does each step once:

1. Prepare and check a disposable state directory with the CLI, as in the idle
   trial.
2. Start the helper from the new bundle with `repeat -auto-idle -recoverable`
   and an empty environment. Send the only valid PUT and one GET. After the
   first sleep, the wake reply must end with the value of the PUT.
3. Do not visit the warm URL. Read the receipt and the last URL. The journal must
   be asleep at generation 3, and no boot may have a link to the disk.
4. Kill the sleeping helper and wait for its exit. The port must be closed and
   the journal unlocked. All saved files must stay the same.
5. Send a wrong code to `--guest-recover verify` and to `--guest-recover`. Both
   must refuse it. Then verify the correct code. None of the three commands may
   change a file.
6. Run `--guest-recover` with the correct code. Require a new URL on the same
   port, no proof on disk and an unchanged disk. The earlier URLs must get a 404.
   One GET to the new URL must return the value from step 2.
7. Require `stopped` as the last output, exit status zero, a closed port and a
   journal that is stopped at generation 4.
8. Send the used code to both commands again. Both must refuse it and change
   nothing.

Expect `--- PASS: TestStandaloneRecoveryCLI`. The `-v` output never shows a URL,
the value, the receipt or the state directory.

Know the limits:

- The test starts the first helper itself and kills only that process. This is
  not a crash of the CLI. If the CLI dies, its helper can stay alive.
- Old connections can hold the port, so the URL in step 6 can take up to two
  minutes. The test interrupts a recovery that still runs after 170 seconds.
- The test never repeats a write, a recovery or an accepted read. Find the cause
  of a failure before you run it again.
- A pass covers only the pinned API and a helper that dies while the guest
  sleeps. It does not cover a running VM, an interrupted write or a power
  failure. `stackfork up` still uses Docker.

The [cleanup rules](#check-both-idle-wakes-without-docker) are the ones of the
idle trial. After step 2 begins, the test removes the state directory only if it
confirms the stop in step 7 and both refusals in step 8. Otherwise it keeps the
directory. In that case, or if the test is killed, follow the numbered cleanup
steps there. The temporary directory of this test is
`TestStandaloneRecoveryCLI*`.

The message `left a process that did not stop` means that the helper or the CLI
ignored an interrupt. The test does not force it. Wait until it exits before you
remove anything.

#### Check the shared read URL and its receipt without Docker

`TestStandaloneRecoveryReadURLCLI` checks the
[shared URL with a receipt](#keep-one-read-url-with-a-recovery-receipt). It is
opt-in and needs no Docker client or daemon. It has the same prerequisites,
builds and isolation as the [idle trial](#check-both-idle-wakes-without-docker).
Run it with the [project check](#check-the-cli-trials-together), or alone from
the repository root:

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandaloneRecoveryReadURLCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

Two parts run first, without a guest. If one of them fails, no guest starts.

- `proof_cleanup` checks on synthetic files when the test may remove an empty
  proof. A missing, replaced, linked or full proof, an unexpected file, another
  preparation or a stop that is not confirmed must leave every file in place.
- `drain_before_signal` ends a case early. The cleanup must empty the pipe of the
  process before it interrupts it, so that a blocked helper can stop its guest.

The test then uses four preparations of one checkout, one after the other. Each
has its own PUT, and the test never repeats a write, a recovery or an accepted
read.

1. `full_pipe_at_receipt` fills the stdout pipe before the receipt. The test waits
   up to 12 seconds for the proof of its own value on disk. The helper must then
   give up the line, save a stop at generation 3 and empty its proof. The CLI
   must exit with status 1 and print only its usual failure.
2. `full_pipe_at_last_line` does the same before `stopped`, after the last read.
   The stop is at generation 4.
3. `normal_stop` runs `--guest-recoverable --read-url` to the end:
   - Both cold reads use the same URL and return the value of the PUT, each with a
     new challenge. The first one asks for a renewal and must get an ordinary read.
   - HEAD, invalid requests and a GET for another turn must leave each sleeping
     disk and the journal unchanged. Nobody takes the warm read.
   - The receipt must come after `warm` and before `sleeping`.
   - After `stopped` and exit status zero, verify and recover must both refuse the
     receipt and change nothing.
4. The last preparation starts the helper itself with
   `repeat -auto-idle -read-url -recoverable` and repeats these checks up to
   `sleeping`. The test then kills that helper. It continues with steps 4 to 8 of
   the [recovery trial](#check-the-recovery-without-docker). The recovery must
   print a new URL, and the shared URL must get a 404.

Expect `--- PASS: TestStandaloneRecoveryReadURLCLI` and a pass for each of the
five named parts. The `-v` output never shows a URL, the value, the receipt or
the state directory.

The limits, cleanup rules and messages are the ones of the recovery trial, with
one addition. A controlled stop leaves an empty `wake-proof` file in the journal
directory. The test removes that file only if all of this is true:

- It is the same file that held the proof of this value while the guest slept.
- It is now empty and private, belongs to you and has no other link.
- The stop is confirmed, and the state directory and its preparation are still
  the ones of this case.
- The directories hold exactly the expected files.

If one of the first three cases fails at any point after its guest has started,
the test keeps the state, even after a confirmed stop. The message is then also
`kept guest state without a confirmed stop`. Follow the numbered cleanup steps of
the [idle trial](#check-both-idle-wakes-without-docker).

The time that the test measures for a full pipe includes the end of the helper.
It is not an exact measurement of the three seconds. The 15 minutes cover the
builds and all cases. The limits of the single steps add up to more, so they do
not show that a slow run ends in time. If the run reaches the 15 minutes, no
cleanup runs.

The temporary directory of this test is `TestStandaloneRecoveryReadURLCLI*`.

### Cancel a recovery receipt before returning to Docker

After you lose the sleeping owner, you can give up the last guest read
and return to Docker. Cancel the unused receipt **before** you change the
preparation. Without a cancellation, restoring the exact guest preparation
can make the receipt work again.

The owner must have exited, as for
[recovery](#recover-after-losing-the-sleeping-owner). This command never
stops a process. Run it in Bash with the same build, preparation and
private variables.

```bash
printf '%s\n' "$receipt" |
  stackfork doctor --guest-recover cancel "$root" "$state" "$bundle" "$pin" "$inputs"
```

Expect exit status zero and only `recovery receipt cancelled` on stdout.
The standalone equivalent is
`"$bundle/stackfork-guest" cancel-recovery -boot-inputs "$inputs" "$root" "$state"`.
Build the CLI and the bundle from the same revision. An older bundle
refuses this command and does not start a recovery in its place.

The command holds the journal lock and makes the same checks as `verify`.
It then saves a permanent stop and removes the local proof. It keeps the
detached disk and the checkout. It never contacts the service port, so
another service can already use it. It needs no blank disk, starts no VM
and does not call Docker. Send the code and EOF within five seconds.

After a success, verify, recover and cancel all refuse the receipt, even
when the port is free. Start Docker yourself with its original volume.
Changes from the guest trial stay on the guest disk only.

If the command fails, the CLI prints
`guest API recovery cancellation not confirmed` and no reason.

- Before the stop is saved, a failure leaves the proof in place. The
  receipt may still work.
- After the stop is saved, a failure cannot make the receipt work again,
  even if the proof stays on disk.
- A missing line or a nonzero exit status does not tell you which one
  happened. A second `cancel` refuses a cancelled receipt with the same
  message.

You can run `verify` with the same receipt. If it succeeds, the receipt
is still unused and you can cancel again. If it fails, do not assume that
the receipt is cancelled. Keep the preparation unchanged until you know
that no owner is running. If you still cannot confirm the result, or after
a storage failure, discard the disposable trial.

You cannot undo a cancellation. Never restore an older copy of the trial
state, because that could make a cancelled receipt work again. An older
build of Stackfork also refuses the saved stop. A checkpoint code fails
here. Use [`--guest-checkpoint cancel`](#cancel-a-checkpoint-before-returning-to-docker)
for that one.

### If a receipt confirmation is not printed

This applies to `verify` and `cancel` for both kinds of receipt, through
the CLI or the standalone helper. The helper ends its work and releases the
journal lock before it prints the last line. If stdout is a full pipe, it
gives up on that line after three seconds. This limit is separate from the
140 seconds for the work. It covers only the confirmation, not a private code
or anything on stderr. A recovery URL has
[its own limit](#if-a-recovery-url-is-not-printed). The helper does not change
the flags of an inherited pipe.

If the write times out or returns an error, the helper exits with status 1 and
gives no reason. If the reader has closed the pipe, SIGPIPE can end the helper
instead, so do not expect status 1 from the standalone command. In both cases
the CLI tries to print its usual failure message on stderr. If stderr goes to
the same closed pipe, SIGPIPE can end the CLI too.

That message has no time limit. Read stderr separately from stdout while the
command runs. If you use `2>&1` with a full pipe that nobody reads, the helper
still gives up, but the CLI can wait forever to print its message. A refusal
from the standalone helper can wait in the same way.

The line can still arrive late if something reads the pipe just before the
helper exits. Require the exact line and exit status zero together.

- `verify` changes nothing. Make sure that something reads both outputs, then
  run it again.
- `cancel` may already have saved the stop. A missing line, an error or a
  signal does not tell you whether it did, and nothing undoes a saved stop.
  Run `verify` with the same receipt. If it succeeds, the receipt is still
  unused and you can cancel again. If it fails, do not assume either result.
  Keep the preparation unchanged until you know that no owner is running. If
  you still cannot confirm the result, discard the disposable trial.

### If a recovery URL is not printed

This applies to `--guest-recover` without an action and to
`--guest-checkpoint resume`, through the CLI or the standalone `recover` and
`resume`. Both spend the receipt before they print the URL. Start a reader for
stdout before you run them, and read stderr separately.

The helper gives the URL three seconds to reach stdout, and later gives
`stopped` another three seconds. Each limit covers one write, not the whole
command. The 140-second limit can end the wait for the URL earlier.

If the URL times out or its write returns an error, the helper gives up the
last read. It starts no VM and keeps the detached disk. It saves a stop,
closes the port, releases the journal lock and exits with status 1. The
receipt stays spent, and no command can make it work again.

The standalone helper then prints no reason, because stderr can be the same
full pipe. If it refuses an unspent receipt, it still prints
`guest probe failed`. The CLI prints the same failure message in both cases.
That message has no time limit, so with `2>&1` into a full pipe that nobody
reads the CLI can still wait forever.

The URL can still arrive late if something reads the pipe just before the
helper exits. That URL no longer works. Do not retry it or look for another
one.

If you did not get a URL and the command failed:

1. Make sure that no helper is running. Keep the preparation unchanged.
2. Run `verify` with the same receipt. Use the one for
   [recovery](#check-an-unused-recovery-receipt) or for a
   [checkpoint](#check-an-unused-checkpoint).
3. If it succeeds, the receipt is still unused. Fix the reader, then recover or
   resume again, or cancel.
4. If it fails, do not assume that the receipt is spent. If you cannot find
   another cause, discard the disposable trial.

If only `stopped` is missing, the helper has already ended the trial and
released the port. It exits with status 1 after a timeout or a returned write
error. If the reader has closed the pipe, SIGPIPE can end it instead. Do not
send the GET again. Require `stopped` and exit status zero together before you
count the trial as complete.

### Rehearse a lost launcher

Use the same fresh disposable checkout, disk build and three requests as
`cycle`. Replace the command name `cycle` with `rehearse-loss`. This
explicitly kills the first VM launcher that the command starts. It
takes no PID and refuses an existing trial directory.

After completing both initial replies, the owner sends SIGKILL to its
launcher and checks how it exited. It drains the route and retires the
boot before reserving one replacement on the same port. The replacement
checks the prior disk generation and serves only reads. Its one-use GET
URL appears after authenticated readiness. Use it within the eight-second
request window. Expect the fresh token and the original PUT value in the
reply, followed by `stopped`. The application write is never repeated.

This exercises an explicit replacement after a confirmed write. The
foreground owner stays alive throughout. The ordinary cycle still uses
idle shutdown and demand wake. Neither command automatically restarts
after an unplanned crash.

### Supply one acknowledged sample value

Use the [live handoff test](#live-docker-handoff) for the full Docker
round trip. For a disposable transfer without Docker, use the same build
and request sequence as `cycle` above. After building the trusted disk
bundle, record its [helper digest](#allow-an-unused-warm-url-to-expire)
in `pin`. Replace the `stackfork-guest cycle` invocation with the two lines
below. Set `project` and `port` to the project and published port of that
exact preparation. Use only synthetic data. The response bodies include
the sample value.

```bash
printf '%s api %s 18080 %s\n' "$project" "$port" "$value" |
  stackfork doctor --guest-handoff "$root" "$state" "$bundle" "$pin" "$inputs" |
```

Use fresh disposable state. The CLI forwards standard input directly
to the verified helper. The standalone equivalent is
`"$bundle/stackfork-guest" handoff -boot-inputs "$inputs" "$root" "$state"`.

Supply one line and EOF within five seconds. The command requires exactly
32 lowercase hex characters for `value` and accepts at most 256 bytes in
total. It checks the project and port against the prepared API before
reserving anything. The caller is responsible for the origin of the value.
Stop the previous service first. A live listener is a conflict. If old
TCP connections delay an exclusive bind, the command allows up to 90
seconds to reclaim that exact port. The whole command has a 140-second
limit, including input, both boots and the wait for the wake request.

The PUT URL still has a fresh token. The application saves the supplied
value instead of the token and the wake reply must end with that value.
The command has no Docker client and never performs the return itself.

For two idle shutdowns, use `doctor --guest-handoff --recoverable`
with the same input. The standalone equivalent is `handoff -recoverable`.
The helper allows 165 seconds and follows the `repeat -auto-idle` sequence.
Send PUT, GET and GET to the first three URLs, then read and skip the
optional fourth URL. Read the receipt line
before the fifth URL and keep the code separately. If the owner is
alive, use the fifth URL for the final GET. If it died while waiting
for that GET, follow [Recover after losing the sleeping owner](#recover-after-losing-the-sleeping-owner).
Send only the receipt code and a newline to `doctor --guest-recover`.
Both wake replies must end with the original sample value.

### Keep one read URL across two idle shutdowns

Use `doctor --guest-handoff --read-url` on a fresh trial with the same
sample input and trusted disk build. The standalone equivalent is
`handoff -read-url`. Without a handoff record, use
[the idle trial with one read URL](#keep-one-read-url-in-the-idle-trial).
The initial PUT and confirmation GET each have a single-use URL. After
the first shutdown the command prints one private loopback URL. Keep
it out of logs. Use a GET with the exact address and path and no body
to read the sample. A successful read returns `api:<challenge>:<value>`
with a fresh challenge and the saved sample. Responses disable caching.

After the URL appears, a client can use HEAD to see which GET is
available. Use the same address and path with no body. Until the final
read is claimed, HEAD returns 204 with a `Stackfork-Read` header. It
never claims the read, starts the VM or extends the one-second idle
interval.

| Header | What a GET can do |
| --- | --- |
| `first` | Start the first wake and read the value. |
| `warm` | Read once more before the VM shuts down. This read is optional. |
| `busy` | No read is available on this launch right now. |
| `final` | Wake the VM again and read once. The command then stops. |

A successful GET identifies the actual read in the same header.
To take only the turn you saw, send its name back on the GET, for
example `Stackfork-Read: warm`. Without the header a late GET can wake
the next VM. HEAD never reserves a read.

- A stale, unknown or repeated turn header returns 409 without using a
  read. A late request for `warm` cannot start the final VM.
- If another caller or the idle deadline took the first or warm read,
  a GET for that turn returns 503 with `Stackfork-Read: busy` while
  the same turn is selected. Check HEAD for a new offer.
- Once a client claims the final read, HEAD and a GET for that turn
  return 410 while the listener can still reply. An unrelated URL
  returns 404.

During shutdown the listener can close a connection. Only check status
again while the original owner is alive. Never replay a failed GET
automatically.

Run this single-client example in Bash with the handoff variables above.
It uses HTTP to choose each read and checks the terminal events afterward.

```bash
set -eo pipefail
printf '%s api %s 18080 %s\n' "$project" "$port" "$value" |
  stackfork doctor --guest-handoff --read-url "$root" "$state" "$bundle" "$pin" "$inputs" |
  {
    for method in PUT GET; do
      read -r url
      /usr/bin/curl -q --noproxy '*' -fsS -X "$method" "$url"
      echo
    done
    read -r shared
    for turn in first warm final; do
      deadline=$((SECONDS + 5))
      while true; do
        if offer=$(/usr/bin/curl -q --noproxy '*' --max-time 1 -fsI "$shared" |
          awk '$1 == "Stackfork-Read:" { sub(/\r$/, "", $2); print $2 }'); then
          test "$offer" = "$turn" && break
          test "$offer" = busy
        else
          case $? in 52|55|56) ;; *) exit 1 ;; esac
        fi
        test "$SECONDS" -lt "$deadline"
        sleep 0.1
      done
      /usr/bin/curl -q --noproxy '*' -fsS -H "Stackfork-Read: $turn" "$shared"
      echo
    done
    for event in warm sleeping stopped; do
      read -r result
      test "$result" = "$event"
    done
  }
```

The example polls HEAD for up to about five seconds per turn.
It sends each GET once and stops if a different turn appears. Each wake
allows 12 seconds for demand. The command has a total limit of 165 seconds.

To allow recovery, use `doctor --guest-handoff --read-url --recoverable`
in that order. With the standalone helper, add `-recoverable` after
`-read-url`. Read the extra receipt line immediately before `sleeping`
and keep the code separately. If the owner
dies at that point, [recover with the receipt](#recover-after-losing-the-sleeping-owner).
The new owner prints a fresh single-use URL and refuses the old one.
A manual stop revokes the offer.

### Request more reads before shutdown

On the first GET to the shared URL, send both `Stackfork-Read: first`
and `Prefer: stackfork-reads-v1`. Only a 200 reply with
`Preference-Applied: stackfork-reads-v1` confirms the session. Without
confirmation, follow the ordinary sequence above. A HEAD request or a
later GET cannot switch modes.

After confirmation, check HEAD before each GET. Send the exact
`Stackfork-Read` label on every GET, including `final`. A missing,
repeated or stale label returns 409 without using a turn. The first
extra offer is `warm`, followed by `warm-2` through at most `warm-31`.
Each GET uses a new challenge on the same read pipe. Send it once.
Another caller can take the turn between HEAD and GET.

The limit is 32 reads including `first`. A one-second quiet interval
ends the session earlier. The owner also stops offering reads when it
needs the remaining time for a three-second request, the quiet interval
and a scheduling margin. Even the first extra offer can be absent.
While the owner reports `busy`, check HEAD again or stop the trial.
After shutdown, only `final` can wake the next VM on this URL.
The terminal prints `warm` once if it offers extra reads, then
`sleeping` when the next wake is available. Recovery with a receipt
still gives a new owner a separate single-use URL.

### Renew a session after shutdown

With `doctor --guest-handoff --read-url` and no `--recoverable`, the
original client can ask for another session on the same private URL.
Start with
`Stackfork-Read: first` and `Prefer: stackfork-reads-v2`. Require a
200 response with `Preference-Applied: stackfork-reads-v2` before using
this sequence. Recoverable trials still use the earlier protocol.
`doctor --guest-idle --read-url` takes the same requests within its own
70-second limit.

1. Check HEAD for each offer. Within the first session, the extra reads
   are labelled `warm-3-1`, `warm-3-2` and so on. Send one GET with the
   exact `Stackfork-Read` label. Each boot has the same time and read
   limits as above. The owner can report `busy` even during regular use.
2. After shutdown, HEAD can offer `next-4`. To start another session,
   send the label and `Prefer: stackfork-reads-v2` together. Check the
   acknowledgement again. That session offers `warm-4-1` and later
   turns. The number advances after each shutdown.
3. To read once and exit, use the next cold offer with
   `Prefer: stackfork-finish-v2`. Expect a 200 reply with the matching
   `Preference-Applied` value, then `stopped` on the terminal.

A missing choice on a `next-` offer or an old label returns 409 while
the offer is available. Never replay a GET. The owner keeps the existing
165-second command limit, including time to reclaim the port. It stops
offering new boots when it lacks 32 seconds for demand and launch. An
unused cold offer still expires after 12 seconds and ends the trial with
an error. Only the running owner can renew a session.

### Keep a checkpoint for one later read

Without a handoff record, use
[the idle trial with a checkpoint](#keep-a-checkpoint-in-the-idle-trial).
On a new disposable handoff, add `--checkpoint-after 2` to
`doctor --guest-handoff --read-url` before `ROOT`. This counts complete
v2 sessions, starting with the first wake. Choose a count of at least two. The 165-second limit still applies.
Do not combine this option with `--recoverable`. The standalone equivalent
is `handoff -read-url -checkpoint-after 2`.

1. Request v2 on `first` and again on `next-4` as above. Let each
   session go idle. Extra reads within a session do not count.
2. After the second shutdown the command releases the port and exits.
   Require exit status zero and a final line of `checkpoint HEX`.
   Keep only the hex code in a private variable named `checkpoint`.
   Use it only with `doctor --guest-checkpoint`. A normal finish,
   interruption or timeout before this point gives no checkpoint.
3. Leave the preparation and detached disk in place. Keep Docker down
   for this sample. With the original trial build, run the following
   in Bash. The new owner waits for one GET on a fresh URL at the
   original port. Expect the original value at the end of the reply,
   then `stopped`.

```bash
set -o pipefail
printf '%s\n' "$checkpoint" |
  stackfork doctor --guest-checkpoint resume "$root" "$state" "$bundle" "$pin" "$inputs" |
  while IFS= read -r line; do
    case "$line" in
      http://127.0.0.1:*) /usr/bin/curl -q --noproxy '*' -fsS "$line" || exit 1; echo ;;
      stopped) echo stopped ;;
      *) exit 1 ;;
    esac
  done
```

Keep `-q` as the first option of `curl`. It ignores your saved `curl`
settings, which could log the private URL and the value or repeat the GET.

Resume can [wait up to 90 seconds for the port](#when-a-resume-waits-for-the-port).
It consumes the checkpoint before printing the URL. A URL that
[cannot be printed](#if-a-recovery-url-is-not-printed), a missed 12-second
demand window or a failed read then ends the trial. Never replay the GET.
A changed checkout or disk, an active owner or an old receipt prevents resume.
Use this only with private, trusted state on the same Mac. This does
not cover power loss or a remount. Returning to Docker is a separate
manual operation on the original Docker volume.

#### When a resume waits for the port

On macOS, the side that closes a TCP connection first keeps it in TIME_WAIT
for a while. If that side is the helper, `resume` cannot reserve the same port
until the wait ends.

With `--checkpoint-after`, the helper therefore lets the client close first.
After each complete 200 reply to a PUT or GET, it waits up to 20 ms, or until
the deadline of the connection if that is sooner. It does the same after each
complete 204 reply to a HEAD, `busy` included. The documented `curl` commands
stop at `Content-Length`, or after the headers of a HEAD, and need no change.

The helper reports the result of a PUT or GET before this wait. A HEAD has no
result to report. The wait after it does not start the VM, use a read or delay
a GET on another admitted connection. A waiting HEAD still occupies one of the
64 stream slots. While all 64 are in use, the helper closes a new connection
without a reply. The helper never sends more data or serves a second request on
the connection.

`resume` can still wait in these cases:

- The client reads until EOF, or takes more than 20 ms to close. It gets the
  complete reply, but the helper closes first.
- The helper refuses the request, cannot write the whole reply or already has
  more input from the client. It then skips this wait. As before, a refused
  request that declares a body and does not send it can stay open until the
  deadline of the connection.
- An interrupt or a shutdown ends the wait early or closes a new connection
  without a reply. The helper then closes first. This can happen to a HEAD sent
  while the last session shuts down, so stop polling after your last read.

One such connection is enough. Keep the 90 seconds in your own time limits.
Other API trials, and the read after a `resume`, close as before. A build
status session has [its own wait](#let-the-client-close-first).

### Check an unused checkpoint

If `resume` fails before you see a URL, check the receipt before
deciding whether to resume or cancel. Use the original trial build,
preparation and private variables from the previous example.

```bash
printf '%s\n' "$checkpoint" |
  stackfork doctor --guest-checkpoint verify "$root" "$state" "$bundle" "$pin" "$inputs"
```

Expect exit status zero and only `checkpoint verified` on stdout.
The command checks the boot files, checkout, sleeping record, disk
and receipt. It leaves the receipt intact. It never contacts the
service port or starts a VM.

A successful check applies only at that moment. Another process can
claim the checkpoint after the check. A listening service can also
prevent resume. If verification fails, another owner may be active,
the files may have changed or the receipt may already be spent. It also
fails if its line [cannot be printed](#if-a-receipt-confirmation-is-not-printed).
Do not use a GET to test recovery or replay a previous request.

### Cancel a checkpoint before returning to Docker

If you want to return to Docker without the last guest read, cancel the
unused checkpoint **before** changing the preparation. Preparing Docker
blocks resume while that configuration is current. Restoring the exact
guest preparation can make an unused receipt work again.

With the original trial build and the same private variables, run this
instead of `resume` in step 3.

```bash
printf '%s\n' "$checkpoint" |
  stackfork doctor --guest-checkpoint cancel "$root" "$state" "$bundle" "$pin" "$inputs"
```

Require exit status zero and only `stopped` on stdout. The command
requires the same receipt, checkout, boot files and detached disk as
`resume`. It saves a stop for that generation and removes the verifier.
It leaves the disk intact and never binds the port, starts a VM or
calls Docker. Verify, resume and cancel now refuse the receipt. Return to Docker
manually using its original volume.

If the command fails, the stop may already be saved even if the verifier
remains. Do not assume the checkpoint is still usable. Follow the steps for
[a missing confirmation](#if-a-receipt-confirmation-is-not-printed). Discard
the disposable trial after a storage failure.

### Run two projects in one guest

`--guest-pair` runs two prepared API samples together in one VM. Each project
has its own job, disk directory and quota, saved value and loopback port. The
trial checks that both values survive a cold restart. It uses only the pinned
API from this source tree and needs no Docker or Git.

You need:

- Two separate checkouts of the pinned
  [Compose file](../composeplan/testdata/compose.yaml) on `main`, and a new
  preparation of each one. No other trial may have used either preparation.
- A trusted [disk build](#keep-one-value-across-idle-shutdown) with its digest,
  and the pinned boot inputs. Build the CLI and the bundle from the same
  revision. An older bundle refuses the command.
- Both saved ports free. Keep other writers out of both checkouts and both state
  directories until the command exits.

Keep both checkouts, both state directories, the bundle and the boot inputs apart.
None of them may be inside another one. Use absolute physical paths.

```bash
set -eo pipefail
state_a=$(stackfork doctor --guest-prepare "$root_a")
state_b=$(stackfork doctor --guest-prepare "$root_b")
stackfork doctor --guest-pair "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs" |
  {
    read -r first
    read -r second
    /usr/bin/curl -q --noproxy '*' -fsS "$first"
    /usr/bin/curl -q --noproxy '*' -fsS "$second"
    read -r result
    test "$result" = 'both saved values verified after a cold restart'
  }
```

The command does this in order:

1. It checks both preparations and reserves both ports. If one port is busy, it
   releases the other one and creates no state.
2. It claims both preparations and copies the blank image once.
3. The first boot stores a new random value for each project. The guest then
   replaces each job while the other one keeps running, and reads both values
   back.
4. The second boot gets only the SHA-256 digests of the values. The guest checks
   both saved values against them.
5. The third boot starts both jobs again. The command then prints two private
   URLs, first the one of `ROOT_A` and then the one of `ROOT_B`.
6. Each URL takes one GET. The host sends the guest a fresh challenge and
   compares the digest of the returned value. The reply is
   `saved value verified`. It never contains the value.

Every boot must have two live jobs in the authenticated status, shut down
cleanly, end its launcher and release the disk.

Start a reader before you run the command, because the first two boots print
nothing. Send the GET requests in the printed order, and wait for the first reply
before you send the second. The time for both ends 11 seconds after the third
launch, and the boot is part of that time. Have the client ready. The second URL
answers 503 until the first value is verified, and each URL answers 503 after its
visit. A request with another method, path or host gets a 404. None of these
refusals uses a visit. A failed read is never repeated.

The URLs are the only credentials, so keep them out of logs. A reply alone does not
confirm the trial. Success needs exit status zero and the last line
`both saved values verified after a cold restart`. That line comes only after the
last shutdown, with the disk detached, both ports closed and the private helper copy
removed.

The helper has 90 seconds for its checks, all three boots and both visits. The CLI
adds time of its own. It first checks the preparations and copies the build. Then
it gives the helper 100 seconds, interrupts it and kills it if it has not exited
eight seconds later. Removing the copy and printing the result also take time. To
end the trial earlier, interrupt the command and wait for it to exit. If the CLI is
killed, its helper stops the guest and exits. A `/private/tmp/sf-pair-*` directory
with a copy of the local build can then stay on disk.

The error message says what happened to the preparations:

| Message | Meaning |
|---|---|
| `guest API pair refused, this call used neither preparation` | Correct the cause and run the command again. The cause can be a busy port, one project given twice, a changed or used preparation, or a wrong bundle. |
| `guest API pair failed. Do not use these two preparations again` | The trial claimed a preparation, and no result is confirmed. Never run another trial on these preparations. [Verify the pair](#verify-a-pair-after-a-lost-result) or prepare both checkouts again. |
| `guest API pair verified, but the result was not printed` | Both values were verified and everything ended cleanly. |
| `guest API pair verified, but the private helper copy was not removed` | As above. Remove the `sf-pair-*` directory of this call. |

The CLI waits up to five seconds for stderr to take the message. If nobody reads a
full pipe, it then exits with status 1 and the message is lost. Without a message,
never run a trial on the two preparations again. The pair may still be finished.
[Verify the pair](#verify-a-pair-after-a-lost-result) to check.

The two preparations belong together from the claim on:

- The project directory of `ROOT_A` gets a `guest-pair` directory with the disk,
  one journal record for each project and a `claim` file. A finished trial also
  has `verified.json` with the digests of both manifests, both values and the
  disk.
- The project directory of `ROOT_B` gets one `guest-pair` file with the same
  claim.

A new trial refuses a preparation with any of these files or with files of
another trial, in both orders. Only the readers accept the files of a finished one:
[`reopen`](#reopen-a-finished-pair), [`verify`](#verify-a-pair-after-a-lost-result),
[`serve N`](#serve-a-finished-pair-on-demand) and
[`warm N`](#keep-the-guest-of-a-pair-between-visits). The command never removes or
replaces them, and it never changes the prepared files or the checkouts. After a
failure they stay for inspection. The other trial commands do not look for a claim,
so do not use a claimed preparation with them.

Both state directories and everything in them must stay private to your account.
The helper checks the owner and the mode of the directories again after it has
both ports, around each boot and around each visit. A change before the claim
refuses the pair. A later one ends the trial without a receipt.

To clean up, check that the CLI, the helper and the launcher have exited. Then
remove both state directories when you no longer need them. Never remove only one
claim to use a preparation again.

If both checkouts get the same saved port, the command refuses the pair. Move one
checkout to another path and prepare it again.

Know the limits. The trial covers two copies of one fixed API that trust each
other's source. It does not isolate untrusted applications. Both projects start
and stop together. To let one sleep while the other one serves, use the
[idle form](#let-one-project-sleep-and-wake). To finish a pair without a client, use
the [save form](#save-a-pair-before-the-first-visit). The trial does not run your own
Compose project, and `stackfork up` still uses Docker.

#### Save a pair before the first visit

The form above needs a client within 11 seconds after the third launch. If that
client fails, both preparations are lost. Put `save` before `ROOT_A` to finish the
pair without a client. Later readers use a private copy, so an interruption of one
of them leaves the pair as it was. This is an experiment.

The preparations, the free ports, the bundle and the other rules stay as above. The
CLI and the bundle must come from the same revision. An older bundle refuses the
command and leaves both preparations unused. The three trial forms, first, `save` and
`idle`, share the claim, so a preparation works for only one of them, once.

```bash
set -eo pipefail
state_a=$(stackfork doctor --guest-prepare "$root_a")
state_b=$(stackfork doctor --guest-prepare "$root_b")
result=$(stackfork doctor --guest-pair save "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs")
test "$result" = 'both saved values verified before the first visit'
```

The checks, the two claims and the first two boots are the same. Then:

1. The third boot starts both jobs again. The command prints no URL and opens no
   route. It still holds both ports and closes every connection to them.
2. The helper reads the value of `ROOT_A` and then the one of `ROOT_B`, once each.
   Every read has a new challenge and goes through the running job, as for a visit.
   The helper checks the jobs, the claims, the records and the checkouts before and
   after it.
3. The guest shuts down. The helper checks the detached disk, closes both ports and
   checks everything once more. Only then does it write `verified.json`.
4. The helper exits, and the CLI removes its private copy and prints the line.

Success needs exit status zero and that line as the only output. Then read the pair
with [`reopen`](#reopen-a-finished-pair), [`serve N`](#serve-a-finished-pair-on-demand)
or [`warm N`](#keep-the-guest-of-a-pair-between-visits). If a reader is interrupted,
wait for its processes to exit and start another one with the same files.

The saved files are the ones of the first form: the same names, the same
`verified.json`, both records stopped at generation 4 and one 32 MiB disk. An
earlier CLI that has `reopen` can therefore read them with its own bundle.

The helper has the same 90 seconds. To stop the save earlier, interrupt the command
and wait for it to exit. If the CLI is killed, its helper stops the guest, closes
both ports and exits.

| Message | Meaning |
|---|---|
| `guest API pair refused, this call used neither preparation` | As for the first form. Correct the cause and run the command again. |
| `guest API pair failed. Do not use these two preparations again` | The save claimed a preparation, and no result is confirmed. Never repeat it on these preparations. [Verify the pair](#verify-a-pair-after-a-lost-result) or prepare both checkouts again. |
| `guest API pair saved, but the result was not printed` | Both values were verified and everything ended cleanly. You can read the pair. |
| `guest API pair saved, but the private helper copy was not removed` | As above. Remove the `sf-pair-*` directory of this call. |

Know the limits:

- The save protects a finished pair, not itself. If it is interrupted after the
  claim, nothing resumes, repeats or repairs it. Without a receipt every reader
  refuses the files.
- A stopped record does not mean success, because a failed save also stops its
  records. If you have neither the line nor one of the last two messages, the save
  may still have finished. Do not repeat it.
  [Verify the pair](#verify-a-pair-after-a-lost-result) before you use it.
- It covers two copies of the pinned API. It does not run your own project, and
  `stackfork up` still uses Docker.

#### Let one project sleep and wake

Put `idle` before `ROOT_A` to add one sleep and one wake to the third boot. The
preparations, the bundle and the other rules stay as above. The CLI and the bundle
must come from the same revision. An older bundle refuses the command and leaves
both preparations unused. The three trial forms share the claim, so a preparation
works for only one of them, once.

```bash
stackfork doctor --guest-pair idle "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs" |
  {
    read -r first
    read -r second
    read -r third
    /usr/bin/curl -q --noproxy '*' -fsS "$first"
    /usr/bin/curl -q --noproxy '*' -fsS "$second"
    /usr/bin/curl -q --noproxy '*' -fsS "$third"
    read -r result
    test "$result" = 'both saved values verified after an idle wake'
  }
```

The first two boots are the same. The third boot then does this:

1. The command prints three private URLs together. The first one and the third one
   are on the port of `ROOT_A`. The second one is on the port of `ROOT_B`.
2. A GET to the first URL verifies the value of `ROOT_A`.
3. After half a second without a visit, the command saves the sleep of `ROOT_A` in
   the journal, closes its route and ends its job. The status from the guest must
   then show one running job.
4. A GET to the second URL verifies the value of `ROOT_B` while that project runs
   alone. You can send it as soon as you have the first reply. It waits until
   `ROOT_A` sleeps.
5. A GET to the third URL wakes `ROOT_A` in the same guest. The project moves from
   generation 4 to 5. The guest must report two jobs before the command verifies
   the original value again. `ROOT_B` keeps its job and generation 4.
6. The command stops `ROOT_A` and checks that `ROOT_B` still runs alone. Then it
   shuts the guest down.

Send each GET only after the previous reply. All three share the limit of 11
seconds after the third launch, and the boot and the quiet time are part of it. The
second URL answers 503 before its turn. The third URL answers 404 while `ROOT_A`
is awake for the first visit, and 503 while it sleeps and the second value is not
verified. A used URL answers 503 or 404. While a route changes, and after the last
visit, the port can close a connection without a reply. None of these requests uses
a visit or wakes the project. Nothing is tried again after a failure.

Success needs exit status zero and the last line
`both saved values verified after an idle wake`. The journal directory then has
`idle-verified.json` in place of `verified.json`. It also has the last generation of
each project. The error messages and the cleanup are the same as for the
[first form](#run-two-projects-in-one-guest). After
`guest API pair failed. Do not use these two preparations again`, or if you lost the
result, never run another trial on these preparations. The pair may still be finished.
[Verify the pair](#verify-a-pair-after-a-lost-result) to check. It only reads the saved
files.

Know the limits of this form too. It covers one scripted sleep and one wake of the
pinned API. The first project always sleeps, and the second one always stays awake.
The VM keeps running, so the trial says nothing about the memory or energy that a
sleep saves.

#### Reopen a finished pair

Put `reopen` before `ROOT_A` to verify both saved values again in a new process
and a new VM. The command finds out which form finished the pair.

You need:

- A pair whose trial ended with exit status zero and its last line. You can also
  reopen a pair if `save` confirmed both values but could not print the result or
  remove the helper copy. See the last two [save messages](#save-a-pair-before-the-first-visit).
  If you lost the result, [verify the pair](#verify-a-pair-after-a-lost-result) first.
  Keep the files of both preparations as the trial left them.
- Both checkouts and both state directories in the order of the trial.
- A trusted disk build with its digest and the pinned boot inputs, as above. The
  CLI and the bundle must come from the same revision. An older bundle refuses
  the command.
- Both saved ports free. An old connection can keep a port busy for about 30
  seconds after an earlier run.
- Space for a 32 MiB copy of the disk in `/private/tmp`.

```bash
set -eo pipefail
stackfork doctor --guest-pair reopen "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs" |
  {
    read -r first
    read -r second
    /usr/bin/curl -q --noproxy '*' -fsS "$first"
    /usr/bin/curl -q --noproxy '*' -fsS "$second"
    read -r result
    test "$result" = 'both saved values verified on a private copy'
  }
```

The command does this in order:

1. It checks both preparations and every saved file. Both claims must match, both
   records must be stopped at the last generation of the trial, and the one receipt
   must match the disk. A disk of another size than 32 MiB is refused before
   anything reads it. The helper holds the lock of the journal from here on.
2. It reserves both ports. If one is busy, it releases the other one.
3. It copies the disk to a new private directory and checks the copy.
4. One boot starts both jobs on the copy. The guest gets only the digests of the
   values, never the values. It also requires the generations of the trial on the
   disk and moves the copy to the next ones.
5. The CLI checks the files again. If one changed since its check in step 1, it
   prints no URL, stops the helper and reports the change, even if somebody undoes
   it in the meantime. Otherwise it prints two new private URLs. Each URL takes one
   GET, with the same rules and replies as in the
   [first form](#run-two-projects-in-one-guest). Both visits must end within 11
   seconds after the launch.
6. The guest shuts down. The command checks the detached copy, removes it, closes
   both ports and checks the saved files once more. Only then does it print the
   last line.

The command never attaches the saved disk. It writes nothing to the checkouts or
to the state directories, also after a failure or an interruption. You can run it
again, but only one reopen, verification, serve or warm session of a pair can run at
a time. The error message says what happened:

| Message | Meaning |
|---|---|
| `guest API pair not reopened, this call changed neither preparation` | No result is confirmed. Correct the cause and run the command again. The cause can be a busy port, another reopen, the wrong order, an unfinished or damaged pair, a changed checkout or a wrong bundle. |
| `guest API pair not reopened. A checkout or a saved file changed during the call` | Something else changed the pair, before or after the URLs came out. Do not rely on a reply from this run. Keep other writers out. Restore a changed checkout before you run the command again. |
| `guest API pair reopened, but the result was not printed` | Both values were verified and everything ended cleanly. |
| `guest API pair reopened, but the private helper copy was not removed` | As above. Remove the `sf-pair-*` directory of this call. |

If the CLI is killed, its helper stops the guest, removes the copy of the disk and
exits. If the helper itself is killed, a `/private/tmp/sf-reopen-PID-*` directory
can stay. `PID` is the process ID of the helper. Check that the helper and its
launcher have exited before you remove it.

Know the limits. A reopen is a repeatable read of trusted samples:

- Every run starts from the same saved state. Nothing that happens on a copy
  carries over, so a reopen cannot continue the pair or save new values.
- It cannot recover an interrupted trial. Without a receipt the command refuses
  the pair.
- The checks find accidental damage and mixed files. They do not protect against
  another program that runs under your account and rewrites all files together.
- It keeps both projects awake, also after the idle form. It does not run your own
  project, and `stackfork up` still uses Docker.

#### Verify a pair after a lost result

A trial can finish although you never see its last line. The terminal can close, or
the reader of the output can end too early. Then you cannot tell a finished pair from
an interrupted one. Put `verify` before `ROOT_A` to check the pair without another
write. This is an experiment.

Never start another trial after a lost result. Once a trial has claimed the
preparations, every later trial refuses them. But the lost result can also be a refusal
from before the claim, for example because of a busy port. Another trial would then run
and write a new pair.

The command prints no URL and needs no client. You need the same files, order,
bundle, free ports and disk space as for a [reopen](#reopen-a-finished-pair). First
wait until the CLI, the helper and the launcher of the earlier trial have exited.

```bash
set -eo pipefail
result=$(stackfork doctor --guest-pair verify "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs")
test "$result" = 'both saved values verified on a private copy'
```

The command does this in order:

1. It makes the checks of a reopen, locks the journal and reserves both ports. It
   opens no route and closes every connection to them.
2. It copies the disk to a new private directory and boots one VM on the copy. The
   guest gets only the digests of the values.
3. The helper reads the value of `ROOT_A` and then the one of `ROOT_B`, once each and
   with a new challenge. It checks the jobs, the saved files and the checkouts before
   and after each read.
4. The guest shuts down. The helper checks the detached copy, removes it, closes both
   ports and checks the saved files once more.
5. The helper exits. The CLI checks the files too, removes its private copy of the
   helper and prints the line.

Success needs exit status zero and that line as the only output. The line alone
confirms nothing, because a write that was interrupted can still come out later.

A trial writes its receipt last, after the clean end of its last guest. So success means
that the saved pair is finished and that a new guest returned both values. It does not
tell which command finished the pair, or what the lost result was. The pair can come from
any of the three trial forms. You can now use [`reopen`](#reopen-a-finished-pair),
[`serve N`](#serve-a-finished-pair-on-demand) or
[`warm N`](#keep-the-guest-of-a-pair-between-visits).

A failure confirms nothing about the pair or the earlier trial:

| Message | Meaning |
|---|---|
| `guest API pair not verified, this call changed neither preparation. Repeat only verify` | You still do not know whether the pair is finished. Correct the cause and run `verify` again. The cause can be a busy port, another reader, a process of the earlier trial, the wrong order, a wrong bundle, an interruption, a result that could not be printed, or an unfinished or damaged pair. |
| `guest API pair not verified. A checkout or a saved file changed during the call` | Something else changed the pair. Keep other writers out. Restore a changed checkout before you run `verify` again. |
| One of these messages with `The private helper copy was not removed` at the end | As for that message. Also remove the `sf-pair-*` directory of this call. |

The message is the same if the helper read both values and only the last steps of the
CLI failed. Do not take it for a confirmation.

If you lost the result of `verify` too, wait until its processes have exited and run it
again. It writes nothing to the checkouts or to the state directories. Never run a save
or another trial on these preparations, and never write a receipt by hand. If
`verified.json` and `idle-verified.json` are both missing after every process has
exited, the pair is not finished. Prepare both checkouts again.

The command has the time limits of a reopen. The CLI gives up on a blocked write of the
line after three seconds. To stop the command earlier, interrupt it and wait
for it to exit. If the CLI is killed, its helper stops the guest, removes the copy of
the disk, closes both ports and exits. The private directories that can stay are the
same as for a reopen.

The other [limits of a reopen](#reopen-a-finished-pair) apply too. The command cannot
finish or repair an interrupted trial. To go back, use `reopen` with the same files. A
verification leaves nothing to undo.

#### Serve a finished pair on demand

Put `serve N` before `ROOT_A` to read a finished pair only when you visit it. `N`
is one digit from 1 to 4. The two URLs take `N` visits in total. No VM and no copy
of the disk exists before the first visit or between two visits.

You need the same files, order, bundle, free ports and disk space as for a
[reopen](#reopen-a-finished-pair). This example visits the second project first:

```bash
set -eo pipefail
stackfork doctor --guest-pair serve 2 "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs" |
  {
    read -r first
    read -r second
    /usr/bin/curl -q --noproxy '*' -fsS "$second"
    /usr/bin/curl -q --noproxy '*' -fsS "$first"
    read -r result
    test "$result" = 'both saved values verified on two visits'
  }
```

The command does this in order:

1. It makes the checks of a reopen, locks the journal and reserves both ports.
2. The helper and the CLI check the files again. If one changed, no URL comes out.
   Otherwise the CLI prints two private URLs, first the one of `ROOT_A`. They stay
   the same for the whole session.
3. It waits for a GET to either URL. You can start with the second one, and one URL
   can take every visit.
4. A visit checks the saved files again, copies the disk to a new private directory
   and boots one VM on the copy. The guest answers for both projects in a fixed
   order, so the helper always verifies both values.
5. The guest shuts down. The helper removes the copy and checks the saved files
   once more. Only then does the client get `saved value verified`. The two checks
   inside the guest count as one visit.
6. After visit `N` the helper closes both ports, checks the saved files and exits.
   The CLI checks them too and prints the last line.

The last line names the number: `both saved values verified on one visit`,
`on two visits`, `on 3 visits` or `on 4 visits`. Success needs that line and exit
status zero. A reply alone confirms only its own visit.

Send one request after the other, and wait until the connection of the previous one
has closed. `curl` does that. A visit runs until its whole reply is written. Before
that, another GET to either URL gets a 503 and uses no visit. After the last visit has started, every further GET gets
a 503 until the ports close. A crossed or guessed path, another method, a
prefetch or another host gets a 404. None of these requests starts a VM. The URLs
are the only credentials, so keep them out of logs.

The session has the time of one reopen: 90 seconds for the checks, the waiting and
all visits. More visits do not extend it, so four may not fit. Each boot and its
two checks must end within 11 seconds after the launch. If the time ends with
visits left, the command fails. The first failed visit also ends the session, and
nothing is tried again. A client that closes its connection before the reply can
cause that too, so give it at least 30 seconds.

| Message | Meaning |
|---|---|
| `guest API pair not served, this call changed neither preparation` | The visits are not all confirmed, although a client may already have a verified reply. Correct the cause and run the command again for new URLs. The causes are those of a reopen, an interruption, a failed visit or the end of the 90 seconds. |
| `guest API pair not served. A checkout or a saved file changed during the call` | As for a reopen. Do not rely on a reply from this run. |
| `guest API pair verified on two visits, but the result was not printed` | Every visit was verified and everything ended cleanly. The message has your number. |
| `guest API pair verified on two visits, but the private helper copy was not removed` | As above. Remove the `sf-pair-*` directory of this call. |

To end the session earlier, interrupt the command and wait for it to exit. If the
CLI is killed, its helper stops any guest, removes the copy of the disk, closes both
ports and exits. The private directories that can stay are the same as for a reopen.

To go back, use `reopen` with the same files. A serve leaves nothing to undo.

The other [limits of a reopen](#reopen-a-finished-pair) apply too. A visit also
wakes both projects, so a serve cannot keep one of them asleep. It is not a
background service: it runs only while the command runs.

#### Keep the guest of a pair between visits

A [serve](#serve-a-finished-pair-on-demand) boots a VM for each visit and replies
after that VM has shut down. Put `warm N` in the place of `serve N` to let visits
that follow each other closely share one VM. `N` is again one digit from 1 to 4 for
both URLs together. This is an experiment.

You need the same files, order, bundle, free ports and disk space as for a serve.
The second visit here comes right after the first one:

```bash
set -eo pipefail
stackfork doctor --guest-pair warm 2 "$root_a" "$state_a" "$root_b" "$state_b" "$bundle" "$pin" "$inputs" |
  {
    read -r first
    read -r second
    /usr/bin/curl -q --noproxy '*' -fsS "$second"
    /usr/bin/curl -q --noproxy '*' -fsS "$first"
    read -r result
    test "$result" = 'both saved values verified on two visits in a warm session'
  }
```

The command does this in order:

1. It makes the checks of a serve, prints both URLs and waits without a VM.
2. The first visit checks the saved files, copies the disk and boots one VM on the
   copy. Both jobs load their saved value from the copy when they start.
3. For each visit the helper checks the saved files, requires both jobs and reads
   both values, each with a new challenge. It then checks the jobs and the files
   again. Only then does the client get `saved value verified`. The VM still runs.
4. The VM waits up to one second for another visit to either URL. The second counts
   from the end of the reply, also if the client keeps its connection open. A visit
   in that time repeats step 3 on the same VM.
5. Then the helper checks the jobs and the files, makes the reads that no visit
   used, checks everything again and shuts the VM down. It removes the copy and
   waits for the next visit without a VM.
6. After visit `N` and the end of its VM the helper closes both ports, checks the
   saved files and exits. The CLI checks them too and prints the last line.

A reply and the last line prove different things:

- A reply means that both running jobs returned their saved values for new
  challenges at that visit. It does not cover the shutdown. On a later visit it
  shows that the same jobs still have the values. They do not read the disk again.
- The last line with exit status zero also means that every VM shut down cleanly,
  every copy is gone and the saved files did not change. If any of this fails, the
  command ends with `guest API pair not served`, even after good replies to all
  visits.

The last line is the one of a serve with `in a warm session` at the end:
`both saved values verified on one visit in a warm session`, `on two visits`,
`on 3 visits` or `on 4 visits`.

Know the limits:

- A VM takes no new visit eight seconds after its launch, however busy it is. A
  visit in progress and the spare reads must end within the same 11 seconds as in a
  serve. The rest of the launcher's 15 seconds is only for the shutdown.
- The helper checks both limits when it takes up a request. On a busy Mac, a
  request that arrived in time can therefore still get a new VM.
- Each VM makes exactly four reads of each project. The spare ones have their own
  challenges and must return the saved values too. They do not count as visits and
  never appear in a reply.
- One visit runs at a time, whichever URL it uses. Another GET gets a 503 until the
  whole reply is written. One valid GET that arrives during a shutdown waits for it
  and then gets a new VM. If that shutdown fails, the waiting request gets a 500.
- A changed file, a lost VM, a failed read or a Mac that sleeps beside a VM ends the
  whole session. The helper notices the sleep at its next check. Nothing is tried
  again on another VM.
- While a VM waits, its memory and its 32 MiB copy of the disk stay in use.

The session has the 90 seconds, the messages and the private directories of a
[serve](#serve-a-finished-pair-on-demand). If the last line cannot be printed, or
the helper copy stays, the message has `in a warm session` after the number.
Interrupt the command to end the session earlier. That also ends a waiting VM.

The CLI and the bundle must both know this form. An older bundle refuses it, and the
CLI never uses a serve in its place. To go back, use `serve N` or `reopen` with the
same files. A warm session leaves nothing to undo.

#### Check the pair without Docker

`TestStandalonePairCLI` runs the trial once with the ordinary CLI. It has the same
prerequisites as the
[build status cycle](#run-the-whole-cycle-without-docker). Export
`STACKFORK_VM_INPUTS` and `STACKFORK_VM_MKE2FS` as absolute paths and run this
command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test builds the CLI and the API bundle, makes two checkouts and prepares each
one with `--guest-prepare`. It then requires that:

1. The CLI refuses one project given twice, crossed state directories and each
   busy port, and changes nothing.
2. The CLI prints two URLs with different paths on the two saved ports.
3. Requests that mix the two projects get a 404. An early request to the second
   URL and a repeated request to the first one get a 503.
4. One GET to each URL, in order, gets `saved value verified`.
5. The CLI prints the last line and exits with status zero. Both ports are closed
   and both journal records are stopped at generation 4.
6. The receipt matches the detached disk and has two different value digests. The
   checkouts and the prepared files are unchanged.
7. The CLI refuses a second trial in both orders and changes nothing.

The `-v` output has a fixed line for each finished part, with the time to the URLs
and to the end. It never shows a URL, a value, a digest or a state directory.

What stays on disk after a failure depends on how far the test got:

- Until step 1 is complete, no trial has started. The test removes each
  preparation that is unchanged and holds only its original files. It keeps any
  other one and says so with a message that starts with `kept`. If a checkout has
  no preparation yet, the message starts with `found no guest state`.
- From the start of the trial in step 2 until step 7 is complete, the test keeps
  both state directories. The message starts with `kept`.
- After step 7, the test removes the files of the trial and then both
  preparations. If it finds an unexpected file or cannot remove one, it keeps the
  rest with the same kind of message.

If something was kept, follow the cleanup steps of the
[idle trial](#check-both-idle-wakes-without-docker). Look for `sf-pair-*` in place
of `sf-probe-*`, for `sf-reopen-*` after a reopen, a verification, a serve or a
warm session, and for up to two `sf-guest-state-*` directories.

To check the refusals and failures without a VM, run this command on Apple silicon.
A second copy of the test program takes the place of the guest. The tests use
synthetic checkouts and prepare them in `/private/tmp`.

```sh
go test -race -count=1 -tags enginevm -v -run '^TestPair' ./internal/engine/apple
```

`.harness/check.sh --engine-vm` also runs these tests.

#### Check the idle pair without Docker

`TestStandalonePairIdleCLI` runs the idle form once with the ordinary CLI. It has
the same prerequisites as the [trial above](#check-the-pair-without-docker). Run
this command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairIdleCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test requires that:

1. The CLI refuses one project given twice, crossed state directories and each
   busy port, and changes nothing.
2. The CLI prints three URLs with different paths on the two saved ports. Both
   journal records are ready at generation 4.
3. Crossed and early requests get a 404 or a 503 and use no visit.
4. The second visit, sent right after the first reply, gets its reply only after
   the quiet time. The journal then has the first project asleep and the second one
   ready, both at generation 4.
5. Used and crossed requests leave the first project asleep. One GET to the third
   URL gets `saved value verified`.
6. The CLI prints the last line and exits with status zero. Both ports are closed.
   The records are stopped at generations 5 and 4.
7. The receipt matches the detached disk and has two different value digests. The
   checkouts and the prepared files are unchanged.
8. The CLI refuses both forms in both orders and changes nothing.

The `-v` output has a fixed line for each finished part, with the times. It never
shows a URL, a value, a digest or a state directory. After a failure, the
[same rules](#check-the-pair-without-docker) decide what stays on disk. The trial
starts in step 2, and the test removes the files only after step 8.

#### Check the reopened pairs without Docker

`TestStandalonePairReopenCLI` finishes one plain and one idle pair with the
ordinary CLI and [reopens](#reopen-a-finished-pair) each of them. It has the same
prerequisites as the [trial above](#check-the-pair-without-docker). Run this
command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairReopenCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test first requires that the CLI refuses to reopen two unused preparations. For
each form, `plain` and `idle`, it then requires that:

1. The trial ends with exit status zero and its own last line.
2. A new process prints two new URLs while its helper holds the journal. Crossed,
   early and repeated requests get a 404 or a 503 and use no visit. One GET to each
   URL gets `saved value verified`, and the last line follows.
3. The CLI refuses the other order, one project given twice, crossed state
   directories, a held journal and each busy port. It also refuses both trials.
4. An interrupted reopen prints no result and exits with status 1.
5. A second reopen verifies both values again with other URLs.
6. The test changes only the digest of the second value in the receipt to another
   valid digest. The CLI prints two URLs, and one GET to the first one gets
   `saved value verified`. One GET to the second one does not. The CLI prints no
   last line and exits with status 1.
7. The test puts the original receipt back. A third reopen verifies both values.
8. The test adds an empty line to the receipt. The CLI refuses it before any URL.

After each of the steps 2 to 8, the test compares both projects with their state
before the step, or right after its own change to the receipt:

- Each saved file and directory in both state directories must have the same bytes,
  mode, inode, modification time and change time.
- Each checkout must have the same names, modes and bytes. The test does not
  compare the inodes or times there.
- Both ports must be closed, and no helper that has exited may leave its copy of
  the disk.

Before each reopen, the test waits until both saved ports are free, because old
connections can block them. Both ports share one limit of 45 seconds. The `-v`
output has a fixed line for each finished part, with the times. It never shows a
URL, a value, a digest or a state directory.

The [same rules](#check-the-pair-without-docker) decide what stays on disk after a
failure. Each trial starts in step 1. The test removes its files only after step 8,
and then uses the two preparations for the other form.

#### Check the served pairs without Docker

`TestStandalonePairServeCLI` finishes one plain and one idle pair with the ordinary
CLI and [serves](#serve-a-finished-pair-on-demand) each of them. It has the same
prerequisites as the [trial above](#check-the-pair-without-docker). Run this
command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairServeCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test first requires that the CLI refuses to serve two unused preparations. For
each form, `plain` and `idle`, it then requires that:

1. The trial ends with exit status zero and its own last line.
2. `serve 3` prints two URLs while its helper holds the journal. The helper has no
   child process and no copy of the disk then, after crossed requests or between
   visits.
3. Two visits to the second URL get `saved value verified`. Two clients then ask for
   the last visit, one at each URL. One gets the reply and the other one a 503. The
   last line has the number of visits.
4. The CLI refuses the other order, one project given twice, crossed state
   directories, a held journal, each busy port and a wrong helper digest.
5. An interrupted serve prints no result and exits with status 1.
6. After the test kills the CLI, the helper closes both ports and exits.
7. With a wrong digest of the second value in the receipt, a visit to the first URL
   fails. The CLI prints no last line and exits with status 1. The test then puts
   the original receipt back.
8. A reopen verifies both values of the same pair.

After the steps 2 to 8, the test makes the same comparisons as the
[reopen test](#check-the-reopened-pairs-without-docker). The `-v` output has a fixed
line for each finished part, with the time to the URLs and of two single visits. It
never shows a URL, a value, a digest or a state directory. If the test ends in step
6, a `sf-pair-*` directory with a copy of the local build can stay.

#### Check the warm pairs without Docker

`TestStandalonePairWarmCLI` finishes one plain and one idle pair with the ordinary
CLI and serves each of them in a [warm session](#keep-the-guest-of-a-pair-between-visits).
It has the same prerequisites as the [trial above](#check-the-pair-without-docker).
Run this command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairWarmCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test first requires that the CLI refuses a warm session of two unused
preparations. For each form, `plain` and `idle`, it then requires that:

1. The trial ends with exit status zero and its own last line.
2. `warm 3` prints two URLs while its helper holds the journal. Crossed requests and
   prefetches start no launcher and no copy of the disk.
3. Two visits to the second URL, one right after the other, get
   `saved value verified` from the same launcher. The launcher and its copy then go
   away without another request.
4. Two clients ask for the last visit, one at each URL. One gets the reply and the
   other one a 503. The last line names the visits and the warm session.
5. The CLI refuses the other order, a held journal and each busy port.
6. An interrupt beside a waiting VM prints no result and exits with status 1.
7. After the test kills the CLI beside a waiting VM, the launcher and the helper
   exit and both ports close.
8. With a wrong digest of the second value in the receipt, a visit to the first URL
   fails. The test then puts the original receipt back.
9. A serve and a reopen verify both values of the same pair.

After the steps 4 to 9, the test makes the same comparisons as the
[reopen test](#check-the-reopened-pairs-without-docker). The `-v` output has a fixed
line for each finished part, with the time of the first two visits and of the idle
shutdown. It never shows a URL, a value, a digest or a state directory. If the test
ends in step 7, a `sf-pair-*` directory with a copy of the local build can stay.

#### Check the saved pair without Docker

`TestStandalonePairSaveCLI` [saves](#save-a-pair-before-the-first-visit) a pair with
the ordinary CLI, interrupts its first readers and then reads it. It has the same
prerequisites as the [trial above](#check-the-pair-without-docker). Run this
command from the repository root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairSaveCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The part `finished` requires that:

1. The CLI refuses one project given twice, crossed state directories, each busy
   port and a wrong helper digest, and changes nothing.
2. `save` ends without a client. Its only output is the line, with exit status zero.
   Both ports are closed, and both records are stopped at generation 4. The receipt
   matches the detached disk and has two different value digests.
3. An interrupt ends the first reopen before any visit. It prints no result and
   exits with status 1.
4. After one verified visit the test kills the CLI of a second reopen. Its helper
   ends the guest, removes the copy of the disk and exits.
5. `warm 2` verifies both values on two visits.
6. A reopen verifies both values.
7. The CLI refuses the plain, idle and save forms in both orders.

After each of the steps 3 to 7, the test makes the same comparisons as the
[reopen test](#check-the-reopened-pairs-without-docker).

The part `unfinished` then uses the same two preparations again. It stops one save
with an interrupt and another one by killing the CLI, each beside a running guest.
Each time it requires that:

1. The guest and the helper exit and both ports close. The CLI prints no result. The
   interrupted one says not to use the preparations again.
2. The records are stopped, and the journal has no receipt.
3. The CLI refuses every form on these files and changes nothing.

The `-v` output has a fixed line for each finished part. It never shows a URL, a
value, a digest or a state directory. The
[same rules](#check-the-pair-without-docker) decide what stays on disk after a
failure. The test removes the files of each trial only after its last check. If the
test ends while it kills a CLI, a `sf-pair-*` directory with a copy of the local
build can stay.

#### Check the verified pairs without Docker

`TestStandalonePairVerifyCLI` loses the result of a save and finishes one idle pair
with the ordinary CLI. It then [verifies](#verify-a-pair-after-a-lost-result) each of
them. It has the same prerequisites as the
[trial above](#check-the-pair-without-docker). Run this command from the repository
root.

```sh
go test -race -count=1 -timeout 15m -tags enginevm,enginecli,enginehandoff \
  -v -run '^TestStandalonePairVerifyCLI$' ./internal/engine/apple
```

A missing input fails the test. It never skips. Do not accept
`no tests to run` as a pass.

The test first requires that the CLI refuses to verify two unused preparations. The
part `saved` closes the output of a save before its line. The save exits with status 1
and says that the result was not printed. The part `idle` finishes the idle form with
its three visits. Each part then requires that:

1. A new process verifies both values. Its only output is the line, with exit status
   zero.
2. The CLI refuses the other order, one project given twice, crossed state
   directories, a held journal, each busy port and a wrong helper digest. It also
   refuses a second save.
3. An interrupt beside a running guest prints no result and exits with status 1. The
   helper holds the journal until then.
4. After the test kills the CLI beside a running guest, the guest and the helper exit.
5. With a wrong digest of the second value in the receipt, the CLI prints no line and
   exits with status 1. The test then puts the original receipt back.
6. Another new process verifies both values, and a reopen reads the same pair.

After each of these steps, the test makes the same comparisons as the
[reopen test](#check-the-reopened-pairs-without-docker). The `-v` output has a fixed
line for each finished part, with the time of each successful verification. It never
shows a URL, a value, a digest or a state directory. The
[same rules](#check-the-pair-without-docker) decide what stays on disk after a
failure. If the test ends in step 4, a `sf-pair-*` directory with a copy of the local
build can stay.

## Prepared checkouts

Use an Apple silicon Mac with the [disk test inputs](#volume-recovery),
Git, Docker CLI and standalone `docker-compose` on PATH. From the repository
root, run `.harness/check.sh --engine-checkout`. Expect `main`, `stable`,
`topic` and `interrupted-write` to pass with four boots each. The `probe` case
stops the standalone command before traffic and then runs it again to
check both URLs on the same port. The ordinary `cycle` run uses two disk boots
for a write, idle shutdown and a read on demand. Its `repeat` cases also
exercise another shutdown and wake, with and without a warm read. The
`repeat-recover` case first checks the receipt while another listener holds
the port, then recovers with it. The `repeat-cancel` case cancels the
receipt beside that listener. It requires an unchanged disk and refuses
every replay, also after the port is free. The `shared-wake`, `stopped-retry`
and `in-place-retry` cases use one boot each. The `interrupted-wake` case
uses two.

The `cycle/handoff-reads-checkpoint` and `cycle/handoff-reads-cancel`
cases use a synthetic handoff value in place of a live Docker transfer.
Both check that verification preserves the proof file and its contents.
One resumes the guest after the port becomes available. The other must
cancel the checkpoint while the port is still busy.

These two cases, `repeat-recover` and `repeat-cancel` also run the helper
with a full output pipe that nobody reads. It must exit with status 1 after
its three-second limit. A check must then succeed again, and a cancelled
receipt must stay refused. The cancellation cases first put back the saved
record and proof of their own disposable trial. Never do this with a trial
that you use.

`repeat-cancel` then does the same for `recover`, and `handoff-reads-cancel`
for `resume`. Each runs once with a full pipe and once with an output that
refuses every write. The helper must spend the proof, exit with status 1 and
print nothing. The full pipe must hold it for the three-second limit. The
journal must be stopped and unlocked, the port free and the disk unchanged.
Every replay must fail. These runs start no VM, but the first one can wait for
old connections on the port. No case fills the pipe before the last `stopped`
of a completed read.

The `paired` case runs without a VM. It clones and learns two local
copies in sequence, then runs both `prepare` commands concurrently
against one temporary state directory. A private Docker wrapper waits
for both commands to reach Compose rendering under their respective
instance locks before forwarding either call to the Docker CLI.
Both plans and their host journal records must match before either port
can bind. A failed second bind must release the first port. The test
checks ownership and crossed routes without serving HTTP. It does
not attach volumes or run the two checkouts in one guest.

The `paired-volumes` case repeats that preparation with a new pair
of copies and boots a guest nine times on the same temporary disk. The
host checks both snapshots and reserves both ports on each boot.
Each application has its own ext4 directory, owner, quota and exclusive
lease. Only guest init sees the ordered project digests and generations
on disk. The test rejects a mismatch before launching either process.

On the first boot, application A saves a random value. Guest init stops
A and asks B to save a different value. It restarts A and requires
another reply from the original B process. Guest init then stops B.
A must return its saved value while B is down. After restarting, B
must return its own value. Each replacement keeps the volume owner
and gets a new PID and user namespace. These restarts happen before
the host connects.

On the second boot, the host supplies only the two value digests. Both
applications must return their own saved bytes over private pipes.
The host saves both stops while the jobs still answer status checks,
then requests a clean shutdown.
The first two boots reserve the ports without serving HTTP.

On the third boot, the loopback proxy serves `main.localhost` and
`topic.localhost`. Each application answers one GET. The host accepts
only the random token for that hostname, then checks the saved Ready
record before and after the relay call. The guest and host each compare
the returned value with its digest. An unknown host must get 404.
A crossed token or repeated GET must get 502. The first route must
retire before the second read. Both jobs stay alive until the host
requests shutdown. This tests routing and saved data in a fixed order.
The relay passes each token to the application over its private pipes.

On boots four through six the proxy receives both GETs at once. Each
guest stream acknowledges a fixed read command only after its own
application returns the expected data. The host waits for both
acknowledgements and checks the guest status before it releases any
reply. On the fourth boot both clients must receive their own value.

The fifth boot withdraws the main route while both reads are open.
The sixth boot withdraws the topic route instead. The host saves the
stop before retiring the port. The affected client must get 502.
The other stream returns its value only after the guest observes
cancellation. Both processes stay alive until shutdown. This checks
overlapping requests through the host proxy. The guest jobs use pipes
and have no HTTP listener.

Boots seven and eight check idle sleep, first for main and then topic.
The host holds both GETs inside their own admission gates before the
relay. Neither project may sleep after the 100 ms test interval. The
host releases one GET and polls authenticated guest status three times
through the gate’s Observe method. Those reads must leave the idle
clock alone. The next tick must put only that project to sleep.

The host saves sleep and retires the route. Guest init reaps the job
before reporting one live peer. The other GET stays admitted until
then. It must return its own value while the first job is absent.
The harness schedules these ticks. It does not poll a Docker daemon.

The same port then accepts a new random path. The old path must get
502 and leave the journal asleep. Only the new GET may reserve the
next generation. Guest init reopens the same volume under a new PID
and user namespace. The host waits for a signed two-job status before
releasing the request. A late stop for the old generation must fail.
A manual stop of the replacement must prevent another wake.
Once the peer also becomes idle, the host saves sleep and overrides it
with a manual stop before shutdown. A delayed wake using the earlier
sleep record must fail. The peer job runs until VM shutdown.

Guest init checks the surviving process and its original user namespace
on every status call. Neither wake may change the saved files or leave
a pending write. The ninth boot checks both previous generations on
disk and reads both values again through the proxy.

The `stable` case runs the ordinary `prepare` on the main branch in a
separate state directory. It limits the port range to 20000 through 25999
to avoid the desktop app port. It requires exactly one allocation.
The service, target and published port must match the
saved snapshot. An occupied port must fail the reservation. The test
then uses the same loopback port across all four boots. After shutdown,
it checks for a live listener and tries the allocator's bind probe.
The CLI turns off the idle policy after the last stop.

The other single-checkout cases use `prepare --random-ports` on two
branches of a temporary Git repository, one at a time. The CLI uses a
private home and state directory. Compose renders the pinned API source with Docker
pointing at an absent socket. No daemon or image pull is needed.

The test harness checks each saved snapshot against the checkout, branch,
source, manifest and fixed API profile before reserving a port. It serves
the prepared hostname on loopback and refuses the other branch's hostname.
Each boot must answer its requests and report the prepared project in
inventory. For a single service, the wake gate checks the saved sleep
record before it activates the route. It checks the launch reservation
again when the supervisor claims it. The gate drains that route after
retirement. The gate starts and reaps the private VM launcher. The
launcher owner authenticates the boot and checks service status before
releasing the waiting requests. The harness still builds the guest,
delivers the file and controls sleep, stop
and shutdown. The shared VM tests manage their own launcher.

On `main` and `stable`, the untagged CLI records the API entry and starts a
separate host proxy with `proxy up --host`. Compose discovers the reserved
loopback port through a private Unix socket. For that initial discovery,
the test supplies one gateway row for the listener that stays bound
across boots. Only authenticated guest status can release a request.

After each boot serves its requests, the socket switches to that launch's
inventory. Both `list --json` and `open --print` must query the guest.
The first must report the prepared project and running API. The second
must print the prepared hostname and proxy port. After sleep or stop,
both commands must get a refusal from the same inventory before the
control connection closes. The list reports the backend as unreachable,
and Open refuses to print a URL. Neither command may query the guest.

Once the VM exits and the service port retires, the test checks the
supervisor separately. It serves an empty container list while the saved
project, volume, generation and phase still match. A lookup of the old
container ID must return 404. `TestDormantView` also checks that a stale
record or a closed journal returns 503.

For the initial exit checks, the harness maps each confirmed sleep to a
temporary idle record and removes it after the observation. The
CLI must report a reachable backend and show `sleeping` for the first
three exits and `stopped` for the last one. Without a registered wake
gateway, neither state offers a URL.

Before the fourth boot the test records a fresh entry path. On
`main`, a registered gateway alone must leave the random-port
checkout without a wake URL.

On `stable`, the CLI runs `idle on 1` for the prepared API. The test
supervisor checks the sleeping journal record and mirrors the last
launch's ID and intent in the temporary state directory. With a stale
port file and no watch lock, `proxy reload` must leave the hostname
unrouted. The test then takes the lock and reloads. Only then may
`list --json` and `open --print` offer the wake URL. Both checks must
defer Docker and leave the service port untouched.

The first application GET must carry the project header set by the
proxy. The printed path must reserve the next generation, and the
API must return the last saved value. Manual stop blocks that path
at the journal gate before the service port retires. The CLI then
withholds the URL and a proxy reload must return the route to 404.
The harness controls guest sleep, wake and stop. It stands in for
the watcher and does not wait for the idle timer.

The test then withdraws the route. Compose must retrieve an empty list
during `proxy reload`. The test checks for 404 on the same hostname
and runs `proxy down`. The other cases
use the proxy handler in the test process. This does not change how
`stackfork up` starts a project.

1. Save sleep and force the guest off with its temporary disk mounted.
2. Wake on the same disk. Guest init checks the project marker and previous
   generation before serving requests. Save sleep again and shut down cleanly.
3. Back up the detached disk, restore it to a new file and verify its digest.
   Wake from that file and check the newer generation. Wait for the first
   response. Reject the old launch path, then send 32 reads in order to
   the same ready API. The next request must get 502. Save sleep except
   on `topic`, which loses the launcher while the journal still says ready.
4. Resume on the restored disk through the same hostname. The first GET
   must return the value committed on boot 3. Make 31 more reads and
   reject the next request. Stop manually and check that the value file
   has the same inode and modification time, with no pending write.

On `topic` the test kills its own foreground launcher after the restored
write and reads. It checks the exit signal, withdrawal of the old
inventory and the saved generation. The test supervisor explicitly
reserves one replacement on the original listener. It starts a fresh
VM and authenticates it before sending any request to that service.
The old URL and inventory ID must fail on the replacement. The first
reply timing on this boot excludes launch. The other checkouts still
wake on a request.

The first two boots exercise concurrent cold requests. The last two
use the serial relay profile. On boot 3 the first GET commits once.
On boot 4 guest init closes the write pipe before publishing the read
pipe. Each read checks the saved launch and carries 32 hex characters.
Each 69-byte reply includes that token and the value from the previous
boot. The last exchange requires EOF on both pipes.

After the first read on boot 3, the test pauses for 6.2 seconds and
checks guest status. The HTTP server closes idle connections after five
seconds. Before sending a GET, the client replaces the socket if at
least four seconds have elapsed since the previous request started.
It checks the destination on each new connection and never retries a
failed request. Three spare sockets in the same private namespace cover
the 15-second VM lifetime. Each active exchange still has a one-second
I/O deadline. Timings exclude the pause, CLI build, checkout preparation
and disk copy. The test requires exactly one HTTP socket replacement
on boot 3 and none on boot 4.

Each branch has its own disk and host journal. Guest init stores the project
digest and generation outside the API volume. Only the API job can use
the fixed `/data` mount. Its ext4 owner has a hard limit of 128 KiB and
16 inodes. The mount has `noexec`, `nodev` and `nosuid` set. The rest of
the API root stays read-only. The test harness supplies this mount.
The Compose planner still refuses volume declarations.

On each of the first three boots, the first GET writes its random probe
to a temporary file. The API syncs the file, replaces `/data/value`,
syncs the directory and reads the value back before replying.
On recovery and restore, the API reads the previous value before readiness.
The next GET carries a fresh probe. Its reply
must include the value from the previous boot, even if the first GET has
already replaced it. The host checks that value against its own record.
After shutdown it checks that the original disk and backup still match
their digest.

The `main` and `topic` controls interrupt the VM after a successful write. The
`interrupted-write` case repeats the main checkout on a fresh disk.
After answering the first request, the API syncs eight bytes of another
replacement to `/data/pending` and syncs the directory. It leaves that
file in place and answers the second request. The host then forces the VM
off. On recovery, guest init checks that the eight bytes survived.

Before reporting ready, the API validates `/data/value`. It discards
a leftover staging file only if it is a private regular file owned by
the job, with one link and at most 32 bytes. It syncs the directory after
removal. The recovered API must return the last committed value and
accept another write. The restored API must return that newer value.
Recovery requires a valid committed value. If the first write never reached
rename, the API refuses to start. The test does not cover a stop between
rename and acknowledgement or a power loss on the host.

The `shared-wake` case uses the prepared main checkout and a fresh
disk. The first API process commits the first GET token. Guest init
reaps it and waits for another URL request before launching its
replacement. The new job must have a different PID and user namespace.
It keeps the volume owner and must again hold the only lease.
Guest init closes the write pipe before publishing the read pipe.
The new GET carries a fresh token. Its reply must include the first
token. After stop, guest init checks the file size, inode, modification
time and change time without reading the application data.
The old inventory view must refuse reads while the API sleeps. The new
view must reject the previous ID, and manual stop must withdraw the new
view too. The peer service keeps answering as in the diskless test.

A status request shares the guest connection with the peer. If the
project sleeps during an inventory read, the host cancels queued reads
for that view. It finishes the current status exchange and discards
its result. All those reads return 503. A stalled
exchange still closes the connection after three seconds. Run
`go test -tags enginevm -run '^TestInventorySleep$' ./internal/engine/apple`
on Apple silicon to exercise both cases over a pipe without a VM.

In `interrupted-wake`, guest init kills the replacement after the
startup byte and before the readiness challenge. Both client pipes
stay private. The waiting GET must return 502. The old and interrupted
inventory views must return 503. The peer keeps answering until the
host stops it.

After the VM exits, the host reopens the journal and checks that
generation 4 still says `Starting`. The test returns that exact record
to sleep. A new GET starts generation 5 in a fresh VM on the same disk.
It must read the last confirmed value, reject both earlier URLs and the
old ID, and leave the peer stopped. The test ends with a manual stop. This exercises an
explicit retry after a job failure. It does not simulate host power loss
or add an automatic restart policy.

In `in-place-retry`, generation 4 fails at the same point. The guest
confirms the job has exited. The host retires its route and returns
the exact failed reservation to sleep. A new GET starts generation 5
in the same VM. Both old URLs must return 502 and the new response
must include the original saved value. The host checks the peer on
its original route before sleep, during sleep, after the failure,
before releasing the retry response and after the primary stops.
Guest init checks the original peer process and its user namespace
on status requests. These five reads sample availability within one
boot. Only the primary has a persistent volume.

In `stopped-retry`, the same launch fails. After VM exit, the host
saves a manual stop before retrying with the earlier reservation.
The journal must reject both the retry and a late readiness notice.
On reopen, both projects must stay stopped and refuse a wake. Both
old URLs must return 502 on the retired port.

The relay keeps its fixed test identity. If the source pin fails, check
the sample and its image pin before updating the expected digest in the
checkout test.

## Relay policy

The test host records its active routes, the per-job budget and the
file grant in the private boot image. Before setting up networking or
requesting the sample, guest init checks the entire record against
the built-in test profile. Each job gets half a CPU, 64 MiB of memory
and 32 tasks. Only job 1 of the primary project gets the sample.
The two-project modes require the expected peer and generation.
Other modes reject any peer.

Run the tagged `TestLaunchPolicy` without VM inputs to check invalid
profiles and truncated records. This check assumes a trusted boot
image. The host still checks the pending reservation at delivery.
The supervisor owns the HTTP services. Jobs remain offline.

## Isolated service discovery

On diskless boots, guest init first creates two temporary network
namespaces. Each binds a UDP socket to 127.0.0.1 on port 1053 inside
its own namespace and resolves the same service name to a different
address. A name registered in only one zone must be absent in the
other. After the first listener closes, its client must get a port
error while the second zone still answers.

Guest init runs the Go resolver over each connected UDP client. The
test checks EDNS0 on the wire and the address returned to the caller.
It also checks that an AAAA lookup for an IPv4-only service returns
no address after its peer shuts down.

Each namespace also has a private /32 address on its loopback interface.
Both listen on TCP port 18080 at their own address. A connection to the
other address must fail with no route. A request to the address returned
by DNS must reach the local HTTP service and return its expected body.
The second service must still respond after the first one closes in
the single-project tests.

For relay traffic, guest init binds each admitted route to the fixed
IPv4 address of its own `api` service on TCP port 18080. Before connecting
it checks the project, generation, service and resolved destination.
The supervisor's initial readiness probe runs separately. In the shared
test, each client must reject the other project's route and then reach
its own service on the same socket. No job receives network access.

Run the tagged `TestServiceDestination` without VM inputs to check
incorrect routes, protocols, names, addresses and ports.

Only guest init exchanges these packets. During the cold readiness test
it keeps the second HTTP listener and two client sockets open for the
host probes. The sockets stay in that namespace and close on exec. Jobs
have no network access. The proxy and each project reserve their own host loopback port.

## Cold readiness

Run `go test -tags enginevm -run '^TestColdReadiness$' -count=1 -v ./internal/engine/apple`
with the diskless inputs above. The proxy and service each reserve a temporary
IPv4 loopback port on the Mac. An unknown host, a health check and a
malformed probe must leave the guest off. The first GET for the random test path triggers
one launch. A second GET joins the pending launch. Both wait for authenticated status
with two running jobs. Each request carries a fresh random value.

The host sends only the 32 hexadecimal characters of each probe through
a separate slot on the existing VM connection. A fresh key in the
temporary boot image protects the relay. The guest uses the address
from its own DNS lookup and makes two GET requests to the second HTTP
service. Both GETs must reach the same isolated API job. Each client
must get 200, the label from the image and its own probe. The guest selects
the internal path. It accepts no address, header or HTTP method from
the host.

The host keeps a temporary launch journal. Only the first valid GET
reserves a new generation. The host commits readiness after checking
the guest status and before forwarding either probe. The guest never
receives the journal. Its own volume tests run separately.

The host records sleep before disconnecting the first VM. It reopens
the journal and uses the same port for the second launch. A late
readiness notice must fail. The host records a manual stop before
shutdown. A valid probe must get 502 after each retirement, even while
the port still accepts connections. A stopped peer stays inactive
across both launches.

After both API replies, the host lists and inspects the service through
the experimental Docker handler in memory. Each read requires a fresh
authenticated status. Guest init checks that the API process still runs
the executable in its own root. The two jobs cannot restart during this
test. This check says nothing about application health.

Sleep and stop must make both reads fail before the control link closes.
The second launch must reject the old container ID. The test opens no
Docker API socket and reports no published port for the sample.

`TestAPILoss` checks the running inventory before releasing either
request. After both replies on the first boot, guest init kills the
API and verifies its exit signal. Its peer must keep running. Listing
and inspection must each query the guest and return 503 before sleep.
The next launch must serve both probes and reject the previous ID.
This exercises replacement on wake, without an automatic restart.

Run the tagged test `TestStopPendingWake` to stop a launch while both
clients wait. Both must receive 502 without reaching a service. This
case uses the loopback proxy and journal without starting a VM.

The timer covers the first request through both verified responses.
It excludes building the guest and launcher. This measures a fixed
request and response in the test VM. The lifecycle parser never reads
HTTP data. This test sends two bounded probes per launch. It does not
forward arbitrary application traffic.

## Compose admission for the API fixture

Before opening a port or creating a launch journal, the cold and
two-project tests isolate the saved Compose sample in a temporary
checkout and plan its services. The host requires exactly one `api`
service with the pinned image, TCP target 18080 and the fixture's
resource limits. It uses the planned name for the loopback route and
the planned budget for both jobs. Guest init checks the launch record
and image independently. The checkout path and Compose data stay on
the host. The peer stays outside the Compose plan. In shared wake
tests it runs another copy of the pinned application.

Run the tagged `TestComposeApplication` without a VM to check admission.
A change to the API image requires updating the synthetic Compose
reference, saved rendering and checkout source pin together. The same
applies to the build status image and its files in `testdata/status`.
There is no general Compose launcher or user image support.

## Verified API application

The cold and two-project tests build a second, static Linux arm64 Go
program from `testdata/api`. Use Go 1.26.10. The tagged test embeds one
source file and writes it and a fixed module declaration to a private
directory. The build uses the test toolchain, a fresh home and cache,
a GOMAXPROCS limit of two and a one-minute timeout. It ignores caller
flags, workspaces and user Go settings. Module and toolchain downloads
are disabled. Each launch gets a copy of the same compiled bytes.

This build trusts the host compiler and the bundled source. It provides
no OS sandbox for user builds. Guest init and the Swift launcher still
use the normal host build environment.

Run the tagged `TestApplicationBuild` and `TestApplicationImage` without
VM inputs to check the build, image and rejection cases.
A different build can change both pins.
Review the source, toolchain, config and generated layer before changing
either digest.

The host packs the program and a label into one USTAR layer. The guest
pins the entire OCI manifest, including the digests of the layer and
config. It checks the executable digest separately. It never interprets
commands, permissions or environment settings from image metadata.
Inspection files stay non-executable. The supervisor copies the approved
bytes into a separate read-only base with its trusted bootstrap. Each API
job gets its own overlay on this base, no secret and no socket.
The diskless peer also checks that `/data` is absent.

The bootstrap executes `/api` with only `GOMAXPROCS=1` in its environment.
The shared peer gets `api:peer`. A checkout can select `api:create`,
`api:partial`, `api:resume` or `api:restore`. The job checks its identity,
pipes, filter, capability bounds and mount flags. PID 1 checks the
running executable against the
file in the job root. This fixture cannot run user-supplied images.

## One guest job from the Docker client

`TestDockerGuestJob` connects a real `docker run --rm` to one process in a
disposable VM. The client gets the bytes that the process wrote and its
own exit code. This covers one fixed image. It says nothing about other
images, Compose or general Docker support. `stackfork up` still uses Docker.
To run the same job without the test, use the
[ordinary CLI](#serve-the-job-from-the-ordinary-cli).

You need an Apple silicon Mac, Go 1.26.10, the Swift compiler, the kernel
and module inputs from the start of this page, and the Docker CLI. The
accepted request matches
[Docker CLI 29.8.2](../dockerapi/README.md#what-the-client-can-send).
Docker doesn't need to be running.

1. Run the test from the repository root:

   ```sh
   STACKFORK_VM_INPUTS="$input_dir" go test -race -tags enginevm,enginecli \
     -count=1 -v -run '^TestDockerGuestJob$' ./internal/engine/apple
   ```

2. Check that these three cases pass:

   | Case | What it checks |
   |---|---|
   | `exit` | The client prints both streams byte for byte and exits with 43. One guest starts. The same command again is refused. |
   | `changed_image` | One byte of the layer differs under the approved name. The guest refuses it. The client exits with 125 and writes nothing to stdout. Its stderr has a Docker error that contains `job failed`. |
   | `killed_client` | The client is killed after the launcher starts. The owner gets an error and stops the launcher. |

The client uses a private socket and an empty configuration in a temporary
directory. The test compares the list of its requests, except for pings.
Each case also checks that the launcher has exited and that the boot files
and the socket are gone.

A failed check reports only sizes, counts and exit codes. It never prints a
request, a stream or a private path. `TestDockerJobDiagnostics` makes these
checks fail with synthetic private text and requires that no report has it.

`.harness/check.sh --engine-checkout` runs both tests. The VM check runs
`TestJobImage`, `TestGuestJob` and the exchange tests in `testdata/probe`,
which need no Docker client.

### What runs in the guest

The program is `testdata/job/main.go`. It checks its own isolation, writes
196,615 bytes to stdout and 131,077 bytes to stderr, then exits with 43.
Each stream is larger than a pipe, and the program switches between them.
Reading one stream to its end first would block it.

The image has one layer with one file. `JobPin` covers the manifest and
`JobSHA256` covers the program. The host approves `JobPin` for the client.
Guest init checks both before it can start anything. The API and status
images keep their own pins. No value from the client reaches the guest: no
command, environment, path, address or limit. If a pin check fails, review
the source, the toolchain and the generated layer before you change it.

A boot with a job key has no disk and admits this program once. It refuses
the fixtures, the API and a second run. The job gets the same limits,
namespaces, capability drop and system call filter as the API jobs. Only
its descriptors differ:

- stdin is `/dev/null`.
- stdout and stderr are two separate write-only pipes.
- Descriptor 3 is the readiness pipe. The program closes it before it
  writes any output.

The supervisor reads both pipes from the start of the job. Each stream can
hold 1 MiB. More output, a lost host or the five-second limit stops the
job. Only a job that exits on its own can give a result. A signal or an
out-of-memory kill can't. The supervisor kills what is left in the group,
removes the group and the mounts, and requires both streams to end. It
then checks for cancellation and the time limit again. A run that was
canceled or too late gives no result, even if the job had finished. It
also uses up the boot, even if the job never started.

### How the result reaches the host

The host packs a fresh job key into each boot. Before the control session
starts, it sends a random challenge on the launcher's private connection.
The guest starts the job after it has checked this request. Its one reply
holds the exit code and both streams. An HMAC covers the reply, the
challenge and the image digest. The reply isn't encrypted. Each side
clears its key after one attempt.

The host then checks that no job is running and asks for shutdown on the
usual control session. It releases the result only after the launcher exits
with status zero and the boot files are removed. An error before that point
means that the outcome is unknown. The host never retries the job. Prepare
a new boot for another run.

### Serve the job from the ordinary CLI

`stackfork engine serve-job` offers this job to one Docker client. It is an
experiment for an Apple silicon Mac. You start it by hand, it runs in the
foreground, and it ends after one job. It accepts only the image above. It
doesn't add support for other images, registries, Compose or an engine for your
projects. For the official `hello-world`, use the separate
[`serve-hello`](#run-the-official-hello-world-image) command.

You need Go 1.26.10, the Swift compiler, the `Image` file and five kernel
modules from the start of this page, and Docker CLI 29.8.2. Docker doesn't
need to be running.

1. Build the trusted files from the repository root, at the same revision as
   the CLI. The new directory must not exist yet. The script needs no disk
   formatter in this mode.

   ```sh
   bundle="$(cd "$(mktemp -d)" && pwd -P)/bundle"
   scripts/build-guest-trial.sh --job "$bundle"
   ```

   Expect `verified local job files`.

2. Check the kernel files. Use an absolute path without links.

   ```sh
   "$bundle/stackfork-guest" check-job-inputs -boot-inputs "$input_dir"
   ```

   Expect `verified job boot inputs`.

3. Record the digest of the helper now, before anything else can change it.

   ```sh
   pin="$(shasum -a 256 < "$bundle/stackfork-guest" | cut -d ' ' -f 1)"
   ```

4. Start the endpoint.

   ```sh
   stackfork engine serve-job "$bundle" "$pin" "$input_dir"
   ```

   Expect one line that begins with `unix:///private/tmp/sf-docker-`. The
   command then waits up to two minutes for a client.

5. In a second terminal, give that line to one Docker command. This doesn't
   change your Docker context.

   ```sh
   docker --host unix:///private/tmp/sf-docker-NAME/docker.sock run --rm \
     local.invalid/job@sha256:4d2f7f9b5ed58031a1ec9dc28878583ad3cb5aec398a89bb74917d4bef77e2cf \
     >job.out 2>job.err
   echo $?
   ```

   Expect 43, with 196,615 bytes in `job.out` and 131,077 bytes in `job.err`.

6. Check that the first terminal shows no message and exits with zero.

7. Remove the bundle directory when you finish.

The [command reference](../../../references/commands.md#engine) lists the
messages of a failure. Start the command again for another run.

#### What the command owns

The CLI copies the bundle to a private directory, checks the helper against
your digest and starts only that copy. The helper checks the launcher, guest
init, the job, the image manifest and the kernel files against its embedded
digests, and packs the boot with fresh keys. It opens the socket after that.
A later change to the bundle or the kernel files has no effect on the run.
The command never runs a compiler or Docker, and it uses no network.

Both processes hold the private directories open and know their own files by
device and inode, not by name. They use this identity in three places:

- **Start.** The CLI checks its copy before it starts the helper, and the
  helper checks the boot files before it starts the launcher. Each check also
  reads the contents again. A changed file or directory prevents the start. The
  names are checked once more right after it.
- **Handoff.** The helper sends the identities of the socket and the boot files
  to the CLI on a private connection. The CLI prints the URL only if it finds
  the same files. The helper answers no client before the CLI has printed the
  URL and confirmed it. A client that connects earlier waits.
- **Result and removal.** A result counts only if the boot files are still the
  same after the launcher has exited. Each process deletes only the files that
  it knows, and a directory only if it is empty. A replacement or an extra file
  stays, and the command fails or reports files that were not removed. If one
  of the directories was moved, its known files are deleted there and the empty
  directory stays.

These checks find a change that is still there when they run. They are not a
barrier against another process of the same user. It can change a name between
a check and the system call that uses it. The launcher also opens the kernel
and the archive by path shortly after its start. If the file is put back
before the launcher exits, nobody notices.

The socket is in a new directory of its own that only you can enter. That
directory is the access control. Any process of the same user or of root can
use the socket while it exists. Nothing listens on TCP.

| Step | Limit |
|---|---|
| Copy and check the files, pack the boot and hand it over | 30 seconds from the start of the command, for both processes together |
| Print the URL | 3 seconds. The helper waits up to 10 seconds for the confirmation. |
| Wait for an accepted create | 2 minutes |
| Client setup, run and delivery | The [limits of the job](../dockerapi/README.md#limits-and-failures), and 20 seconds for the VM |
| Request headers, or an idle connection | 5 seconds |
| Send the last replies, then close the connections | 2 seconds each |
| Open connections | 16. The next one is closed. |
| The whole command | 4 minutes, then 15 seconds for the helper to stop |

A system call can't be interrupted, for example a read from a network volume
that no longer answers. The bundle and the kernel files are therefore read
apart from the rest. At the limit or after a signal the command stops waiting
for such a read, removes its files and exits. The abandoned read never writes
anything. Two cases stay outside the limits:

- A call on the private files in `/private/tmp` that blocks. The command waits
  for it, so that no write can follow the removal.
- The end of a process. macOS can keep a process until its last blocked call
  returns, and the command waits for its helper.

On every normal exit, also after a signal, the command waits for the client's
connections, the launcher and the helper before it removes the files.

#### If a process is killed

- **The Docker client.** The helper stops the VM and the command fails.
- **The helper, after the URL.** The CLI removes the socket, the boot files and
  the private copy, and fails. It can't wait for the launcher. The launcher ends
  when its connection closes, or at its own limit of 15 seconds.
- **The helper, before the handoff.** The CLI can't tell who created a socket or
  a boot file, so it leaves them and reports that private files were not
  removed. No guest has started. Remove the `sf-job-*` and `sf-docker-*`
  directories of this run.
- **The CLI.** The helper stops the VM, removes the socket and the boot files
  and exits. A private copy of the bundle stays in `/private/tmp/sf-job-*`.
  Remove it after the helper has exited.
- **Both, or the Mac loses power.** Nothing cleans up. Wait 15 seconds, then
  remove the `sf-job-*` and `sf-docker-*` directories of this run. The boot
  files include the keys of that run, which no other run accepts.

#### Why a temporary socket

The endpoint could have taken the place of Docker's default socket or added
a Docker context. Both change what every other command on the Mac reaches,
and this endpoint can run only one image. A new socket has no effect until
you name it, and removing it restores everything. The cost is that you must
copy the URL, and that each run needs a new one.

The helper serves the socket, not the CLI. The process that owns the VM is
then the one that notices a lost client, and it can clean up after a lost CLI.
The cost is a second process and a private copy of the bundle.

The trusted local build stays outside the CLI. It gives the launcher an ad hoc
signature for this Mac only. Never install or ship it.

To remove the experiment, revert the change that added the command. No saved
state, context or setting depends on it. Decide again when a client must connect
more than once, or when a Docker CLI update changes the accepted request. The
second image, `hello-world`, kept the temporary socket for the same reasons.

#### Check the command

`TestBuiltDockerJob` builds the ordinary executable and the bundle, and runs
the installed Docker client against it. The client gets an empty configuration
and only the private socket. `.harness/check.sh --engine-checkout` runs it, and
also `TestEngineDiagnostics`. That test makes the checks of the command's own
output fail and requires that no report repeats the output.

| Case | What it checks |
|---|---|
| `refused` | Another digest, a linked bundle or one changed file publishes no socket. |
| `exit` | Both streams match, the client exits with 43 and the command with zero. Changes to the source files after the URL have no effect. A second client finds no endpoint. |
| `wrong_image` | The client exits with 125. The right image still runs once. |
| `interrupted_idle`, `interrupted` | A signal before or during the run ends every process and removes the files. |
| `killed_client`, `killed_helper`, `killed_cli` | The behavior described above. |
| `replaced_socket` | A file in place of the socket stays, and the command fails. |
| `replaced_copy`, `replaced_boot` | Another directory in place of a private one stays, and the command fails. The known files are gone from the moved directory. A launcher in the other boot directory never starts. |

`TestDockerJobEndpoint` runs the same endpoint with a function in place of the
VM. It repeats a delivery of 2 MiB ten times and stops a client that no longer
reads. The VM check runs the tests that need no Docker client: `TestJobHelper`,
`TestJobBootIdentity`, `TestJobArchive`, `TestJobCommand*`, `TestJobFiles*` and
the endpoint tests. `TestJobCommandBudget` uses a pipe that never answers in
place of a stalled volume. `--engine-standalone` runs none of the tests that
need a Docker client.

### Run the official hello-world image

`stackfork engine serve-hello` lets one `docker run --rm hello-world` run the
official linux/arm64 program in the same disposable VM. It is a separate command
from `serve-job`, and just as experimental. It accepts one published version of
one image. It adds no pull, tag, registry, other image or Compose support, and
Docker stays the default for everything else.

You need what [`serve-job`](#serve-the-job-from-the-ordinary-cli) needs, and the
three files of the image. Stackfork doesn't include or download them. Get them
from a source that you trust, and put them in one directory. Each file name is
the SHA-256 of the file:

| File | Name | Bytes |
|---|---|---|
| OCI manifest | `5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e` | 1,027 |
| Config | `eb84fdc6f2a3a064445bb2a2fbc89c515666c428d6c96b6ab68a4cd218819688` | 592 |
| Gzip layer | `58dee6a49ef1c01bb8a00180d70f55b3527c8e7326a05b3c5135c4ff60cfb6d6` | 3,149 |

This is the directory `blobs/sha256` of an OCI image layout. Other files in it
don't matter.

1. Do steps 1 to 3 of [`serve-job`](#serve-the-job-from-the-ordinary-cli). The
   bundle is the same one. Build it from the same revision as the CLI.

2. Start the endpoint. Use an absolute path without links for `blobs`.

   ```sh
   stackfork engine serve-hello "$bundle" "$pin" "$input_dir" "$blobs"
   ```

   Expect one line that begins with `unix:///private/tmp/sf-docker-`.

3. In a second terminal, give that line to one Docker command.

   ```sh
   docker --host unix:///private/tmp/sf-docker-NAME/docker.sock run --rm hello-world \
     >hello.out 2>hello.err
   echo $?
   ```

   Expect 0 and an empty `hello.err`.

4. Check the output against the text in the published program.

   ```sh
   shasum -a 256 hello.out
   ```

   Expect 809 bytes with the SHA-256
   `7bce749d59f2b75c11e17eba9800368c865c54730a4c8111256993364e8d386c`.

5. Check that the first terminal shows no message and exits with zero.

The command never changes your own Docker configuration.

#### Run it without `--host`

To run `docker run --rm hello-world` itself, use these steps in place of step 3.
A new context isn't selected until `docker context use`, and `DOCKER_HOST`
overrides a selected one. The script below therefore ignores your environment
and Docker configuration. It selects a context in a private configuration, and
checks its name and socket before the run.

1. In a second terminal, save the exact line from the first one.

   ```sh
   endpoint=unix:///private/tmp/sf-docker-NAME/docker.sock
   ```

2. Run the command with the private context.

   ```sh
   env -i PATH="$PATH" DOCKER_CLI_HINTS=false /bin/sh -euc '
     fail() { echo "$1" >&2; exit 1; }
     case "$1" in
       unix:///private/tmp/sf-docker-[0-9]*/docker.sock) ;;
       *) fail "Use the exact line from the first terminal." ;;
     esac
     private="$(mktemp -d /private/tmp/sf-client.XXXXXX)"
     trap "rm -rf \"$private\"" EXIT
     export HOME="$private" DOCKER_CONFIG="$private/config"
     mkdir "$DOCKER_CONFIG"
     docker context create stackfork --docker "host=$1"
     docker context use stackfork
     [ "$(docker context show)" = stackfork ] || fail "Another context is selected."
     [ "$(docker context inspect stackfork --format "{{.Endpoints.docker.Host}}")" = "$1" ] ||
       fail "The context has another socket."
     docker run --rm hello-world >hello.out 2>hello.err
   ' sh "$endpoint"
   echo $?
   ```

   Expect 0 and an empty `hello.err`. If a check fails, the script stops before
   the run with a nonzero status. Otherwise the status is the one of `docker run`.
   In both cases it removes only its private configuration.

3. Continue with step 4 above.

#### What is checked

- **The request.** Docker CLI 29.8.2 sends the image as `hello-world`. The
  endpoint compares the whole request with that literal name. It refuses
  `hello-world:latest`, a registry, a digest, a command and every option, and
  stays available. The name chooses nothing. The digests are in the helper and
  in guest init.
- **The files.** The helper reads each file once, up to 64 KiB. It refuses a link
  in any part of the path, a pipe and a file that doesn't match its name. Only
  the bytes that it checked go into the boot, under fixed names. No path from
  the host goes in.
- **The image, in the guest.** Guest init checks the manifest, config, platform,
  layer and expanded layer again. The layer must have one regular file, `hello`,
  with the approved SHA-256. The supervisor writes those bytes to a read-only
  root. Init never takes a command from the config. The approved config has the
  command `/hello`, the root directory and one `PATH`, and the bootstrap uses
  exactly these.
- **The result.** The exchange with the guest covers the digest of this image, so
  a guest for the test job can't answer for it. The rest is the same as for
  [the test job](#how-the-result-reaches-the-host), with the same limits.

#### How a start is proved

The test job writes a byte to descriptor 3 when it starts. The official program
knows nothing about that and must stay unchanged. The bootstrap can fail before
or in the exec, and its messages and exit status can look like those of a real
program. A run counts only if all three of these are true:

1. Descriptor 3 closes without any byte, within the same second that the test
   job has. The bootstrap marks it to close on exec, so the program never
   inherits it. A failed bootstrap closes it too, so this alone proves nothing.
2. The process has ended and the kernel's name for it is `hello`. The kernel sets
   this name in the exec, after the point where the old program can still return.
   The bootstrap runs as `init` and never renames itself. The supervisor reads
   the name after the exit and before the wait, so a very short run can't escape
   the check.
3. The process exited on its own. If the exec fails after the name is set, the
   kernel ends the process with a signal, and a signal gives no result.

The other two paths didn't change. The test job must still send its byte.

#### Decision

- **Context.** The first external image must run without a change to the program,
  and without a way to approve content by its name.
- **Decision.** Use a fixed image in a separate command. The user supplies the
  files, and the build supplies the digests.
- **Alternatives.** Options for `serve-job` or a wider matcher for references
  would make the existing check depend on what a caller types. Accepting any
  digest from the command line would run programs that nobody reviewed. A wrapper
  that sends the start byte would no longer run the published command. Two bytes
  from the bootstrap around the exec would trust the bootstrap to report its own
  failure. Tracing the exec would prove as much as the name, but the supervisor
  would need a second way to wait for its child.
- **Consequences.** A new version of the image needs a reviewed change of the four
  digests in `guest/hello.go`. The program runs as user 1001 with a read-only
  root, no network and the system call filter of the test job. Docker would run
  it as root with a network. This program uses neither. Another image needs its
  own decision.
- **Rollback.** Stop the command and use Docker as before. To remove the
  experiment, revert the change that added it. No saved state, context or setting
  depends on it.

#### Check hello-world

The repository doesn't have the official image, so no check in it runs that
image. The tests assemble a small static program with a layer of the same form,
and link a guest and a helper with its digests. The CLI is the ordinary one,
because it has no image digest. The build script links the official digests.

| Test | What it checks |
|---|---|
| `TestHelloFiles` | Changed, missing, large and linked files, pipes and other paths are refused. A file that grows after it was opened is refused too, and the copy stays within its limit. |
| `TestHelloImage`, `TestJobHelper/hello_inputs` | The real loader and the real helper refuse other images, also under the approved names. |
| `TestGuestHello` | Real output and exit status, including a silent program and one that exits with 2 like a failed bootstrap. The program finds descriptor 3 closed. A text file, a missing interpreter, another architecture, a crash, an endless program and a cancellation give no result. |
| `TestHelloCommand` | What the CLI asks the helper for. |
| `TestDockerHello` | The literal request of the installed client, with a function in place of the program. |
| `TestBuiltDockerHello` | The ordinary executable and the installed client together, with other requests, a failed exec, a signal and a killed client. |

`--engine-vm` runs the first four rows, `--engine-cli` runs `TestDockerHello` and
`--engine-checkout` runs `TestBuiltDockerHello`. For evidence about the official
image, follow the steps above.

## Two projects on one connection

Run the tagged test `TestSharedProjects` with the diskless inputs.
Guest init keeps one HTTP client and listener in each namespace. Both
projects call their service `api`. Each project has its own launch
generation and one request on the shared connection.

The first request to `first.localhost` starts the guest. The first
service closes before its reply reaches the host. The host retires
that route and checks that another request gets 502 without entering
the handler. A request to `api.localhost` must still reach the second
service and return the job's label and a fresh random probe. Status
checks continue over the same connection. After restarting the VM,
the host rejects a delayed retirement from the previous launch.

After the API job signals startup, guest init sends a fresh random
token on a dedicated pair of pipes. The API must read its label and
return the expected reply within one second. Only then does guest
init publish the two client slots. This checks readiness once at
startup. It provides no ongoing health status.

In the diskless tests, the startup check and each client exchange
have a separate request pipe for one 32-character hexadecimal token and a response pipe for
`api:` followed by that token. The job reads the label from its
read-only image. Both ends check the frame and require EOF. The
supervisor closes that pair on cancellation or after one second.
The job has no network handle, secret or volume. Guest init owns the
HTTP listener and handles readiness.

`TestColdReadiness` uses both pairs concurrently. `TestSharedProjects`
cancels the first exchange before sending a token, checks that it
cannot reuse those pipes, then uses the other pair for the primary
service. The peer project never gets access to either pair.

Run `TestStopSharedResponse` with the same inputs to retire a project
while its service is sending a response. A request to `api.localhost`
wakes the primary. The host explicitly starts the peer. Both launches
use the same temporary journal. Once the relay receives four of eight
bytes, the host records sleep on the first boot and a manual stop on
the second. The host keeps the prefix in the relay and closes the
upstream connection. The proxy must return 502.
The guest must see the interrupted read and close the primary listener
before `first.localhost` can return its own probe. The host checks the
peer's saved generation and continues to query guest status.

Run `TestRetireProjectSeries` to check socket replacement and reuse. On each
boot the primary sends two successive GETs to the isolated API job,
one per pipe pair. A delayed retirement for an older generation must
leave the second GET intact. The peer cannot use its route yet.

On the first boot the host waits 6.2 seconds between GETs. The guest
must replace the socket once. The host then saves sleep and cancels the
series. On the second boot all three requests must use one connection.
Guest init holds the third response after four bytes.
The next authenticated status waits for the guest client
to read that prefix. The host then saves a manual stop. The pending
request must get 502 and the guest handler must observe the disconnect.
On both boots the primary listener must close before the peer replies.
Status checks continue on the same control connection.

These tests assign the projects in advance. They run fixed workloads
and keep the route table unchanged for the life of the connection.

## Wake one project in the running guest

Run `TestSharedWake` with the diskless inputs or use the full
`.harness/check.sh --engine-vm` check. The test uses one VM, one
authenticated connection and two loopback hostnames.

1. The first GET starts the VM and reaches the isolated API. The host
   holds its reply for at least 100 ms. The peer must answer and the
   idle check must refuse sleep while the request is active. After
   the reply, the host checks every 20 ms until the API has been idle
   for 100 ms. Status and inventory reads do not extend that interval.
   The host saves sleep and drains the port. Guest init kills and reaps
   the API, removes its mounts and releases its budget. The host polls
   status during sleep and manual stop. Guest init handles status in
   the same loop as job changes and requires a sample after each reap
   before acknowledging retirement. Each sample must show one or two
   running jobs and nonzero memory usage.
2. The peer answers before sleep, after cleanup but before the sleep
   acknowledgement, and while the API is asleep. Guest init owns the
   HTTP sockets in separate network namespaces. A second instance of
   the pinned program answers through a private pipe. Its replies must
   start with `peer:` and echo the request token. A crossed route must
   fail before either service dials its destination.
3. The next valid GET reserves a new generation on the same port.
   Guest init launches the same verified API with new pipes, PID and
   user ID. The old path, relay route and delayed stop must fail.
4. The peer answers after wake and again after manual stop. The host
   checks the saved stop after shutdown. The guest reports two jobs
   before sleep, one during sleep, two after wake and one after stop.
5. The host saves a separate stop for the peer and retires its port.
   Guest init kills and reaps the peer. Only then may status report
   zero jobs, with nonzero memory use, before the VM shuts down.

The log includes HTTP times and guest memory use. The short interval
belongs to the test. Manual stop remains explicit. The private
HTTP listeners stay up while the API process is absent. The only extra
relay messages are the fixed sleep, wake and stop exchanges.
The marker job exits before the peer starts. Neither application
receives that marker. The peer gets five read exchanges, an independent
startup check and no volume. The host checks that a stopped peer URL
returns 502.

## Host suspension

Run the tagged test `TestHostSuspend` with the diskless inputs. It
changes a sampled wake timestamp while a response is pending. The old
connection must fail and the client must get 502 before the host
closes the control client or asks for status. The next boot uses
the same loopback port with new keys. The test never suspends the Mac.

The relay fixtures compare the kernel sleep and wake timestamps on
admission, before writing and after receiving bytes. A change or read
failure revokes the boot and interrupts any pending wake. Detection
occurs at the next check. There is no background polling. The checks
cannot recall bytes already sent or detect a restored host snapshot
with identical timestamps and memory.

Run `TestPowerBoundary` and `TestPowerTimestamp` to check late bytes,
unreadable timestamps and padding. The journal tests use pipes.
`TestSuspendDuringProof` interrupts a blocked file offer and checks
that retirement waits for it to finish. `TestWakeFileAdmission`
covers suspension after the proof arrives.
A pending launch keeps its saved intent for recovery. A host suspend
does not request project sleep or a manual stop.

## Shutdown during a response

Run the tagged test `TestInterruptedResponse` with the same diskless
inputs. The first guest handler promises eight bytes and flushes four.
The second request can finish only after the guest client reads those
four bytes. The host checks status while the first request is pending.
It then drops the connection on the first boot and requests shutdown
on the second.

The interrupted request must return 502. The guest must observe a
cancelled read and a client disconnect before it closes the HTTP server.
A complete body, early EOF or read timeout fails the test. The partial
body stays in the guest. This mode sends only complete probes.

## Shutdown during an upload

Run `TestInterruptedUpload` with the same inputs. A boot flag selects
this case. The guest client sends four of eight declared bytes in a
fixed POST. The server reads the prefix before the other call can
finish. On shutdown the server must report an unexpected end of input
without receiving another byte. The client must receive no response.

The guest creates the POST internally. No upload bytes cross the VM
boundary and the service writes nothing to disk.

## Client disconnect and HTTP streams

Run the tagged tests `TestClientDisconnect` and `TestGuestHTTPStream`
with the same diskless inputs. Each test starts with two requests to
the loopback proxy. Both requests share one launch.

In the disconnect test the client reads four bytes from the first
response and closes it. The proxy closes its upstream connection.
The host cancels that request through the relay. The guest HTTP server
must observe the disconnect before the second request can finish.
Status checks continue on the same connection before shutdown.

The stream test sends two synthetic POST requests. Each body has 32
chunks of 66 bytes. The guest checks the order and request token.
It constructs its own POST to the private service. The service checks
the body again and returns the chunks in reverse order. Each host
client checks its own response through EOF.

The boot configuration selects the method and endpoint. The relay
waits for each chunk to be consumed. Only the fixed test data crosses
the VM boundary. Jobs stay offline. These tests do not cover arbitrary
HTTP bodies or full duplex traffic.

Run `TestUploadDisconnect` to interrupt a POST through the same proxy.
The host client sends four of eight bytes and waits until the guest
service reads them. It then closes its socket. The host must detect
the incomplete request. The guest must observe cancellation and an
unexpected end of input before the second request can finish.

## Private file mount

On diskless and single-checkout boots the host sends a public test
marker over the existing vsock before the status handshake. The guest requests it once for a
fixed job. A separate per-boot key authenticates the random challenge
and scope with HMAC-SHA256. The host accepts only that scope and replies
with a fixed-size AES-GCM packet under a third key. The guest must
reject a second delivery of the same packet. The paired volume and
volume recovery tests skip this step.
The status and shutdown protocol stays unchanged.

On relay boots the host and guest use the primary project's identity
and generation. Control-only boots use a fixed test identity. No
request field selects the project. On a journal-backed boot the host
checks the saved launch after verifying the proof. Only the matching
starting record can authorize the sample. The guest has no journal
access. A stop after authorization cannot recall an admitted file.
The supervisor must still tear down the guest.

Guest init gives one job the marker at
`/run/secrets/sample`. The file lives on a separate tmpfs with swap
disabled. The job sees a read-only bind mount with `nodev`, `nosuid`
and `noexec`. The test checks file ownership, mode and contents. Other
jobs must see no file. The supervisor clears the input buffer on return
and unlinks the file during cleanup, including after a failed launch.

Run the tagged test `TestFileDelivery` to check truncated messages,
mismatched identities, incorrect keys and damaged messages in memory.
Run `TestWakeFileAdmission` to check cancellation, a superseded launch,
a closed journal and a manual stop before delivery.
The fixture has one trusted launch and no credential lookup or general
authorization policy. The boot image holds the temporary keys. This
cannot protect a compromised guest, prevent an authorized reader from
copying the file or guarantee secure erasure.

## Guest processes

Use the same inputs to run both shutdown paths.

1. Run the command above with the full package. The guest starts only built-in test processes.
2. Check that both tests pass. One sends an authenticated shutdown. The other closes the host connection.
3. To repeat the checks, set `-count=3`. Each test boots a fresh VM.

PID 1 requires cgroup v2 CPU, memory and task controllers. It reserves
1,500 millicores, 384 MiB and 128 tasks for the entire fixture pool.
Each child starts in its own group with 500 millicores, 64 MiB and 32 tasks.
PID 1 checks the live peers' limits, capabilities and credentials through
the guest's own proc and cgroup mounts. An invalid launch must leave no group behind.
An early exit must also remove an orphan.

The host expects two supervised children during status checks. One exits
on SIGTERM. The other requires forced cleanup after the grace period.
Both tests wait for the guest to reap every child, remove the groups and
power off. If the kernel lacks a required controller, the test fails.

Before the status checks, a third process tries to use 96 MiB
under its 64 MiB limit. The kernel must report an out-of-memory kill
in that group. Both peers must survive.

Each fixture has its own user, mount, network, IPC and UTS namespaces.
Inside the job, UID and GID 1001 map to a unique unprivileged owner
in the guest. The supervisor checks both mappings and the outer
credentials. Neither mapping includes root. The guest sets no_new_privs
before launch. Each child checks that it has no supplementary groups.

Each job runs with a private OverlayFS root and working directory.
The read-only lower layer contains the built-in program and a sample
file. The host builds a synthetic OCI image with one USTAR layer and
packs its three blobs into the initramfs. The guest pins the manifest
independently, verifies the image and reads only the sample bytes. It
damages the cached layer and requires a second inspection to fail before
it removes the cache and scratch space. No image executable, path or
permission is applied to a job. Changing the fixture requires reviewing
the layer and manifest digests in the guest.

Each job gets 8 MiB of temporary storage for changes. The
test checks that two concurrent edits stay separate and that cleanup
can resume after an open file blocks an unmount. The jobs have no
proc, sysfs or device tree.

Before each fork, PID 1 creates a private mount namespace on a
disposable thread. It detaches the other jobs' mount trees there and
checks the thread's mount table before the child enters its own root.
The test leaves an extra mount in the jobs directory. Launch must fail
and release the new root and cgroup. A failed fork with two peers must
leave both roots mounted for PID 1.

A fixture fills its writable layer and exits while two peers keep
running. The test requires the write to hit the space limit and at
least 5 MiB of shared memory to return within one second of the stop
request. The margin allows for kernel accounting and concurrent writes.

Each job starts as PID 1 in its own PID namespace. The guest supervisor
can signal it by its outer PID. The pressure fixture must see neither
peer at its outer PID. The kernel tears down the namespace and remaining
descendants when the job leader exits. A general workload would have to
handle signals and reap its own children while running. These fixtures
do not establish that arbitrary programs can serve as init.

The supervisor keeps its VM socket. Each job starts in a trusted Go
bootstrap under its final user and group IDs. Only the bootstrap receives
`CAP_SETPCAP` in the job's user namespace. It drops every capability from
the bounding set on every thread, then clears the remaining sets. The
bootstrap refuses an unexpected capability range. It checks the
standard streams and the readiness pipe. Each job running the API also
keeps three pairs of pipes at descriptors 4 through 9. It checks their
directions before and after exec. The bootstrap marks higher descriptors
close-on-exec and installs a seccomp filter across its threads. It then
replaces itself with the fixture or the pinned API program. The job stays in its cgroup
and keeps its PID.

The arm64 filter allows the calls used by these Go fixtures and returns
`EPERM` for other calls. It checks the exact flags for Go runtime threads
and the child launched by `ForkExec`. The only permitted `prctl` queries
read the filter mode and the capability bounding set. A change to the
Go toolchain may require updating the list.

The fixture checks the filter and empty bounding set at entry and again
in a descendant. The checks cover device operations, namespace changes,
sockets, io_uring, pidfd_getfd and a call outside the list. The root needs
`nodev` and `nosuid` set. A deliberately duplicated pipe descriptor must
disappear on exec. For each thread of both live peers, PID 1 checks
the filter mode, `no_new_privs` and all five empty capability sets.

Before creating a job, PID 1 attaches a Linux cgroup device program
that denies new device opens and device node creation. The job keeps
the standard descriptors that PID 1 opened on the null device. PID 1
checks the program count on both live job cgroups. The test requires
Linux arm64 with support for the cgroup device hook. If the program
cannot load or attach, the job cannot start.

Only the built-in fixtures and the pinned API program may run. Seccomp allows file access
and exec inside each job's root. It does not validate program paths.
The control protocol has no launch operation.

## Volume recovery

The optional recovery test needs a trusted local `mke2fs` executable
and the eight additional uncompressed modules in `volume_darwin_arm64_test.go`.
Use the same kernel package as above. The test formats a new 32 MiB file
in its private directory. It accepts no existing disk path. Only the
Linux guest mounts the filesystem.

1. Set `STACKFORK_VM_INPUTS` to the directory with the kernel and modules.
2. Set `STACKFORK_VM_MKE2FS` to the absolute path of the trusted tool.
3. Run `go test -tags enginevm -run '^TestGuestVolumeRecovery$' -count=1 -v ./internal/engine/apple`.
   Check for interrupt, recover, verify and restore. The test skips if the tool variable is unset.

The first VM writes two independent values to ext4. It syncs a replacement
file, then the launcher forcibly stops the VM before the rename. The second
VM checks the last committed values and the interrupted write. It removes
the incomplete replacement and commits a new one. After a clean shutdown,
the host saves a verified copy of the detached disk. The third VM checks
the original values and advances its launch records.

The fourth VM boots a new disk restored from the backup. It must see the
generation saved before the third boot, both retained values and the
sleep and stop records. The test checks the original disk and backup
again after the fourth VM exits. It removes all three files at the end.
This exercises guest interruption. It does not simulate loss of power
to the host.

The guest keeps a private launch record for each project outside its
data mount. The first boot records one ready job. It leaves the second
job in the starting state to simulate a lost readiness update. Recovery
checks both owners and assigns new generations before either job starts.
A late notification from the first boot must fail.

Before a clean shutdown the supervisor records sleep for one project and
a manual stop for the other. The next boot checks that both stay inactive.
It exhausts the inodes on the disposable disk and the data blocks on a
separate one-page tmpfs. Both failed updates must preserve the last
committed record. This boot frees the test allocations before the
wake check.

On both the original and restored disks the supervisor simulates a
wake request for each project. Only the sleeping project
can start. The stopped project must keep its exact record until the
supervisor explicitly starts it to verify the data.

Each of the two long-running fixtures gets one directory on that disk,
mounted at `/data` with `noexec`, `nosuid` and `nodev`. The fixtures write
as different unprivileged users. Their IDs stay with the volumes even
when the recovery boot starts the fixtures in reverse order. The supervisor
holds an exclusive directory lock until it removes the mount. The test
requires a second attachment to fail and checks that a failed launch
releases the lock.

The two directories share one ext4 filesystem. Each owner has a hard
limit of 128 KiB and 16 inodes. The supervisor sets these limits on the
first boot and checks them on every boot. Each unprivileged job must hit
both limits with a quota error. The first job leaves its block allocation
in place across the forced stop. The second job must still write to its
own volume before the first job frees that allocation on recovery.

These are per-user quotas. They work here because one stable user owns
each volume. They do not reserve space or cover shared owners. No host
shares or user-selected paths are attached.

## PostgreSQL storage trial

With the same kernel, modules and formatter, run
`go test -tags enginevm -run '^TestPostgresDisk$' -count=1 -v ./internal/engine/apple`.
Allow space for three 512 MiB images and the ramdisk. Look for
`original row matched and removed` and `restored row matched and removed`.
All five boots must unmount the disk and shut down. The test skips
without `STACKFORK_VM_MKE2FS`.

The 32 MiB recovery fixture deliberately runs out of space. To keep that
test useful, the storage trial formats a separate 512 MiB ext4 image with
16,384 inodes and its own device serial. Each of two owners has a hard
limit of 192 MiB and 4,096 inodes. This leaves room for the journal and
supervisor records. Quotas cap usage without reserving space.

The host makes a random identity for the disk. The guest binds each
recovery record to that identity, the owner, the storage profile and the
pinned PostgreSQL manifest. The trial uses five fresh guests.

1. Create both volumes and their owner records. Discard a failed creation.
2. Reopen the first volume. A simulated server stores a random row.
   A second server in the same job must read it back. After shutdown,
   the host copies the disk and keeps the row and disk digests separately.
3. Change one bit of the disk identity. The guest must reject it before
   starting a job.
4. Read the row from the original disk and delete it. The host checks
   the returned digest against the writer's digest.
5. Restore the backup to a fresh image. Read and delete the same row.
   Check both the retired original and the backup for changes.

The reader build cannot issue a replacement write. Each simulated
client connects over a private Unix socket. Each end checks that the
peer has user and group ID 1001 and a different process ID greater than one.

Two unprivileged Go processes each write a different value at the same
path in their own data mount. On reopen they read the values back. Both
processes must also create and attach a System V shared memory segment
using the same exclusive key at the same time. A shared IPC namespace
would make the second creation fail. Each process detaches and removes
its segment before exit.

The supervisor admits each storage probe only for its own volume and
the current phase. A job name alone could otherwise select the shared
memory permissions on the wrong volume. The guest checks admission
before it allocates a job. A second attachment must still fail while
the first job holds the lease.

Database setup needs to start a child and wait for its exit. On the
first boot, a fixed Go probe runs once on volume A. Its child opens a
private `/dev/null`, writes a marker and syncs the volume directory.
The parent waits for that child. The supervisor checks both output
streams and releases the volume before the owner checks start. An error
ends the trial. Discard the disk after a failure.

The regular job interface stays diskless. A separate setup operation
fixes the volume and program so a caller cannot select another owner
or supply a command. On creation and reopen, only A can see the marker.

Four unprivileged checks run without a data mount on creation only.
They cover the ordinary fixture, the PostgreSQL version check, a probe
name with an extra suffix and a private null device. All four must deny
the wait operation and the shared memory calls that the two owners use.

The test uses a trusted disposable disk and starts no database.
It exercises no SQL or database recovery.
