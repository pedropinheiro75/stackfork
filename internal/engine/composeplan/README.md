# Offline Compose plans

`FromIsolated` reads the in-memory model returned by `compose.Isolate`.
Supply the trusted checkout root, branch and available guest budget.
The planner checks the derived project name, escaped root label and
project network. It returns services in name order or rejects the whole
project. It does not resolve images, reserve resources or start jobs.

This first profile covers up to 16 independent read-only services on
the default network. Each needs a lowercase DNS label, a repository
path with a SHA-256 digest, one ephemeral IPv4 loopback TCP mapping,
a CPU limit in whole millicores (at least 10), a positive memory limit
in whole MiB written as `64m` or similar, and a positive task limit.
The image reference is a selection key. A caller still needs to verify
the image, enforce launch policy and reserve the budget atomically.

The planner rejects extra fields, including commands, builds, mounts,
environment variables, credentials, health checks, dependencies, restart
policies and custom labels. It cannot detect fields that Compose or
isolation already removed, such as the original published port. Never
use this check as a substitute for validating source files.

The synthetic input in `testdata` uses a placeholder image repository.
From that directory, reproduce the model without pulling an image with
`docker compose -p sample -f compose.yaml config --no-interpolate --format json`.
The tests read the saved output and apply Stackfork isolation. No Docker
daemon is needed. Only the opt-in Apple VM tests consume these plans.
