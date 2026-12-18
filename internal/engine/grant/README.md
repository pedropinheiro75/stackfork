# One file for one guest launch

This experiment covers the encrypted payload for the fixed sample mount.
It has no transport, key exchange, credential lookup or CLI integration.

1. Provision a fresh, independent file key for each boot. Keep it in
   trusted processes only. Never use the control key. Limit each
   key to fewer than 2^32 seals, including retries.
2. The guest supervisor authorizes a specific project, generation and job.
   Call `Expect` with those identifiers and a synchronous installer. Keep
   the resulting receiver private. Send the random challenge through a
   separate authenticated exchange.
3. The host must match the challenge and scope to an outstanding launch
   and check its own file policy. Call `Seal` with the expected scope and
   a disposable buffer. Send only the sealed packet. Limit the transport
   to 4,124 bytes per packet before allocating. Size is visible.
4. Call the receiver once. It checks the challenge, scope and payload
   together using AES-256-GCM. The first attempt consumes the grant,
   including a malformed packet or a failed installation. A new attempt
   needs fresh authorization. Reconcile uncertain outcomes first.

The local deadline is 30 seconds from creation. The monotonic clock
may pause while the machine sleeps. Cancel outstanding grants on
suspend, disconnect or retirement and discard the receivers. Expiry
and cancellation are checked before opening the packet and before invoking
the installer. After admission, the supervisor owns rollback and unmount.
Cleartext staging buffers are cleared on return. Callers must keep copies
out of logs and error messages. This does not guarantee secure erasure.

The scope comes from trusted launch state on both sides. Knowledge of a
boot key permits issuing packets for any job in that boot. This package
cannot authenticate a compromised supervisor or prevent replay across a
snapshot that restores both an unused receiver and its key.
