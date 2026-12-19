# Docker client discovery experiment

`Handshake` is a test peer for the Docker CLI. It advertises API 1.51
for the experimental Linux arm64 guest. Only ping and version discovery
are implemented. It cannot see any containers, start the VM or forward
requests to another engine. There is no listener in the product.

Run `go test ./internal/engine/dockerapi` for the in-memory protocol tests.
On macOS or Linux with the Docker CLI, run the opt-in check with
`go test -tags enginecli -count=1 -run TestDockerClient ./internal/engine/dockerapi`.
It uses a temporary Unix socket and an empty Docker configuration.
The client must ping, fetch the version at the negotiated path, report
an error for a forced older version and refuse a container listing.
The check expects a client that supports both 1.50 and 1.51.
