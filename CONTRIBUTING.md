# Contributing

## Requirements

- Go >= 1.26.10 (`go.mod` pins the minimum toolchain).
- Docker with Compose v2, only for the live tests.

## Standard library only

New CLI code is Go standard library only. `flag.FlagSet` per subcommand,
`encoding/json` for manifests and Compose output. Adding a third-party
dependency needs a written reason in the PR description: what problem the
standard library doesn't solve, and why the dependency is worth the
maintenance and supply-chain cost. `go.sum` should stay absent or empty.

## Running the tests

Offline (no Docker, no network beyond what `go test` itself needs):

```sh
go test ./...
```

Live, exercising real Docker Compose stacks (creates and tears down its own
disposable resources only):

```sh
STACKFORK_LIVE=1 go test ./...
```

Live tests use the synthetic fixtures in `testdata/`, never a real project
checkout, so they pass on a clean machine.

Maintainers can set `STACKFORK_PRIVATE_TERMS_FILE` to a file of private terms (one per line, kept outside the repo) to make `internal/privatecheck` fail if any of them appears in the tree; the test is skipped when it is unset.

## The macOS app

The app is a Swift package in `desktop/macos` (AppKit, WebKit, ServiceManagement and Foundation only; no dependency). It needs Xcode with Swift 6.2.

```sh
swift build --package-path desktop/macos
swift test --package-path desktop/macos
scripts/build-macos-app.sh 0.0.0-dev
```

The script writes `Stackfork.app`, the DMG and its `.sha256` file to `dist/macos-app/` (ignored by Git). Never use port 26607 or your own state directory in tests: run a built app with a temporary `HOME`.

## Releasing

Run `scripts/release-test.sh` to check tag selection and artifact staging offline.
Keep the release workflow disabled until main and the stable tags require review,
the release environment requires approval from main, and the publication sequence
has been rehearsed. Configure immutable releases before publishing the first
release under this process. Set the repository variable `RELEASE_ENABLED` to
`true` only after those controls are in place.

Create a signed, annotated stable tag such as `v1.2.3` on the reviewed tip of
main. Dispatch Release from main with that tag. The workflow checks both
signatures, tests the commit, builds all six CLI archives and the universal
DMG, and attests the files. The publishing job checks the uploaded draft
against the local digests before publishing it once.

If a check fails, keep the draft private. Inspect and discard an incomplete
draft before retrying. Correct a published release with a new version.
After publication, verify the assets and update the Homebrew tap in a
separate reviewed PR. Preserve quarantine and use the published checksums.

## Invariants (do not weaken)

These hold for every change:

- **Refuse, don't guess.** Anything that cannot be isolated safely (external
  networks, the Docker socket, host namespaces, writable binds outside the
  checkout, fixed subnets) is rejected with a clear error, never silently
  passed through or worked around.
- **Identity = resolved checkout path + branch.** Never the directory
  basename alone.
- **Never print rendered Compose config or credentials.** Compose errors are
  suppressed because they can contain interpolated secrets. State files are
  written `0600`/`0700`.
- **Never delete data without an explicit flag** (`down --volumes`, `gc`
  confirmation).
- **Existing running stacks created under legacy `idv-` identities must stay
  manageable.** Legacy identities are read, never rewritten or migrated.

## Translations

`README.md` is the source. A change to it updates `README.pt-BR.md` and `README.es.md` in the same commit.

## Pictures

The pictures in the README show example projects, never a real one. When a change alters how a page looks, take them again: [docs/screenshots/README.md](docs/screenshots/README.md).

## Before opening a PR

- `go vet ./...` and `go test ./...` pass.
- If you touched anything under `.github/workflows/`, run `actionlint`
  locally; workflows are not exercised on GitHub as part of review.
- If you touched packaging, run `goreleaser check` and
  `goreleaser release --snapshot --clean` locally.

## Local verification

Run `.harness/check.sh` from a trusted checkout. It checks the outgoing
branch and index for local reports, lints workflows and scripts, scans for
secrets, vets Go for the host and Windows, and runs the offline tests.
Install Go, Node.js, actionlint and Gitleaks first. Stage new files before
the scan. The default comparison is against `origin/main`. Set
`STACKFORK_CHECK_BASE` to the base ref for a stacked change.

Use `--preflight` for the checks before Go vet. Run `--macos` for Swift
changes and `--live` for disposable proxy integration tests with Compose.
Run `.harness/check_test.sh` to check the refusal paths in a temporary repo.
Keep local reports and screenshots under `.harness-run/`.

The engine checks run preflight and their own tagged tests. The VM check
also runs the untagged build status session tests on the host. Run the
default offline suite separately. Missing or skipped cases fail the check.

- Run `.harness/check.sh --engine-cli` on macOS or Linux with Docker and
  standalone `docker-compose` on PATH. The clients use private test sockets.
  On Linux, install a C compiler for the Go race detector.
- For `.harness/check.sh --engine-vm`, use an Apple silicon Mac. Follow the
  [guest setup](internal/engine/apple/README.md) to set `STACKFORK_VM_INPUTS`
  and `STACKFORK_VM_MKE2FS` for the kernel, modules and disk tests.
- Run `.harness/check.sh --engine-checkout` with both sets of prerequisites.
  It prepares two temporary branches with the built CLI and checks guest
  recovery through each branch's loopback URL.
- Run `.harness/check.sh --engine-standalone` with the same Mac and guest
  inputs as `--engine-vm`. It needs no Docker client or daemon. It runs the
  [thirteen standalone CLI trials](internal/engine/apple/README.md#check-the-cli-trials-together)
  and three tests for build isolation, cleanup and URL output. The trials use
  only fixed samples from this source tree. `stackfork up` still uses Docker.

The separate [live Docker handoff](internal/engine/apple/README.md#live-docker-handoff)
requires an explicit local Docker socket on an Apple silicon Mac. It checks
the same checkout and saved value across a Docker restart, a disposable
guest trial and a return to the original Docker volume. None of the engine
checks above runs it.

The live check needs a running local Docker daemon. It covers the dashboard
proxy and idle wake through both Caddy and the host proxy. The host case
also kills and restarts its own supervised dashboard process. It checks
that a stale port cannot advertise a wake URL, the new watcher restores
both routes and a manual stop survives a second restart.
