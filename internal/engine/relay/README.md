# Service calls on the guest connection

By default, the relay carries the lifecycle stream and two bounded
service calls on one private connection. A trusted supervisor must supply
the same project, service slot and launch generation to each end. Give
each connection an independent random 32-byte key. The host packs
it into the private test initramfs for a single boot. Guest init removes
the key file before launching jobs. The fixture powers off on disconnect.
A replacement connection requires a new boot and key. Never reconnect
with the same key or restore the running guest from a snapshot. Reusing
a key would allow replay across connections.

Use the host link with the control client and the guest link with the
control server. After authentication, call slots 1 and 2 at most once
each. Each guest handler owns one slot. A single message holds 1 to
126 bytes. There is no client-selected address or retry. A cancelled
call consumes its slot. After a complete request, the host attempts one
cancellation record for that slot if the caller leaves or times out.
The guest cancels the handler context or skips a pending handler.
If the writer stays busy for three seconds, the host drops the
notification. The running handler then relies on its own deadline.
A late reply stays in its original slot until teardown.

A service record already in flight can take up to three seconds to
finish, even after cancellation. The link closes on transport failure.
Cancellation cannot undo work already admitted by the guest.

Each fixed record contains the slot, length and padded bytes. AES-GCM
authenticates the record and binds it to the route, direction and next
sequence number. The lifecycle stream uses slot zero and retains its
own handshake and frame checks. Each direction allows at most 2^31 minus
one records per key.

Each service slot buffers one message per direction. The reader never
waits for a service consumer. A write in progress can delay control
traffic by up to three seconds. A partial record, stalled control reader
or blocked write has the same limit. A failed write or invalid record
closes the connection. A quiet connection needs no polling. The guest
waits for a request, cancellation or link closure. The three-second handler budget
starts when the handler takes the request. Handlers
must honor cancellation and their deadline.

## Serial reads after restore

Use `OpenSeries` on both ends for the restored checkout and the restored
build status trial.
Each record binds this choice to the route. A peer using the default
profile fails authentication. Slot 1 still permits a single call.

Use `Call` and `Respond` on slot 2 for up to 32 serial calls. The first
byte of each request and reply holds the turn number, leaving up to
125 bytes for data. Each side permits one incoming message at a time.
Overlapping local calls and streaming on this slot are refused. An
unexpected frame closes the link. A failed or cancelled turn consumes
all remaining calls on that side. Never retry a failed turn.

## Bounded streams

Use Exchange and ServeExchange instead of Call and Respond for a
streaming slot. The host sends a probe, then zero to 128 chunks.
Finish the upload before reading the response. The guest consumes the
upload and replies under the same limits. Call Finish even for an
empty body. Return the first error and honor the callback context.
Use each Stream serially within its callback.

Each direction allows up to 16,128 bytes. Send waits for the receiver
to consume a chunk before it returns. The link queues at most one
chunk per slot. Missing credit, a second end marker or data in the
wrong direction closes the connection. A host callback error requests
cancellation of the guest handler. If the guest fails without a reply, the host waits
until its deadline. The three-second call budget covers both bodies.

The fixture uses synthetic data. It has no general HTTP forwarding,
support for untrusted workloads or reconnection after a disconnect.

## Two projects

Use `OpenProjects` with two distinct projects in the same order on both
ends. Every record binds both project identities, generations and service
numbers, including the first control record. A mismatch closes the link.
Only the trusted supervisors choose these routes. Each must check its own
launch records before opening the link.

Each project gets one request. Supply the complete route to `Call` and
`Respond` for a single message or to `Exchange` and `ServeExchange` for a
bounded stream. A local route mismatch leaves both slots available.
Cancellation consumes only the matching slot. The table stays fixed
until shutdown.

Use `OpenProjectSeries` on both ends to give the second project a
serial slot. The first project still has one request. Between successful
turns the host can call `RetireSeries` with the second project's exact
route. The guest then leaves its wait for the next turn with
`context.Canceled`. Cancel an active call through its context instead.
Either action consumes the remaining turns locally. If the host cannot
send the cancellation, the guest still needs a caller deadline or
link closure to end its wait. The shared VM test gives the final wait
three seconds.

Use `OpenProjectReads` on both ends for repeated reads of two projects that
both stay awake. Each project has its own series of four serial calls, with
its own credit. Neither one can use the calls of the other. Both keep the
generation of their starting route until the link closes. There is no
successor route, and `RetireSeries` refuses this profile. Every record binds
the profile, so an endpoint with any other one fails authentication. A failed
or cancelled call ends the series of its own project and is never retried.
`Done` closes with the link, so an owner that waits between two calls notices
the loss of the guest.

Use `OpenProjectCycle` on both ends for the diskless shared wake test.
Each slot has independent credit. Slot 1 allows up to 32 serial calls.
Slot 2 allows a read and sleep for the original generation, then wake,
read and stop for the next generation. The authenticated turn number
selects the generation. It never resets during the boot. The profile
and both starting routes must match on every record. A stale local
route cannot consume a turn. A failed turn ends that slot.

`OpenProjectRetry` reserves the third turn for the first replacement
and turns four through six for the next generation. Both endpoints
must select this profile. The guest reports the interrupted launch in
a successful reply. The host checks that reply and retires the failed
route before reserving a new launch. An error during a relay call still
ends the series. The peer retains its original route and credit.
