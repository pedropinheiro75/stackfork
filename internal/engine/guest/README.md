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
