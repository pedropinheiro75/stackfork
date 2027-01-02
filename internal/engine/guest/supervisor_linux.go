package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

const root = "/sys/fs/cgroup"

// Supervisor is owned by PID 1's event loop. It must be the only process
// launcher and the only caller of wait in the guest.
type Supervisor struct {
	postgres   *postgresBase
	counter    *counterPair
	pgPhase    string
	statusMode string
	expected   buildstatus.Record
	jobOnly    bool   // Set for a boot that only runs the one-shot job.
	program    string // The name of that job.
	free       Budget
	sequence   uint64
	children   map[int]*Child
	changed    chan os.Signal
	stopping   bool
	pending    *Child
}

type Child struct {
	probes   *[3]*Probe
	fs       jobRoot
	dir      string
	budget   Budget
	usage    JobUsage
	retired  bool
	Status   syscall.WaitStatus
	PID      int
	UID      uint32
	OOMKills uint64
}

// Usage returns a complete sample only after a PostgreSQL session child
// retires. The caller must separately check exit status and OOMKills.
func (c *Child) Usage() (JobUsage, bool) {
	if !c.retired || c.usage == (JobUsage{}) {
		return JobUsage{}, false
	}
	return c.usage, true
}

// New assumes a fresh cgroup v2 mount in the two-core, 512 MiB guest.
// The trusted caller supplies a verified, non-executable sample file.
func New(sample []byte, app Application) (*Supervisor, error) {
	return newSupervisor(sample, app, StatusImage{}, JobImage{})
}

// NewStatusSupervisor admits only the selected status operation in this boot.
func NewStatusSupervisor(sample []byte, image StatusImage, mode string, expected buildstatus.Record) (*Supervisor, error) {
	if len(image.program) == 0 || (mode != "status:create" && mode != "status:resume" && mode != "status:restore") {
		return nil, syscall.EINVAL
	}
	if _, err := expected.Encode(); err != nil {
		return nil, err
	}
	s, err := newSupervisor(sample, Application{}, image, JobImage{})
	if err != nil {
		return nil, err
	}
	s.statusMode, s.expected = mode, expected
	return s, nil
}

func newSupervisor(sample []byte, app Application, status StatusImage, job JobImage) (*Supervisor, error) {
	if len(sample) == 0 || len(sample) > 4096 {
		return nil, errors.New("invalid guest sample size")
	}
	if os.Getpid() != 1 {
		return nil, errors.New("guest supervisor requires PID 1")
	}
	// All threads that may fork must pass the same restriction to children.
	const prSetNoNewPrivs = 38
	if _, _, errno := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return nil, errno
	}
	if err := os.WriteFile(root+"/cgroup.subtree_control", []byte("+cpu +memory +pids"), 0); err != nil {
		return nil, err
	}
	if err := prepareBase(sample, app, status, job); err != nil {
		return nil, err
	}
	s := &Supervisor{
		free:     Budget{CPU: 1500, Memory: 384 << 20, Tasks: 128},
		children: make(map[int]*Child),
		changed:  make(chan os.Signal, 1),
	}
	signal.Notify(s.changed, syscall.SIGCHLD)
	return s, nil
}

func (s *Supervisor) Changed() <-chan os.Signal { return s.changed }
func (s *Supervisor) Running() int              { return len(s.children) }

// Start places a built-in fixture in its group at clone time. The only
// extra descriptor is a one-way readiness pipe. No host command is accepted.
func (s *Supervisor) Start(mode string, budget Budget, ready *os.File, volume Volume) (*Child, error) {
	return s.start(mode, budget, ready, volume, nil, nil)
}

func (s *Supervisor) start(mode string, budget Budget, ready *os.File, volume Volume, secret []byte, ends *probeEnds) (*Child, error) {
	if s.pgPhase != "" || strings.HasPrefix(mode, "pg-") {
		if !s.admitsStorage(mode, volume) || secret != nil || ends != nil {
			return nil, syscall.EINVAL
		}
	}
	if s.postgres != nil {
		if mode != "postgres" || s.sequence != 0 || volume != NoVolume || secret != nil || ends != nil {
			return nil, syscall.EINVAL
		}
	} else if mode == "postgres" || strings.HasPrefix(mode, "postgres:") {
		return nil, syscall.EINVAL
	}
	// The one-shot job has its own path through RunJob.
	if s.jobOnly || mode == "job" || mode == helloProgram {
		return nil, syscall.EINVAL
	}
	// The fixture splits disk phases at the first colon. Never let a
	// suffixed mode select the API job without its dedicated pipes.
	if s.statusMode != "" {
		if mode != s.statusMode || ends == nil || volume != VolumeA || secret != nil {
			return nil, syscall.EINVAL
		}
	} else if mode == "status" || strings.HasPrefix(mode, "status:") {
		return nil, syscall.EINVAL
	} else if ends != nil {
		diskless := (mode == "api" || mode == "api:peer") && volume == NoVolume
		checkout := (mode == "api:create" || mode == "api:partial" || mode == "api:resume" || mode == "api:restore") && volume == VolumeA
		paired := (mode == "api:create" || mode == "api:resume" || mode == "api:restore") && volume == VolumeB
		if (!diskless && !checkout && !paired) || secret != nil {
			return nil, syscall.EINVAL
		}
	} else if mode == "api" || strings.HasPrefix(mode, "api:") {
		return nil, syscall.EINVAL
	}
	return s.place(mode, budget, ready, volume, secret, ends, nil, nil)
}

// place starts an admitted process in its own group. Only the one-shot job
// has output pipes. The others write to /dev/null.
func (s *Supervisor) place(mode string, budget Budget, ready *os.File, volume Volume, secret []byte, ends *probeEnds, output *outputEnds, pg *postgresLaunch) (*Child, error) {
	checked := mode == "pg-a-reopen" || mode == "pg-session" || mode == counterDB
	if checked != (pg != nil && pg.handoff != nil) || checked && volume != VolumeA {
		return nil, syscall.EINVAL
	}
	if s.stopping || s.pending != nil || ready == nil || ready.Fd() == ^uintptr(0) {
		return nil, errors.New("cannot start guest process")
	}
	if budget.Memory%uint64(os.Getpagesize()) != 0 {
		return nil, errors.New("memory limit must be page aligned")
	}
	left, err := s.free.reserve(budget)
	if err != nil {
		return nil, err
	}
	// Reserve a bounded range of identities per boot. Do not recycle an
	// identity while files or orphaned descendants might still exist.
	if s.sequence >= 1_000_000 {
		return nil, errors.New("guest identity pool exhausted")
	}
	s.sequence++
	dir := fmt.Sprintf("%s/job-%d", root, s.sequence)
	if err := os.Mkdir(dir, 0755); err != nil {
		return nil, err
	}
	child := &Child{dir: dir, budget: budget, UID: 100_000 + uint32(s.sequence)}
	pid, err := s.launch(child, mode, ready, volume, secret, ends, output, pg)
	if err != nil {
		// The process never started, so no budget was deducted.
		child.budget = Budget{}
		if cleanup := child.discard(); cleanup != nil {
			s.pending = child
			return nil, errors.Join(err, cleanup)
		}
		return nil, err
	}
	s.free = left
	child.PID = pid
	s.children[pid] = child
	return child, nil
}

func (s *Supervisor) launch(c *Child, mode string, ready *os.File, volume Volume, secret []byte, ends *probeEnds, output *outputEnds, pg *postgresLaunch) (int, error) {
	for name, value := range map[string]string{
		"cpu.max":          fmt.Sprintf("%d 100000", c.budget.CPU*100),
		"memory.max":       fmt.Sprint(c.budget.Memory),
		"pids.max":         fmt.Sprint(c.budget.Tasks),
		"memory.oom.group": "1",
	} {
		if err := os.WriteFile(c.dir+"/"+name, []byte(value), 0); err != nil {
			return 0, err
		}
	}
	if _, err := os.Stat(c.dir + "/cgroup.kill"); err != nil {
		return 0, err
	}
	if _, err := c.oomKills(); err != nil {
		return 0, err
	}
	group, err := os.Open(c.dir)
	if err != nil {
		return 0, err
	}
	defer group.Close()
	privateNull := s.needsNull(mode)
	if err := restrictDevices(group, privateNull); err != nil {
		return 0, err
	}
	null, err := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer null.Close()
	program := ""
	switch {
	case mode == counterApp:
		program = jobBase
	case s.postgres != nil || privateNull:
		program = lower
	case output != nil:
		program = jobBase
	case ends != nil && s.statusMode != "":
		program = statusBase
	case ends != nil:
		program = apiBase
	}
	if err := c.fs.mount(program, mode, volume != NoVolume, privateNull); err != nil {
		return 0, err
	}
	if volume != NoVolume {
		c.UID, err = c.fs.attach(volume)
		if err != nil {
			return 0, err
		}
	}
	if pg != nil && pg.handoff != nil {
		if err := pg.handoff.verify(&c.fs); err != nil {
			return 0, err
		}
	}
	if secret != nil {
		if err := c.fs.installSecret(c.UID, secret); err != nil {
			return 0, err
		}
	}
	const localID = 1001
	const capSetPCAP = 8
	mapping := []syscall.SysProcIDMap{{ContainerID: localID, HostID: int(c.UID), Size: 1}}
	files := []uintptr{null.Fd(), null.Fd(), null.Fd(), ready.Fd()}
	if output != nil {
		files[1], files[2] = output[0].Fd(), output[1].Fd()
	}
	if ends != nil {
		for _, pair := range ends {
			files = append(files, pair.input.Fd(), pair.output.Fd())
		}
	}
	argv := []string{"/init", "bootstrap", mode}
	if pg != nil && pg.argument != "" {
		argv = append(argv, pg.argument)
		for _, f := range pg.extra {
			files = append(files, f.Fd())
		}
	}
	pid, err := s.forkJob(argv, c.UID, &syscall.ProcAttr{
		Dir:   "/",
		Env:   []string{"GOMAXPROCS=1"},
		Files: files,
		Sys: &syscall.SysProcAttr{
			Chroot: c.fs.path(),
			// Only the trusted bootstrap in the new user namespace needs
			// CAP_SETPCAP. It clears all capabilities before the final exec.
			AmbientCaps: []uintptr{capSetPCAP},
			// A PID namespace must be selected when creating the child.
			// Unsharing it later would affect only the child's descendants.
			Cloneflags:  syscall.CLONE_NEWPID | syscall.CLONE_NEWUSER,
			UidMappings: mapping,
			GidMappings: mapping,
			// Let the child clear all supplementary groups before exec.
			GidMappingsEnableSetgroups: true,
			Unshareflags:               syscall.CLONE_NEWNS | syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS,
			UseCgroupFD:                true, CgroupFD: int(group.Fd()),
			Credential: &syscall.Credential{Uid: localID, Gid: localID},
		},
	})
	runtime.KeepAlive(pg)
	runtime.KeepAlive(ready)
	runtime.KeepAlive(ends)
	runtime.KeepAlive(output)
	return pid, err
}

func (c *Child) oomKills() (uint64, error) {
	data, err := os.ReadFile(c.dir + "/memory.events.local")
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if count, ok := strings.CutPrefix(line, "oom_kill "); ok {
			return strconv.ParseUint(count, 10, 64)
		}
	}
	return 0, errors.New("missing guest OOM accounting")
}

func (c *Child) discard() error {
	if c.probes != nil {
		for _, p := range c.probes {
			p.close()
		}
		c.probes = nil
	}
	if c.dir != "" {
		if err := syscall.Rmdir(c.dir); err != nil {
			return err
		}
		c.dir = ""
	}
	return c.fs.close()
}

func (c *Child) kill() error {
	return os.WriteFile(c.dir+"/cgroup.kill", []byte("1"), 0)
}

// Reap drains coalesced SIGCHLD notifications, including any children adopted by PID 1.
// A leader exit also terminates any descendants still in that group.
func (s *Supervisor) Reap(ctx context.Context) (empty bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if s.pending != nil {
			if err := s.retire(ctx); err != nil {
				return false, err
			}
		}
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		switch err {
		case syscall.EINTR:
			continue
		case syscall.ECHILD:
			if len(s.children) != 0 {
				return false, errors.New("lost a guest child")
			}
			return true, nil
		case nil:
			if pid == 0 {
				return false, nil
			}
		default:
			return false, err
		}
		c, tracked := s.children[pid]
		if !tracked {
			continue
		}
		delete(s.children, pid)
		c.Status = status
		s.pending = c
	}
}

// Never retry a signal by PID after wait. The kernel can reuse the PID
// while the old group still has tasks or a removal is pending.
func (s *Supervisor) retire(ctx context.Context) error {
	c := s.pending
	if c.budget.Tasks != 0 && c.dir != "" {
		if err := c.kill(); err != nil {
			return err
		}
		if s.sessionFiles() || s.counterFiles() {
			// discard removes the group before closing the root. Preserve
			// the sample if a later retry only has the root left to close.
			c.usage = finalUsage(ctx, os.DirFS(c.dir))
			if err := contextErr(ctx); err != nil {
				return err
			}
		}
		count, err := c.oomKills()
		if err != nil {
			return err
		}
		c.OOMKills = count
	}
	for {
		err := c.discard()
		if err == nil {
			s.free = s.free.release(c.budget)
			c.retired = true
			s.pending = nil
			return nil
		}
		if err != syscall.EBUSY {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (s *Supervisor) force() error {
	var result error
	for _, c := range s.children {
		result = errors.Join(result, c.kill())
	}
	if s.pending != nil && s.pending.budget.Tasks != 0 && s.pending.dir != "" {
		result = errors.Join(result, s.pending.kill())
	}
	return result
}

// Shutdown signals direct children before enforcing the deadline on entire
// groups. Only ECHILD proves the guest has no remaining children.
func (s *Supervisor) Shutdown(ctx context.Context, grace time.Duration) (result error) {
	s.stopping = true
	defer func() {
		if result != nil {
			result = errors.Join(result, s.force())
			return
		}
		signal.Stop(s.changed)
	}()
	for pid := range s.children {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			return err
		}
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		empty, err := s.Reap(ctx)
		if empty && err == nil && s.postgres != nil {
			return s.postgres.release()
		}
		if err != nil || empty {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.changed:
		case <-timer.C:
			if err := s.force(); err != nil {
				return err
			}
		}
	}
}
