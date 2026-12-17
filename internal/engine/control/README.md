# Guest control

This internal package has no effect on the Docker backend. It carries status
and shutdown over an already connected, private, full-duplex stream. A guest
cannot request host work. The protocol has no command line, paths, environment
variables, network addresses or credential fields.

Use a fresh random 32-byte key per boot. Keep it out of arguments, logs and
persistent disks. Each connection derives a new MAC key from the boot key,
a domain separator and two ordered random challenges. Sequence numbers start
at one and advance once per request. Each 24-byte frame contains version,
direction, operation, a reserved zero byte, sequence, running count and
memory in bytes, in network byte order. A 32-byte HMAC-SHA256 follows it.
The host proves possession of the key with its first status request. The
guest proves possession in the reply. Authentication provides no encryption.

Use one session for the VM. Commands are serialized. No keepalive traffic
is required. A blocked handshake or partial frame times out. Once a command
has started, failed I/O or cancellation closes the session. A lost response
leaves the result uncertain. Reconcile guest state before acting again.
Only a verified shutdown message earns a successful return from Serve.

The caller owns guest isolation, admission and resource limits. This package
cannot establish the identity of a guest whose boot files were compromised.
Keep launch and workload support disabled until the platform verifies those
files, protects key delivery and passes isolation and recovery tests.
