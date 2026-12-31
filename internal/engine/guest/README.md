# PostgreSQL files for the Linux guest

`StagePostgresBase` prepares a private directory for experiments. It accepts
one local OCI manifest for Linux arm64. The single layer contains 516 regular
files selected from Debian trixie on 2026-11-21, including PostgreSQL
17.12-0+deb13u1. The repository ships neither the layer nor a downloader.

The image inspector owns its temporary files. Copying them takes extra
space but lets the inspector discard its tree before the caller receives
anything. The manifest pin covers the original blobs. A separate SHA-256
pin covers the copied file set. Its input is a compact JSON object sorted
by relative path, with lowercase SHA-256 hex strings as values. Changing
the selection requires reviewing both pins. The guest supplies its own
`passwd` and `group` records after this check.

Keep both parents private, stable and separate from the input and all data
volumes. Remove the returned directory after use. Never pick a directory
by scanning the parent after a crash. The files have mode 0444. This step
does not mount a read-only filesystem, run PostgreSQL or change the CLI.

Run `go test ./internal/engine/guest -run TestPostgresBase` on Linux or
macOS to check copying, ownership and rejection with synthetic blobs.
