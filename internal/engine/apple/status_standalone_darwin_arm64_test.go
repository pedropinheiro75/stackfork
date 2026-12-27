//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	// A session has one minute, and up to 35 seconds of it can go to the
	// port. The shared 30 seconds for a publication are too short for that.
	statusReopenLimit = time.Minute

	// Spelled out, so that a fault in the shared wording cannot hide.
	statusOneVisitLine = "status record verified on one visit\n"
)

// TestStandaloneStatusCLI runs one whole build status cycle through the
// ordinary CLI. It needs the guest inputs, but no Docker client or daemon.
// Only the fixed status program runs in the VM.
func TestStandaloneStatusCLI(t *testing.T) {
	if !filepath.IsAbs(os.Getenv("STACKFORK_VM_INPUTS")) || !filepath.IsAbs(os.Getenv("STACKFORK_VM_MKE2FS")) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	h := newLocalCheckout(t, nil).newStatusHandoff(t)
	h.entry = h.encode(t)
	t.Log("the CLI encoded the fixture build")
	h.prepare(t)
	t.Log("prepared a disposable guest state")
	// create ends the test on any doubt. The cleanup then keeps the state.
	h.unconfirmed = true
	h.create(t)
	h.unconfirmed = false

	p, r := h.guest(t, "--guest-status-serve", "--visits", "1")
	first := h.published(t, r)
	h.visit(t, first, demandVerified)
	h.served(t, p, r, statusOneVisitLine)
	t.Log("the first session verified one visit and closed its port")

	// The port may be free at once or only after a while. Both are fine.
	p, r = h.guest(t, "--guest-status-serve", "--visits", "1", "--wait-port")
	next := h.reopened(t, r)
	if next.host != first.host || next.target == first.target {
		t.Fatal("expected a new private path on the same port")
	}
	// The only visit must still be there after the refusal.
	h.visit(t, first, demandMissing)
	t.Log("the second session refused the path of the first")
	h.visit(t, next, demandVerified)
	h.served(t, p, r, statusOneVisitLine)
	t.Log("the second session verified one visit on the same port and closed it")

	h.verify(t)
	t.Log("a read without the port verified the unchanged record")
}

// TestStandaloneBuildIsolation needs no Docker, VM or CLI. Its first run
// inherits the caller's environment, to show that the startup hook works.
func TestStandaloneBuildIsolation(t *testing.T) {
	dir := physicalTemp(t)
	hook, script := filepath.Join(dir, "hook"), filepath.Join(dir, "script")
	writeTrialFile(t, hook, []byte(`: > "$BASH_ENV.ran"`+"\n"))
	check := "#!/bin/bash\n" + `[[ $(type -P go) == "$1" && -z ${GOFLAGS+set}${DOCKER_HOST+set} ]]` + "\n"
	if os.WriteFile(script, []byte(check), 0700) != nil {
		t.Fatal("cannot write the test script")
	}
	t.Setenv("BASH_ENV", hook)
	t.Setenv("GOFLAGS", "-invalid-fixture-flag")
	t.Setenv("DOCKER_HOST", "unix:///invalid-fixture.sock")
	goTool, env := localBuildEnv(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if buildStatusTrial(ctx, nil, script, goTool) == nil || os.Remove(hook+".ran") != nil {
		t.Fatal("the control did not get the caller's settings and hook")
	}
	if err := buildStatusTrial(ctx, env, script, goTool); err != nil {
		t.Fatal("the script got another Go command or a caller setting", err)
	}
	if _, err := os.Lstat(hook + ".ran"); !os.IsNotExist(err) {
		t.Fatal("the script ran the caller's startup hook")
	}
	if err := buildStatusTrial(ctx, env, filepath.Join(dir, "absent")); err == nil || strings.Contains(err.Error(), dir) {
		t.Fatal("expected a start error without the private path")
	}
}

// reopened reads the URL of a session that can wait for its port first. It
// takes only the bytes of that line and gives them to the shared check.
func (h *statusHandoff) reopened(t *testing.T, r *os.File) *statusServer {
	t.Helper()
	if r.SetReadDeadline(time.Now().Add(statusReopenLimit)) != nil {
		t.Fatal("cannot limit the wait for the second URL")
	}
	line, w := servePipe(t)
	size := len(fmt.Sprintf("http://127.0.0.1:%d/", h.port)) + statusPathDigits + len("\n")
	if n, err := io.CopyN(w, r, int64(size)); err != nil {
		t.Fatal("the second session published no URL", n)
	}
	// With EOF in place, a malformed line fails at once.
	if w.Close() != nil {
		t.Fatal("cannot pass on the second URL")
	}
	return h.published(t, line)
}
