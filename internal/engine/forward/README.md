# Guest service ports

Reserve one IPv4 loopback port for one project and service slot. The
supervisor assigns both identifiers. The caller must own the reservation
for as long as any proxy route points at the address.

1. Call `Reserve` with a port number or zero for a free port.
2. Verify the launch against the supervisor's record. Call `Activate`
   with its generation and a handler for that service. Publish `Address`
   through the host proxy.
3. On disconnect, call `Retire` with the exact route. It cancels setup,
   closes active client connections and waits for the handlers to exit.
   Leave the port reserved while the guest is down. A timeout leaves
   admission disabled. Retry retirement before starting another launch.
4. Activate a newer generation to serve fresh connections. Never send
   an interrupted request again. The caller must reconcile its outcome.
5. Remove the proxy route before calling `Close`. Retry on timeout.

After stopping a previous owner, a supervisor can call `Reclaim` with the
exact port and a deadline. Supply a short, read-only check of the current
allocation. It runs before each attempt and once more after binding.
Keep changes to the prepared project serialized with activation.

On macOS, the kernel can return `EADDRINUSE` while old connections are
in `TIME_WAIT`. Only errors matching Go's `syscall.EADDRINUSE` get another
attempt, every 500 ms. Other socket errors, including distinct Winsock
errors, end the wait.
As with `Reserve`, a successful TCP connection to an existing listener
ends the attempt immediately. The probe sends no application bytes.
The deadline bounds the wait between attempts. A validation or TCP
probe already in progress must finish before cancellation returns.
A successful call transfers the bound port to the supervisor.

The listener admits up to 64 streams. It closes excess and offline
connections without reading them. Admission happens when the accept loop
checks the current route. Connections still in the kernel backlog have
no assigned generation. The handler must enforce its own timeouts, check
the route before opening an upstream and honor cancellation.

Loopback limits reachability to the host. Any local process can connect.
This package does not authenticate clients or expose the control channel.
It is experimental and is not wired into the CLI.

Monitor `Wait` while the port is published. After a short series of
temporary accept failures or a permanent failure, the listener closes
and `Wait` returns the error. Remove the route promptly and call `Close`
to drain any remaining handlers.

The port never retries a stream. HTTP clients and proxies may retry
idempotent requests on a broken pooled connection. Use application-level
deduplication for writes that can be retried.
