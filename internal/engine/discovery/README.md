# Guest service discovery

Create one zone for each environment generation. The supervisor supplies
a private IPv4 /24 and its service map. It must allocate disjoint networks,
bind each transport to the right namespace and route only within that
network. A query cannot select a different environment. Call `Retire`
and drain the old transport before reassigning addresses.

The zone accepts up to 256 service names. Names have one ASCII label of
1 to 63 letters, digits and internal hyphens, with at least one letter.
Matching ignores case. The name `localhost` and the addresses ending in
.0, .1 and .255 are reserved. Aliases may share a service address.

`Answer` accepts one uncompressed question and an optional
[EDNS0](https://www.rfc-editor.org/rfc/rfc6891.html) OPT record. It checks
option lengths and ignores the contents. The packet limit is 1232 bytes.
A queries return the registered IPv4 address with a zero TTL. Other
ordinary types, including AAAA, get an empty successful response for
known names. Unknown names and names with search suffixes get NXDOMAIN.
Non-IN questions and zone transfers get REFUSED. The zone drops malformed
requests, extra sections, compressed questions and unsupported versions.
It accepts RD, AD and CD flags but never claims validation or recursion.

The zone opens no sockets and never forwards a query. A guest transport
must use the correct zone and disable external resolver fallback. This
package does not implement general DNS or Compose compatibility.
