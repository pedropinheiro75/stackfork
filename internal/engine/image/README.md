# Local image verification

This package checks the content of one Linux arm64 image. It accepts a
local source rooted at `blobs/sha256` and a separately trusted manifest
digest. The source must provide regular local files. Use a private
destination directory on a filesystem with atomic directory rename.
Only trusted code may modify the destination.

1. Supply a SHA-256 digest for an OCI image manifest. Resolve indexes and
   establish publisher trust before calling `Import`.
2. Import checks the manifest and config, then every layer in order.
   It accepts plain and gzip layers. It checks both stored digests and
   uncompressed diff IDs.
3. Use only a successful import. The directory name is the manifest digest
   without its prefix. Another import verifies existing bytes again.
   A mismatch returns an error and leaves the existing directory alone.

Each JSON document can use up to 1 MiB. An image can have 1 to 64 layers,
up to 512 MiB stored and 1 GiB expanded. Repeated layers count each time.
The importer rejects unsupported descriptor fields and ambiguous JSON
keys. This subset accepts ASCII keys and Unicode values. It ignores
runtime settings in the config.

Cancellation is cooperative between local reads. A process crash can
leave a private staging directory. Ignore names starting with `.import-`.
The cache is disposable. A successful rename does not guarantee data
survives power loss.

The importer does not validate tar paths or extract files. A verified
blob still needs a separate extraction policy before use. The package
has no registry client or connection to the active Docker engine.

Run `go test -race ./internal/engine/image` to exercise the store with
synthetic in-memory inputs and temporary directories.

## Inspect one cached layer

Call `InspectLayer` with the cache root, the original trusted manifest
digest, a zero-based layer index, a separate private scratch directory
and a read-only visitor. Keep both directories stable during the call.
The complete image must still verify, including any layers after the
selected one. The selected archive must also pass the restricted USTAR
checks in the layer package.

The visitor can read the temporary directory only during the call.
Close all files before returning. Inspection removes its copy even when
the visitor returns an error. Check the returned error for cleanup
failures. Cancellation cannot interrupt a running visitor.

This is one layer in isolation. It does not apply changes from earlier
layers or produce a runnable filesystem.
