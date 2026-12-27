# One recorded build result

This package defines the record and reply for an experimental guest
application. The VM tests launch it on Apple silicon. So do the local
[status helper](../apple/README.md#store-one-build-status-record) and the
normal CLI, which runs that helper for `stackfork doctor` with
`--guest-status-create`, `--guest-status-read` or `--guest-status-serve`.
The caller supplies the revision, build number and result. The service
does not run a build or verify the revision.

## Record

The record occupies 16 bytes, encoded as 32 lowercase hexadecimal
characters with no newline. Offsets below refer to the decoded bytes.

| Offset | Field | Accepted values |
| --- | --- | --- |
| 0 | Version | 1 |
| 1 | Result | 1 for passed, 2 for failed |
| 2–7 | Short revision | Six bytes with at least one nonzero byte |
| 8–11 | Build number | Positive unsigned 32-bit integer, big endian |
| 12–15 | Reserved | All zero |

For example, `01011a2b3c4d5e6f0000008000000000` records a pass for
revision `1a2b3c4d5e6f`, build 128.

To get this encoding from the three fields, use
[`stackfork doctor --guest-status-record`](../apple/README.md#prepare-a-record-from-its-fields).

## Reply

`Reply` takes a request of 32 lowercase hexadecimal characters and a
record. Each reply uses one 110-byte frame. The JSON fields appear in
this order, with no spaces between fields.

```json
{"request":"0123456789abcdef0123456789abcdef","revision":"1a2b3c4d5e6f","build":128,"result":"passed"}
```

Spaces after the closing brace bring the body to 109 bytes. A single
line feed ends the frame. This example takes seven spaces. `ParseReply`
checks the request and the exact encoding. The caller must also compare
the result with the expected record or its saved digest.

## Store on Linux and macOS

Use a dedicated, trusted directory with a physical absolute path.
The caller must hold exclusive access to the directory and keep its
ancestors stable throughout each operation. Set `UID` and `GID` to the
expected owner and group of the files.

1. Call `Create` once on a fresh volume. It writes and syncs `pending`,
   renames it to `value`, syncs the directory and checks the saved record.
2. If the reply is lost, treat the outcome as unknown. Never retry the
   write. Call `Recover` with exclusive access after the writer exits.
   It requires a valid `value` before it can remove a private `pending`
   file of at most 32 bytes. A lone staging file stays in place.
3. Call `Open` for later reads. It reads only `value`. Both files must
   be regular files with one link, mode `0600` and the expected ownership.
   Use a fresh volume to record a different result.

Run `go test ./internal/engine/buildstatus` to check the literal records,
reply frames and refusal cases. The storage tests use temporary directories
on Linux and macOS. They do not boot a guest.

## Pipe operations

The launcher selects one operation and holds the volume lease for the
whole call to `Store.Serve`. The directory must have mode `0700` and
the expected owner and group. The launcher sets deadlines and closes
both pipes when the call ends.

| Operation | Input | Reply |
| --- | --- | --- |
| `create` | One record followed by EOF | The saved result with the record itself as the request |
| `read` | One 32-character lowercase hex request followed by EOF | The saved result with this request |
| `series` | 1 to 32 such requests, concatenated | One frame per request |

For a series, send a fresh request and read its 110-byte reply before
sending the next request. Close the input after sending request 32,
before reading its reply. To stop earlier, close the input between
requests. A malformed request ends the exchange. Earlier replies may
already have reached the reader.

Both read operations load the committed result once and leave any
staging file alone. After a lost create reply, end the writer before
checking the volume. If only a staging file remains, keep the volume
for inspection and use a fresh one for the next build.

The Linux fixture in `testdata/stdio` takes just the operation name.
It reads standard input and writes frames to standard output. Run it
only in an isolated test container as UID and GID 1001 with a dedicated
volume at `/data`. A nonzero exit leaves the outcome of a write unknown.
The VM and CLI do not launch this fixture.

## Supervisor checks

The supervisor checks the protocol in local tests and in the VM. Give
`guest.NewStatusProbe` a separate pair of pipe ends for each operation.
Choose the operation before sending any bytes. For readiness, send a
fresh 32-character lowercase hex challenge and expect `status:` followed
by that same challenge. For create and both read operations, supply the
expected build record from a trusted source. The probe checks the whole
reply against that record and the request. It refuses to send a different
record on the create pipe. Wait for the create reply before sending
the first read. On later boots the supervisor closes the write slot
before launch.

Each exchange has a one-second deadline. A single exchange and the
last read in a series require EOF after the reply. An error closes the
pipes. Discard the session after an error and check the volume before
drawing any conclusion about a write.

Run `go test ./internal/engine/guest ./internal/engine/apple/testdata/status`
on macOS or Linux to exercise the supervisor and program together using
local pipes and a temporary directory. This does not launch the program
in a VM.
