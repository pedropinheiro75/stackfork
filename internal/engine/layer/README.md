# Inspect a verified layer

Use `Stage` only for a local, uncompressed layer whose diff ID is already
trusted. Supply a private scratch parent. Keep it separate from user
checkouts, the image cache and mounted volumes.

1. Pass the stream and the raw SHA-256 diff ID to `Stage`.
2. Inspect only the directory returned on success. The function verifies
   the digest again before returning the path.
3. Remove that directory after inspection. A failed import cleans up its
   own scratch files. A crash can leave an incomplete directory. Never
   treat a directory found on disk as a successful import.

The reader accepts plain USTAR files and directories with exactly two
terminal blocks. It limits a stream to 256 MiB and a file to 64 MiB.
It allows 8,192 entries, 16,384 filesystem objects and 32 path components.
It rejects links, devices, extended headers, whiteouts and special modes.
On Unix, files get mode 0600 and directories get 0700, subject to umask.

This is an inspection copy. Do not run its contents. The reader does
not restore ownership, apply layers, mount filesystems or create a
container. Cancellation takes effect between local reads.

Run `go test -race ./internal/engine/layer` with no Docker daemon or
external images. Tests use synthetic archives in temporary directories.
