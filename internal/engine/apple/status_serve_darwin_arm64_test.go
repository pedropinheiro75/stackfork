//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	serveUsage     = "usage: stackfork-guest serve-status -boot-inputs DIR ROOT STATE_DIR\n"
	ownedUsage     = "usage: stackfork-guest serve-status-owned [-visits N] [-wait-port] [-warm] -boot-inputs DIR ROOT STATE_DIR\n"
	serveRefused   = "status record not served\n"
	servePortBusy  = "status port is busy\n"
	serveDone      = "status record verified on two visits\n"
	serveUnprinted = "status record verified on two visits, but the result was not printed\n"

	// The helper gives up on each line after this time.
	serveOutputLimit = 3 * time.Second
)

// serveHelper runs the real helper on one stored trial.
type serveHelper struct {
	statusTrial
	ctx                         context.Context
	work, bundle, kernel, entry string

	stdin *os.File   // replaces the entry, if set
	extra []*os.File // descriptor 3 of the helper, if set
}

// owned gives the next helper a lifetime pipe and returns its write end.
func (h serveHelper) owned(t *testing.T) (serveHelper, *os.File) {
	t.Helper()
	r, w := servePipe(t)
	h.extra = []*os.File{r}
	return h, w
}

func (h serveHelper) args(command string) []string {
	return []string{command, "-boot-inputs", h.kernel, h.root, h.base}
}

// visitArgs asks for another number of visits.
func (h serveHelper) visitArgs(command string, visits ...string) []string {
	args := h.args(command)
	for _, value := range visits {
		args = slices.Insert(args, 1, "-visits", value)
	}
	return args
}

// waitArgs asks the owned command to wait for the port.
func (h serveHelper) waitArgs(values ...string) []string {
	args := h.args("serve-status-owned")
	for _, value := range values {
		args = slices.Insert(args, 1, "-wait-port"+value)
	}
	return args
}

// warmArgs asks the owned command to keep a guest between visits.
func (h serveHelper) warmArgs(values ...string) []string {
	args := h.args("serve-status-owned")
	for _, value := range values {
		args = slices.Insert(args, 1, "-warm"+value)
	}
	return args
}

// serveProcess is one helper process. Only its goroutine calls Wait. The
// other fields are safe to read once done is closed.
type serveProcess struct {
	cmd    *exec.Cmd
	stderr bytes.Buffer
	err    error
	done   chan struct{}
}

// start gives the child stdout itself, so that nothing reads it unless the
// test does. A nil stderr collects the diagnostics.
func (h serveHelper) start(t *testing.T, entry string, stdout, stderr *os.File, args ...string) *serveProcess {
	t.Helper()
	p := &serveProcess{done: make(chan struct{})}
	p.cmd = exec.CommandContext(h.ctx, filepath.Join(h.bundle, "stackfork-guest"), args...)
	p.cmd.Dir, p.cmd.Env = h.work, []string{}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = strings.NewReader(entry), stdout, &p.stderr
	if stderr != nil {
		p.cmd.Stderr = stderr
	}
	if h.stdin != nil {
		p.cmd.Stdin = h.stdin
	}
	p.cmd.ExtraFiles = h.extra
	p.cmd.WaitDelay = 5 * time.Second
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.done)
		p.err = p.cmd.Wait()
	}()
	t.Cleanup(func() {
		// Let a helper from a failed case stop its guest first.
		p.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(10 * time.Second):
			p.cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

// open starts a helper and returns the only reader of its stdout.
func (h serveHelper) open(t *testing.T, entry string, args ...string) (*serveProcess, *os.File) {
	t.Helper()
	r, w := servePipe(t)
	p := h.start(t, entry, w, nil, args...)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return p, r
}

// wait requires this exit code, these diagnostics and no private copy. It
// reports only sizes, because a faulty helper could print private text.
func (p *serveProcess) wait(t *testing.T, code int, stderr string) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the helper did not exit")
	}
	if p.cmd.ProcessState.ExitCode() != code || errors.Is(p.err, exec.ErrWaitDelay) {
		t.Fatal("unexpected exit", p.cmd.ProcessState, p.stderr.Len())
	}
	if p.stderr.String() != stderr {
		t.Fatal("unexpected diagnostics", p.stderr.Len())
	}
	if left := helperCopies(t, p.cmd); len(left) != 0 {
		t.Fatal("helper kept its copy of the disk", left)
	}
}

// awaitPort returns once the helper listens. It asks the system, because a
// connection or a second bind could keep the port from the helper.
func (p *serveProcess) awaitPort(t *testing.T, port int) {
	t.Helper()
	pid := strconv.Itoa(p.cmd.Process.Pid)
	limit := time.After(20 * time.Second)
	for {
		out, _ := exec.Command("/usr/sbin/lsof", "-nP", "-t", "-a", "-p", pid,
			fmt.Sprintf("-iTCP@127.0.0.1:%d", port), "-sTCP:LISTEN").Output()
		if strings.TrimSpace(string(out)) == pid {
			return
		}
		select {
		case <-p.done:
			t.Fatal("the helper exited before it took the port", p.cmd.ProcessState)
		case <-limit:
			t.Fatal("the helper did not take the port")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// published reads the URL while the helper runs. The target is private, so
// a failure must not print the line.
func (h serveHelper) published(t *testing.T, r *os.File) *statusServer {
	t.Helper()
	if err := r.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 0, statusOutputLimit)
	for len(line) < cap(line) && !bytes.HasSuffix(line, []byte("\n")) {
		n, err := r.Read(line[len(line):cap(line)])
		line = line[:len(line)+n]
		if err != nil {
			t.Fatal("no publication", len(line), err)
		}
	}
	host := fmt.Sprintf("127.0.0.1:%d", h.port)
	target, ok := strings.CutPrefix(string(line), "http://"+host)
	if !ok || !regexp.MustCompile(`^/[0-9a-f]{32}\n$`).MatchString(target) {
		t.Fatal("unexpected publication", len(line))
	}
	return &statusServer{host: host, target: strings.TrimSuffix(target, "\n")}
}

// visit sends one request and never prints an unexpected reply.
func (h serveHelper) visit(t *testing.T, s *statusServer, want string) {
	t.Helper()
	if got, err := exchange(s.host, s.request()); err != nil || got != want {
		t.Fatal("unexpected reply", len(got), err)
	}
}

// checkRest requires exactly this output up to the end of the pipe.
func checkRest(t *testing.T, r *os.File, want string) {
	t.Helper()
	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(io.LimitReader(r, statusOutputLimit))
	if err != nil || string(data) != want {
		t.Fatal("unexpected output", len(data), err)
	}
}

func servePipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		w.Close()
	})
	return r, w
}

// fillPipe leaves no room in the pipe and returns the number of bytes that
// it added. The pipe blocks its writers again afterward.
func fillPipe(t *testing.T, w *os.File) (filled int) {
	t.Helper()
	fd := int(w.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	for {
		n, err := syscall.Write(fd, make([]byte, 1<<16))
		if n > 0 {
			filled += n
		}
		if err == syscall.EAGAIN {
			break
		}
		if err != nil && err != syscall.EINTR {
			t.Fatal(err)
		}
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	return filled
}

// checkFilled requires that a full pipe got nothing from the helper. Call
// it after the helper has exited.
func checkFilled(t *testing.T, r, w *os.File, filled int) {
	t.Helper()
	if err := errors.Join(w.Close(), r.SetReadDeadline(time.Now().Add(10*time.Second))); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(r); err != nil || !bytes.Equal(data, make([]byte, filled)) {
		t.Fatal("helper wrote to a full pipe", len(data), filled, err)
	}
}

// testStatusServe adds its cases to TestStatusCreateHelper/passed, which
// has the built helper and a stored record.
func testStatusServe(t *testing.T, h serveHelper) {
	before := h.evidence(t)
	// checkStored also requires a free port and an unlocked journal.
	unchanged := func(t *testing.T) {
		t.Helper()
		h.checkStored(t, h.entry)
		if h.evidence(t) != before {
			t.Fatal("serve-status changed the preparation")
		}
	}

	t.Run("serve refusals", func(t *testing.T) {
		refuse := func(code int, stderr, entry string, args ...string) {
			t.Helper()
			p, r := h.open(t, entry, args...)
			p.wait(t, code, stderr)
			checkRest(t, r, "")
			unchanged(t)
		}
		refuse(2, serveUsage, h.entry, "serve-status", h.root, h.base)
		refuse(2, serveUsage, h.entry, append(h.args("serve-status"), "extra")...)
		// Only the owned command takes a number of visits.
		refuse(2, serveUsage, h.entry, h.visitArgs("serve-status", "2")...)
		refuse(2, serveUsage, h.entry, slices.Insert(h.args("serve-status"), 1, "-wait-port")...)
		refuse(2, serveUsage, h.entry, slices.Insert(h.args("serve-status"), 1, "-warm")...)
		refuse(1, serveRefused, "", h.args("serve-status")...)
		refuse(1, serveRefused, h.entry+"\n", h.args("serve-status")...)
		refuse(1, serveRefused, h.entry, "serve-status", "-boot-inputs", h.work, h.root, h.base)
		for _, other := range statusClaims {
			if other.encoded != h.entry {
				refuse(1, serveRefused, other.encoded, h.args("serve-status")...)
			}
		}

		// Only the owned command names a busy port.
		held, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: h.port})
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		for _, tc := range []struct {
			args   []string
			stderr string
		}{
			{h.args("serve-status"), serveRefused},
			{h.args("serve-status-owned"), servePortBusy},
			{h.waitArgs(""), servePortBusy}, // a listener ends the wait at once
		} {
			o, _ := h.owned(t)
			p, r := o.open(t, h.entry, tc.args...)
			p.wait(t, 1, tc.stderr)
			checkRest(t, r, "")
			// The helper connects once to find a listener and sends nothing.
			if err := held.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, err := held.Accept()
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(io.LimitReader(conn, 1))
			conn.Close()
			if err != nil || len(data) != 0 {
				t.Fatal("the helper sent data to another listener", len(data), err)
			}
		}
		// The one-shot read works while the port is busy.
		p, r := h.open(t, h.entry, h.args("read-status")...)
		p.wait(t, 0, "")
		checkRest(t, r, statusVerifiedLine)
		if h.evidence(t) != before {
			t.Fatal("a busy port changed the preparation")
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		unchanged(t)
	})

	t.Run("serve closed output", func(t *testing.T) {
		r, w := servePipe(t)
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		h.start(t, h.entry, w, nil, h.args("serve-status")...).wait(t, 1, serveRefused)
		unchanged(t)
	})

	// The readers stay open, so a write could block forever.
	t.Run("serve blocked output", func(t *testing.T) {
		// Without a signal, the limits alone must end the helper.
		r, w := servePipe(t)
		filled := fillPipe(t, w)
		h.start(t, h.entry, w, w, "serve-status", h.root, h.base).wait(t, 2, "")
		p := h.start(t, h.entry, w, w, h.args("serve-status")...)
		p.awaitPort(t, h.port)
		p.wait(t, 1, "")
		checkFilled(t, r, w, filled)
		unchanged(t)

		r, w = servePipe(t)
		filled = fillPipe(t, w)
		p = h.start(t, h.entry, w, nil, h.args("serve-status")...)
		p.awaitPort(t, h.port)
		// One more check of the files comes before the URL. Give the helper
		// time to block on it, but much less than the limit.
		time.Sleep(serveOutputLimit / 6)
		sent := time.Now()
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		p.wait(t, 1, serveRefused)
		if elapsed := time.Since(sent); elapsed > serveOutputLimit/2 {
			t.Fatal("a signal did not interrupt the blocked output", elapsed)
		}
		checkFilled(t, r, w, filled)
		unchanged(t)
	})

	// Losing the owner must end the helper long before its own minute, and
	// free the port and the journal for the next session.
	t.Run("serve owner", func(t *testing.T) {
		args := h.args("serve-status-owned")
		withdrawn := func(t *testing.T, p *serveProcess, r *os.File, end func() error) {
			t.Helper()
			lost := time.Now()
			if err := end(); err != nil {
				t.Fatal(err)
			}
			p.wait(t, 1, serveRefused)
			if elapsed := time.Since(lost); elapsed >= 4*time.Second {
				t.Fatal("the helper outlived its owner", elapsed)
			}
			checkRest(t, r, "")
		}

		t.Run("no pipe", func(t *testing.T) {
			none := h
			none.extra = []*os.File{nil} // closes the number in the helper
			p, r := none.open(t, h.entry, args...)
			p.wait(t, 1, serveRefused)
			checkRest(t, r, "")
			for _, wrong := range [][]string{
				{"serve-status-owned", h.root, h.base},
				h.visitArgs("serve-status-owned", ""),
				h.visitArgs("serve-status-owned", "0"),
				h.visitArgs("serve-status-owned", "9"),
				h.visitArgs("serve-status-owned", "03"),
				h.visitArgs("serve-status-owned", "+3"),
				h.visitArgs("serve-status-owned", "3", "3"),
				append(h.args("serve-status-owned"), "-visits", "3"),
				h.waitArgs("", ""),
				h.waitArgs("=false"),
				append(h.args("serve-status-owned"), "-wait-port"),
				h.warmArgs("", ""),
				h.warmArgs("=false"),
				append(h.args("serve-status-owned"), "-warm"),
			} {
				p, r = none.open(t, h.entry, wrong...)
				p.wait(t, 2, ownedUsage)
				checkRest(t, r, "")
			}
			unchanged(t)
		})
		t.Run("input", func(t *testing.T) {
			o, owner := h.owned(t)
			// The record never gets its EOF, which alone takes five seconds.
			in, w := servePipe(t)
			if _, err := w.WriteString(h.entry); err != nil {
				t.Fatal(err)
			}
			o.stdin = in
			p, r := o.open(t, "", args...)
			withdrawn(t, p, r, owner.Close)
			unchanged(t)
		})
		t.Run("waiting", func(t *testing.T) {
			o, owner := h.owned(t)
			p, r := o.open(t, h.entry, args...)
			h.published(t, r)
			withdrawn(t, p, r, owner.Close)
			unchanged(t)
		})
		t.Run("data", func(t *testing.T) {
			o, owner := h.owned(t)
			p, r := o.open(t, h.entry, args...)
			h.published(t, r)
			withdrawn(t, p, r, func() error { _, err := owner.WriteString("x"); return err })
			unchanged(t)
		})
		// The standalone command must not look at the same descriptor.
		t.Run("standalone", func(t *testing.T) {
			o, owner := h.owned(t)
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
			p, r := o.open(t, h.entry, h.args("serve-status")...)
			h.published(t, r)
			select {
			case <-p.done:
				t.Fatal("the standalone helper followed the pipe", p.cmd.ProcessState)
			case <-time.After(500 * time.Millisecond):
			}
			withdrawn(t, p, r, func() error { return p.cmd.Process.Signal(syscall.SIGTERM) })
			unchanged(t)
		})
	})

	t.Run("serve takeover", func(t *testing.T) {
		p, r := h.open(t, h.entry, h.args("serve-status")...)
		first := h.published(t, r)
		// Do not connect first. That could keep the port from the next owner.
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		p.wait(t, 1, serveRefused)
		checkRest(t, r, "")
		unchanged(t)

		p, r = h.open(t, h.entry, h.args("serve-status")...)
		next := h.published(t, r)
		if next.target == first.target {
			t.Fatal("reused a private path")
		}
		h.visit(t, first, demandMissing)
		for range statusVisits {
			h.visit(t, next, demandVerified)
			if left := helperCopies(t, p.cmd); len(left) != 0 {
				t.Fatal("a visit left its copy of the disk", left)
			}
		}
		p.wait(t, 0, "")
		checkRest(t, r, serveDone)
		unchanged(t)

		// The one-shot read needs no port and works right away.
		p, r = h.open(t, h.entry, h.args("read-status")...)
		p.wait(t, 0, "")
		checkRest(t, r, statusVerifiedLine)
		unchanged(t)
	})

	// Visits can keep a port busy for a short time, so each case below stores
	// the record in a preparation of its own.
	store := func(t *testing.T) (fresh serveHelper, before string) {
		t.Helper()
		fresh = h
		fresh.statusTrial = newStatusTrial(t)
		p, r := fresh.open(t, h.entry, fresh.args("create-status")...)
		p.wait(t, 0, "")
		checkRest(t, r, statusStoredLine)
		return fresh, fresh.evidence(t)
	}

	t.Run("serve owned completion", func(t *testing.T) {
		fresh, before := store(t)
		o, owner := fresh.owned(t)
		p, r := o.open(t, h.entry, fresh.args("serve-status-owned")...)
		s := fresh.published(t, r)
		for range statusVisits {
			fresh.visit(t, s, demandVerified)
		}
		p.wait(t, 0, "")
		checkRest(t, r, serveDone)
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status-owned changed the preparation")
		}
	})

	// The CLI passes another number of visits like this.
	t.Run("serve owned visits", func(t *testing.T) {
		const visits = 3
		fresh, before := store(t)
		o, owner := fresh.owned(t)
		p, r := o.open(t, h.entry, fresh.visitArgs("serve-status-owned", strconv.Itoa(visits))...)
		s := fresh.published(t, r)
		for range visits {
			// The URL and its owner must survive every earlier visit.
			select {
			case <-p.done:
				t.Fatal("the helper exited before the last visit", p.cmd.ProcessState)
			default:
			}
			fresh.visit(t, s, demandVerified)
			if left := helperCopies(t, p.cmd); len(left) != 0 {
				t.Fatal("a visit left its copy of the disk", left)
			}
		}
		p.wait(t, 0, "")
		checkRest(t, r, "status record verified on 3 visits\n")
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status-owned changed the preparation")
		}
	})

	// Two visits in a row share a guest, and a later one gets another.
	t.Run("serve owned warm", func(t *testing.T) {
		fresh, before := store(t)
		o, owner := fresh.owned(t)
		p, r := o.open(t, h.entry, slices.Insert(fresh.warmArgs(""), 1, "-visits", "3")...)
		s := fresh.published(t, r)
		s.done = p.done
		checkWarmVisits(t, fresh, s, func() []string { return helperCopies(t, p.cmd) })
		p.wait(t, 0, "")
		checkRest(t, r, "status record verified on 3 visits\n")
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status-owned changed the preparation")
		}
	})

	// A helper that loses its owner must also end a guest that is idle.
	t.Run("serve owned warm lost", func(t *testing.T) {
		fresh, before := store(t)
		o, owner := fresh.owned(t)
		p, r := o.open(t, h.entry, fresh.warmArgs("")...)
		s := fresh.published(t, r)
		fresh.visit(t, s, demandVerified)
		if len(helperCopies(t, p.cmd)) != 1 {
			t.Fatal("the guest did not stay for another visit")
		}
		lost := time.Now()
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		p.wait(t, 1, serveRefused)
		if elapsed := time.Since(lost); elapsed > 5*time.Second {
			t.Fatal("the idle guest outlived its owner", elapsed)
		}
		checkRest(t, r, "")
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status-owned changed the preparation")
		}
	})

	// A bound socket that does not listen stands in for old connections.
	t.Run("serve owned wait", func(t *testing.T) {
		fresh, before := store(t)
		release := bindPort(t, fresh.port)
		o, _ := fresh.owned(t)
		start := time.Now()
		p, r := o.open(t, h.entry, fresh.args("serve-status-owned")...)
		p.wait(t, 1, servePortBusy)
		checkRest(t, r, "")
		// A waiting helper makes the same checks first, so it is still there
		// after this time only if it waits.
		refused := 2*time.Since(start) + time.Second
		waiting := func(p *serveProcess) {
			t.Helper()
			select {
			case <-p.done:
				t.Fatal("the helper did not wait for the port", p.cmd.ProcessState)
			case <-time.After(refused):
			}
		}

		o, owner := fresh.owned(t)
		p, r = o.open(t, h.entry, fresh.waitArgs("")...)
		waiting(p)
		lost := time.Now()
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		p.wait(t, 1, serveRefused)
		if elapsed := time.Since(lost); elapsed >= 4*time.Second {
			t.Fatal("the wait outlived its owner", elapsed)
		}
		checkRest(t, r, "")
		if fresh.evidence(t) != before {
			t.Fatal("a failed wait changed the preparation")
		}

		o, owner = fresh.owned(t)
		p, r = o.open(t, h.entry, fresh.waitArgs("")...)
		waiting(p)
		release()
		s := fresh.published(t, r)
		for range statusVisits {
			fresh.visit(t, s, demandVerified)
		}
		p.wait(t, 0, "")
		checkRest(t, r, serveDone)
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status-owned changed the preparation")
		}
	})

	t.Run("serve owner lost in a visit", func(t *testing.T) {
		fresh, before := store(t)
		o, owner := fresh.owned(t)
		p, r := o.open(t, h.entry, fresh.args("serve-status-owned")...)
		s := fresh.published(t, r)
		reply := make(chan string, 1)
		go func() {
			got, _ := exchange(s.host, s.request())
			reply <- got
		}()
		// Wait for the packed boot files, right before the launch.
		for booting := false; !booting; {
			for _, dir := range helperCopies(t, p.cmd) {
				_, err := os.Lstat(filepath.Join(dir, "boot", "volume.img"))
				booting = booting || err == nil
			}
			select {
			case <-p.done:
				t.Fatal("the helper exited before the boot", p.cmd.ProcessState)
			case <-time.After(5 * time.Millisecond):
			}
		}
		lost := time.Now()
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
		p.wait(t, 1, serveRefused)
		if elapsed := time.Since(lost); elapsed > 5*time.Second {
			t.Fatal("the boot outlived its owner", elapsed)
		}
		if got := <-reply; got != "" {
			t.Fatal("a canceled visit got a reply", len(got))
		}
		checkRest(t, r, "")
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status-owned changed the preparation")
		}
	})

	t.Run("serve blocked completion", func(t *testing.T) {
		fresh, before := store(t)
		r, w := servePipe(t)
		p := fresh.start(t, h.entry, w, nil, fresh.args("serve-status")...)
		s := fresh.published(t, r)
		filled := fillPipe(t, w)
		for range statusVisits {
			fresh.visit(t, s, demandVerified)
		}
		p.wait(t, 1, serveUnprinted)
		checkFilled(t, r, w, filled)
		fresh.checkStored(t, h.entry)
		if fresh.evidence(t) != before {
			t.Fatal("serve-status changed the preparation")
		}
	})
}
