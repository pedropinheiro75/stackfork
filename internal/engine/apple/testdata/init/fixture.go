package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func fixture(mode string) {
	// The policy must already be active, including after a second exec.
	assertBootstrap(mode)
	assertFixturePolicy()
	if os.Getuid() != 1001 || os.Getuid() != os.Getgid() {
		panic("wrong guest user")
	}
	groups, err := os.Getgroups()
	check(err)
	if len(groups) != 0 {
		panic("supplementary groups")
	}
	if mode == "pg-setup-child" {
		writeSetupMarker()
		return
	}
	if mode != "orphan" && (os.Getpid() != 1 || os.Getppid() != 0) {
		panic("job is not its namespace init")
	}
	if mode == "pg-setup" {
		runSetupChild()
		return
	}
	if mode == "pg-session" {
		runSessionProbe()
		return
	}
	if owner, create := postgresOwner(mode); owner != "" {
		probeOwner(owner, create)
		return
	}
	mode, phase, _ := strings.Cut(mode, ":")
	if peers, ok := strings.CutPrefix(mode, "pressure/"); ok {
		// Signal zero checks visibility without delivering a signal.
		for value := range strings.SplitSeq(peers, "/") {
			pid, err := strconv.Atoi(value)
			check(err)
			if pid <= 1 || syscall.Kill(pid, 0) != syscall.ESRCH {
				panic("visible peer process")
			}
		}
		mode = "pressure"
	}
	exerciseData(mode, phase)
	checkSecret(mode == "graceful" && phase == "")
	if mode == "orphan" {
		_, err := syscall.Write(3, []byte{1})
		check(err)
		time.Sleep(time.Minute)
		return
	}
	for _, name := range []string{"/api", "/label", "/application", "/proc", "/sys", "/dev", "/fixture-jobs", "/fixture-base", "/blobs", "/image-cache", "/inspection", "/boot-key", "/volumes", "/phase", "/overlay.ko", "../../sys"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			panic("guest path visible")
		}
	}
	if mode == "postgres" {
		checkPostgresFiles()
	} else {
		original, err := os.ReadFile("sample")
		check(err)
		if string(original) != "from the verified layer" {
			panic("dirty job root")
		}
		check(os.WriteFile("/sample", []byte(mode), 0600))
	}
	term := make(chan os.Signal, 1)
	switch mode {
	case "exit":
		syscall.CloseOnExec(3)
		r, w, err := os.Pipe()
		check(err)
		pid, err := syscall.ForkExec("/init", []string{"/init", "fixture", "orphan"}, &syscall.ProcAttr{Files: []uintptr{0, 1, 2, w.Fd()}})
		w.Close()
		check(err)
		if pid <= 1 {
			panic("missing descendant")
		}
		check(r.SetReadDeadline(time.Now().Add(time.Second)))
		var ack [1]byte
		_, err = io.ReadFull(r, ack[:])
		check(err)
		check(r.Close())
		if ack[0] != 1 {
			panic("missing descendant policy check")
		}
	case "retire":
		// Fill the upper layer before starting either long-lived peer.
		check(os.WriteFile("/sample", make([]byte, 6<<20), 0600))
		f, err := os.OpenFile("/sample", os.O_APPEND|os.O_WRONLY, 0)
		check(err)
		_, err = f.Write(make([]byte, 3<<20))
		check(f.Close())
		if !errors.Is(err, syscall.ENOSPC) {
			panic("scratch limit not enforced")
		}
		signal.Notify(term, syscall.SIGTERM)
	case "graceful", "postgres":
		signal.Notify(term, syscall.SIGTERM)
	case "pressure": // Allocate after sending readiness.
	case "forced":
		signal.Ignore(syscall.SIGTERM)
	default:
		panic("unknown fixture")
	}
	_, err = syscall.Write(3, []byte{1})
	check(err)
	if mode == "pressure" {
		data := make([]byte, 96<<20)
		for i := 0; i < len(data); i += 4096 {
			data[i] = 1
		}
		runtime.KeepAlive(data)
		panic("memory limit not enforced")
	}
	if mode == "exit" {
		os.Exit(17)
	}
	select {
	case <-term:
	case <-time.After(time.Minute):
		panic("fixture timed out")
	}
	os.Exit(23)
}

func assertEmpty() {
	jobs, err := os.ReadDir("/fixture-jobs")
	check(err)
	if len(jobs) != 0 {
		panic("job mount remains")
	}
	groups, err := filepath.Glob("/sys/fs/cgroup/job-*")
	check(err)
	if len(groups) != 0 {
		panic("guest group remains")
	}
	var status syscall.WaitStatus
	if _, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil); err != syscall.ECHILD {
		panic("guest child remains")
	}
}

func exercise(s *guest.Supervisor, budget guest.Budget, phase string, projects *projectStore, request func(func([]byte) error) error, job *apiSlots, peer chan *guest.Probe) (*guest.Child, *guest.Child, func() *guest.Child) {
	second := "forced"
	startProbe := s.StartProbe
	checkout := job != nil && phase != ""
	interrupt := phase == "checkout-fail" || phase == probe.RetryPhase
	sharedDisk := phase == "checkout-shared" || interrupt
	readWake := probe.ReadWake(phase)
	if job != nil {
		second = "api"
	}
	if checkout {
		if phase != probe.CycleCreate && phase != "checkout-interrupt" && phase != "checkout-recover" && phase != "checkout-restore" && !readWake && !sharedDisk {
			panic("unexpected API disk")
		}
		fresh := phase == probe.CycleCreate || phase == "checkout-interrupt" || sharedDisk
		restored := probe.SerialReads(phase)
		startProbe = func(b guest.Budget, w *os.File) (*guest.Child, *[3]*guest.Probe, error) {
			if restored {
				return s.StartRestoredProbe(b, w)
			}
			return s.StartCheckoutProbe(b, w, fresh && !readWake)
		}
		if marker, err := os.ReadFile("/partial-write"); err == nil {
			check(os.Remove("/partial-write"))
			if string(marker) != "\x01" {
				panic("invalid partial write marker")
			}
			switch phase {
			case "checkout-interrupt":
				startProbe = s.StartPartialProbe
			case "checkout-recover":
				// Prove the uncommitted bytes survived the forced stop.
				const pending = "/volumes/a/pending"
				info, err := os.Lstat(pending)
				check(err)
				if !info.Mode().IsRegular() || info.Size() != 8 {
					panic("unexpected partial write")
				}
				expect(pending, "01234567")
			default:
				panic("unexpected partial write phase")
			}
		} else if !os.IsNotExist(err) {
			check(err)
		}
		// Other fixtures never get the API volume.
		phase = ""
	}
	start := func(mode string) *guest.Child {
		r, w, err := os.Pipe()
		check(err)
		defer r.Close()
		volume := guest.NoVolume
		if phase != "" {
			switch mode {
			case "graceful":
				volume = guest.VolumeA
			case "forced":
				volume = guest.VolumeB
			}
			if volume != guest.NoVolume {
				if projects.records[volume].Phase != recovery.Starting {
					panic("unreserved launch")
				}
				mode += ":" + phase
			}
		}
		var c *guest.Child
		var pipes *[3]*guest.Probe
		if mode == "graceful" && phase == "" {
			err = request(func(value []byte) error {
				var launchErr error
				c, launchErr = s.StartWithSecret(mode, budget, w, value)
				assertCleared(value)
				return launchErr
			})
		} else if mode == "api:peer" {
			c, pipes, err = s.StartPeerProbe(budget, w)
		} else if mode == "api" {
			c, pipes, err = startProbe(budget, w)
		} else {
			c, err = s.Start(mode, budget, w, volume)
		}
		w.Close()
		check(err)
		check(r.SetReadDeadline(time.Now().Add(time.Second)))
		var b [1]byte
		_, err = io.ReadFull(r, b[:])
		check(err)
		if b[0] != 1 {
			panic("guest not ready")
		}
		if pipes != nil {
			if mode == "api" && checkout {
				if _, err := os.Lstat("/volumes/a/pending"); !os.IsNotExist(err) {
					panic("pending write survived API startup")
				}
			}
			if mode == "api" && interrupt && readWake {
				interrupt = false
				// Leave the replacement waiting for its readiness challenge.
				// The supervisor will kill it with all three pairs private.
				return c
			}
			// A ready byte alone cannot prove the program can read its
			// label and serve requests. Keep both client slots private
			// until a fresh challenge completes on the last pipe pair.
			var nonce [16]byte
			rand.Read(nonce[:])
			token := hex.EncodeToString(nonce[:])
			if _, err := pipes[2].Exchange(context.Background(), token); err != nil {
				panic("API readiness exchange failed")
			}
			if _, err := pipes[2].Exchange(context.Background(), token); !errors.Is(err, os.ErrClosed) {
				panic("reused API readiness pipes")
			}
			if mode == "api:peer" {
				// The peer owns no volume and receives only read requests.
				closeWriteProbe(pipes[0])
				peer <- pipes[1]
				return c
			}
			for i := range job {
				if readWake && i == 0 {
					// Close the write pipe without ever publishing it.
					closeWriteProbe(pipes[i])
					continue
				}
				job[i] <- pipes[i]
			}
			if readWake && len(job[0]) != 0 {
				panic("published write pipe on wake")
			}
		}
		// Simulate a crash after the second job started but before its
		// readiness update reached disk.
		if volume != guest.NoVolume && !(phase == "interrupt" && volume == guest.VolumeB) {
			projects.update(volume, recovery.Ready)
		}
		return c
	}
	if phase == "" {
		for _, value := range [][]byte{nil, make([]byte, 4097)} {
			if len(value) > 0 {
				value[0] = 1
			}
			if _, err := s.StartWithSecret("forced", budget, os.Stdout, value); !errors.Is(err, syscall.EINVAL) {
				panic("unexpected secret launch result")
			}
			assertCleared(value)
			assertEmpty()
		}
		value := []byte(fixtureMarker)
		if _, err := s.StartWithSecret("bad\x00arg", budget, os.Stdout, value); !errors.Is(err, syscall.EINVAL) {
			panic("invalid secret launch succeeded")
		}
		assertCleared(value)
		assertEmpty()
	}
	// Invalid exec input must roll back the partially configured group.
	if _, err := s.Start("bad\x00arg", budget, os.Stdout, guest.NoVolume); err == nil {
		panic("invalid exec succeeded")
	}
	assertEmpty()
	rejectReadEnd(s, budget)
	assertEmpty()
	c := start("exit")
	// Hold the group open for the first cleanup attempt. Removing a
	// nested group later must allow Reap to finish and return the budget.
	groups, err := filepath.Glob("/sys/fs/cgroup/job-*")
	check(err)
	if len(groups) != 1 {
		panic("missing group")
	}
	hold := groups[0] + "/hold"
	check(os.Mkdir(hold, 0700))
	failed, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer stop()
	for {
		empty, err := s.Reap(failed)
		if empty {
			panic("reported empty with a group pending")
		}
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, syscall.ENOTEMPTY) {
				panic(err)
			}
			break
		}
		select {
		case <-s.Changed():
		case <-failed.Done():
			panic("expected child exit")
		}
	}
	if c.Status.ExitStatus() != 17 {
		panic("missing exit status during cleanup")
	}
	check(syscall.Rmdir(hold))
	// An open file keeps the overlay busy even after cgroup removal.
	roots, err := filepath.Glob("/fixture-jobs/*/root/sample")
	check(err)
	if len(roots) != 1 {
		panic("lost pending mount")
	}
	busy, err := os.Open(roots[0])
	check(err)
	timeout, done := context.WithTimeout(context.Background(), 100*time.Millisecond)
	empty, err := s.Reap(timeout)
	done()
	if empty || !errors.Is(err, context.DeadlineExceeded) {
		panic("busy root retired")
	}
	if _, err := os.Stat(groups[0]); !os.IsNotExist(err) {
		panic("group not retired")
	}
	check(busy.Close())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		empty, err := s.Reap(ctx)
		check(err)
		if empty {
			break
		}
		select {
		case <-s.Changed():
		case <-ctx.Done():
			panic("orphan cleanup timed out")
		}
	}
	if c.Status.ExitStatus() != 17 {
		panic("lost child status")
	}
	assertEmpty()
	if _, err := s.Start("forced", budget, os.Stdout, guest.Volume(255)); !errors.Is(err, syscall.EINVAL) {
		panic("invalid volume selector")
	}
	if phase != "" {
		if _, err := s.Start("bad\x00arg", budget, os.Stdout, guest.VolumeA); !errors.Is(err, syscall.EINVAL) {
			panic("invalid volume launch")
		}
	}
	assertEmpty()
	// An untracked mount must block the fork and roll back the new root
	// and cgroup without disturbing the supervisor's mount.
	const stale = "/fixture-jobs/stale"
	check(os.Mkdir(stale, 0700))
	check(syscall.Mount("tmpfs", stale, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "size=4k"))
	if _, err := s.Start("forced", budget, os.Stdout, guest.NoVolume); !errors.Is(err, syscall.EBUSY) {
		panic("unexpected stale mount admission")
	}
	for _, mode := range []string{"status", "status:create"} {
		if _, err := s.Start(mode, budget, os.Stdout, guest.NoVolume); !errors.Is(err, syscall.EINVAL) {
			panic("status launch without status supervisor")
		}
	}
	if job != nil {
		for _, mode := range []string{"api", "api:peer", "api:verify", "api:create", "api:partial", "api:resume", "api:restore"} {
			if _, err := s.Start(mode, budget, os.Stdout, guest.NoVolume); !errors.Is(err, syscall.EINVAL) {
				panic("API job without pipes")
			}
		}
		if _, pipe, err := startProbe(budget, os.Stdout); !errors.Is(err, syscall.EBUSY) || pipe != nil {
			panic("failed launch returned API pipes")
		}
	}
	check(syscall.Unmount(stale, 0))
	check(os.Remove(stale))
	assertEmpty()

	probe := start("retire")
	var a, b *guest.Child
	// Reverse the launch order to catch identities assigned by sequence.
	if phase == "recover" {
		b, a = start("forced"), start("graceful")
	} else {
		a, b = start("graceful"), start(second)
	}
	verifyReclaim(s, probe)
	// Both roots must still be mounted for PID 1. A failed fork
	// after detaching the peers must roll back only the new job.
	if _, err := s.Start("bad\x00arg", budget, os.Stdout, guest.NoVolume); !errors.Is(err, syscall.EINVAL) {
		panic("unexpected fork result with peers")
	}
	roots, err = filepath.Glob("/fixture-jobs/*/root/init")
	check(err)
	if len(roots) != 2 || s.Running() != 2 {
		panic("lost supervisor mounts")
	}
	if checkout {
		assertLease(s, budget)
	}
	if phase != "" {
		for _, volume := range []guest.Volume{guest.VolumeA, guest.VolumeB} {
			if _, err := s.Start("forced", budget, os.Stdout, volume); !errors.Is(err, syscall.EWOULDBLOCK) {
				panic("duplicate volume lease")
			}
		}
	}
	if _, err := s.Start("forced", guest.Budget{CPU: 501, Memory: 64 << 20, Tasks: 32}, os.Stdout, guest.NoVolume); err == nil {
		panic("overcommitted guest")
	}
	secondFile := "sample"
	if job != nil {
		secondFile = "label"
		if !apiExecutable(b.PID) {
			panic("unexpected API executable")
		}
	}
	for path, want := range map[string]string{
		"/fixture-base/sample":                             "from the verified layer",
		fmt.Sprintf("/proc/%d/root/sample", a.PID):         "graceful",
		fmt.Sprintf("/proc/%d/root/%s", b.PID, secondFile): second,
	} {
		got, err := os.ReadFile(path)
		check(err)
		if string(got) != want {
			panic("shared overlay writes")
		}
	}
	if err := os.WriteFile("/fixture-base/sample", []byte("dirty"), 0600); !errors.Is(err, syscall.EROFS) {
		panic("writable lower")
	}
	assertPeers(a, b)
	// A third fixture exhausts its own memory allocation. It must not
	// interrupt the two peers or take the supervisor down with it.
	over := start(fmt.Sprintf("pressure/%d/%d", a.PID, b.PID))
	deadline, stopPressure := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopPressure()
	for s.Running() == 3 {
		select {
		case <-s.Changed():
			_, err := s.Reap(deadline)
			check(err)
		case <-deadline.Done():
			panic("memory pressure timeout")
		}
	}
	if s.Running() != 2 || over.OOMKills == 0 || over.Status.Signal() != syscall.SIGKILL {
		panic("unexpected pressure result")
	}
	if peer != nil {
		// The job that received the marker must release its root and
		// budget before the diskless peer can replace it.
		signalAndReap(s, a, syscall.SIGTERM)
		if !a.Status.Exited() || a.Status.ExitStatus() != 23 {
			panic("marker job failed to exit")
		}
		a = start("api:peer")
		if !apiExecutable(a.PID) || s.Running() != 2 {
			panic("missing peer application")
		}
		assertPeers(a, b)
	}
	if sharedDisk {
		return a, b, func() *guest.Child {
			// Resume uses the same owner. Publish only its one-shot read pipe.
			readWake = true
			return start("api")
		}
	}
	if job == nil || checkout {
		return a, b, nil
	}
	return a, b, func() *guest.Child { return start("api") }
}

func closeWriteProbe(p *guest.Probe) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Exchange(ctx, ""); err != context.Canceled {
		panic("write pipe remained active")
	}
}

func assertLease(s *guest.Supervisor, budget guest.Budget) {
	if _, err := s.Start("forced", budget, os.Stdout, guest.VolumeA); !errors.Is(err, syscall.EWOULDBLOCK) {
		panic("missing exclusive API lease")
	}
}

func userNS(child *guest.Child) string {
	return fmt.Sprintf("/proc/%d/ns/user", child.PID)
}

func assertPeers(a, b *guest.Child) {
	if a.UID == b.UID {
		panic("reused guest identity")
	}
	for _, child := range []*guest.Child{a, b} {
		check(child.CheckDevicePolicy())
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", child.PID))
		check(err)
		if !strings.Contains(string(data), fmt.Sprintf("NSpid:\t%d\t1\n", child.PID)) {
			panic("unexpected PID mapping")
		}
		tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", child.PID))
		check(err)
		if len(tasks) == 0 {
			panic("missing guest threads")
		}
		for _, thread := range tasks {
			status, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/status", child.PID, thread.Name()))
			if os.IsNotExist(err) && thread.Name() != strconv.Itoa(child.PID) {
				// A worker thread can exit between ReadDir and ReadFile.
				continue
			}
			check(err)
			if !strings.Contains(string(status), "Seccomp:\t2\n") {
				panic("missing fixture filter")
			}
			for _, field := range []string{"CapInh:", "CapPrm:", "CapEff:", "CapAmb:", "CapBnd:"} {
				if !strings.Contains(string(status), field+"\t0000000000000000\n") {
					panic("guest capabilities")
				}
			}
			if !strings.Contains(string(status), "NoNewPrivs:\t1\n") {
				panic("missing no_new_privs")
			}
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", child.PID))
		check(err)
		group := strings.TrimPrefix(strings.TrimSpace(string(b)), "0::")
		if !strings.HasPrefix(group, "/job-") {
			panic("process outside group")
		}
		for name, expected := range map[string]string{"cpu.max": "50000 100000", "memory.max": "67108864", "pids.max": "32"} {
			v, err := os.ReadFile("/sys/fs/cgroup" + group + "/" + name)
			check(err)
			if strings.TrimSpace(string(v)) != expected {
				panic("wrong resource limit")
			}
		}
		for _, which := range []string{"uid", "gid"} {
			entry, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s_map", child.PID, which))
			check(err)
			if strings.Join(strings.Fields(string(entry)), " ") != fmt.Sprintf("1001 %d 1", child.UID) {
				panic("unexpected identity mapping")
			}
		}
		for _, field := range []string{"Uid", "Gid"} {
			ids := fmt.Sprintf("%s:\t%[2]d\t%[2]d\t%[2]d\t%[2]d\n", field, child.UID)
			if !strings.Contains(string(data), ids) {
				panic("unexpected kernel credentials")
			}
		}
	}
	for _, ns := range []string{"mnt", "net", "ipc", "uts", "pid", "user"} {
		seen := map[string]bool{}
		for _, pid := range []int{1, a.PID, b.PID} {
			id, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/%s", pid, ns))
			check(err)
			if seen[id] {
				panic("shared guest namespace")
			}
			seen[id] = true
		}
	}
}

// Count tmpfs pages inside this otherwise idle, disposable VM.
func sharedKiB() int {
	info, err := os.ReadFile("/proc/meminfo")
	check(err)
	for line := range strings.SplitSeq(string(info), "\n") {
		if strings.HasPrefix(line, "Shmem:") {
			value, err := strconv.Atoi(strings.Fields(line)[1])
			check(err)
			return value
		}
	}
	panic("missing shared memory accounting")
}

// A sibling that still holds a copy of the old mount keeps its pages
// alive even when the supervisor can unmount its own copy.
func verifyReclaim(s *guest.Supervisor, probe *guest.Child) {
	before := sharedKiB()
	check(syscall.Kill(probe.PID, syscall.SIGTERM))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for s.Running() == 3 {
		select {
		case <-s.Changed():
			_, err := s.Reap(ctx)
			check(err)
		case <-ctx.Done():
			panic("probe did not exit")
		}
	}
	if s.Running() != 2 || probe.Status.ExitStatus() != 23 {
		panic("unexpected probe exit")
	}
	// Allow for per-CPU counters and small concurrent allocations.
	for before-sharedKiB() < 5*1024 {
		if ctx.Err() != nil {
			panic("sibling retained retired scratch pages")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Supply the read end instead of the write end. The bootstrap must exit
// with its own rejection code before the fixture can use the descriptor.
func rejectReadEnd(s *guest.Supervisor, budget guest.Budget) {
	r, w, err := os.Pipe()
	check(err)
	defer r.Close()
	check(w.Close())
	child, err := s.Start("exit", budget, r, guest.NoVolume)
	check(err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		empty, err := s.Reap(ctx)
		check(err)
		if empty {
			break
		}
		select {
		case <-s.Changed():
		case <-ctx.Done():
			panic("invalid pipe cleanup timed out")
		}
	}
	if child.Status.ExitStatus() != badReadyPipe {
		panic("read end accepted for readiness")
	}
}

// The fixture launches no replacements while the control link is open.
func apiExecutable(pid int) bool {
	exe, err := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return false
	}
	program, err := os.Stat(fmt.Sprintf("/proc/%d/root/api", pid))
	return err == nil && os.SameFile(exe, program)
}
