package guest

import (
	"os"
	"strconv"
	"syscall"
)

const (
	counterDB  = "pg-counter-db"
	counterApp = "pg-counter-app"
)

// Only exists during placement. PID 1 closes the borrowed files on return.
type postgresLaunch struct {
	handoff  *PostgresHandoff
	argument string
	extra    []*os.File
}

type pipeID struct{ dev, ino uint64 }

type counterPair struct {
	database *Child
	prior    int64
	pipes    [3]pipeID
}

func (s *Supervisor) counterFiles() bool {
	return s.pgPhase == "counter" && s.postgres != nil && !s.jobOnly
}

// StartCounterDatabase consumes the first slot on a fresh counter boot.
// Supply the validated boot values and a separate stop acknowledgement writer.
// Close all three borrowed ends on return, including on failure.
func (s *Supervisor) StartCounterDatabase(h PostgresHandoff, fresh bool, prior int64, ready *os.File, db [2]*os.File) (*Child, error) {
	launch, err := s.admitDatabase(h, fresh, prior, ready, db)
	if err != nil {
		return nil, err
	}
	child, err := s.place(counterDB, Budget{500, 80 << 20, 32}, ready, VolumeA, nil, nil, nil, launch)
	s.counter.database = child
	return child, err
}

func (s *Supervisor) admitDatabase(h PostgresHandoff, fresh bool, prior int64, ready *os.File, db [2]*os.File) (*postgresLaunch, error) {
	if !s.counterFiles() || s.counter != nil || s.sequence != 0 || s.Running() != 0 || s.stopping || s.pending != nil {
		return nil, syscall.EINVAL
	}
	s.counter = &counterPair{prior: prior}
	if h.Store == nil || h.A.Volume != uint32(VolumeA) || h.B.Volume != uint32(VolumeB) ||
		h.A.Project == [32]byte{} || h.B.Project == [32]byte{} || h.A.Project == h.B.Project ||
		h.Control == [32]byte{} || prior < 0 || fresh && prior != 0 {
		return nil, syscall.EINVAL
	}
	if !checkPipes(s.counter.pipes[:], []*os.File{ready, db[0], db[1]}, syscall.O_WRONLY, syscall.O_RDONLY, syscall.O_WRONLY) {
		return nil, syscall.EINVAL
	}
	op := "open"
	if fresh {
		op = "create"
	}
	return &postgresLaunch{&h, op, db[:]}, nil
}

// StartCounterApplication borrows the app's request reader, reply writer
// and the two peers of the database pipes. Discard the boot on failure.
func (s *Supervisor) StartCounterApplication(prior int64, app [4]*os.File) (*Child, error) {
	launch, err := s.admitApplication(prior, app)
	if err != nil {
		return nil, err
	}
	return s.place(counterApp, Budget{500, 24 << 20, 32}, app[0], NoVolume, nil, nil, nil, launch)
}

func (s *Supervisor) admitApplication(prior int64, app [4]*os.File) (*postgresLaunch, error) {
	p := s.counter
	if !s.counterFiles() || p == nil || p.database == nil {
		return nil, syscall.EINVAL
	}
	db := p.database
	p.database = nil
	if s.stopping || s.pending != nil || s.sequence != 1 || s.Running() != 1 || s.children[db.PID] != db || prior != p.prior {
		return nil, syscall.EINVAL
	}
	var ids [4]pipeID
	if !checkPipes(ids[:], app[:], syscall.O_RDONLY, syscall.O_WRONLY, syscall.O_WRONLY, syscall.O_RDONLY) ||
		ids[0] == p.pipes[0] || ids[1] == p.pipes[0] || ids[2] != p.pipes[1] || ids[3] != p.pipes[2] {
		return nil, syscall.EINVAL
	}
	return &postgresLaunch{nil, strconv.FormatInt(prior, 10), app[1:]}, nil
}

// Check anonymous pipes while PID 1 owns the descriptors. Compare kernel
// identities because the first child's file numbers can already be reused.
func checkPipes(ids []pipeID, files []*os.File, access ...int) bool {
	const pipeFS = 0x50495045
	const oPath = 0x200000 // Linux arm64
	for i, f := range files {
		if f == nil {
			return false
		}
		fd := f.Fd()
		var st syscall.Stat_t
		var fs syscall.Statfs_t
		clo, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
		if errno != 0 || clo&syscall.FD_CLOEXEC == 0 {
			return false
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFL, 0)
		if errno != 0 || int(flags)&(syscall.O_ACCMODE|oPath) != access[i] ||
			syscall.Fstat(int(fd), &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO ||
			syscall.Fstatfs(int(fd), &fs) != nil || fs.Type != pipeFS {
			return false
		}
		ids[i] = pipeID{uint64(st.Dev), st.Ino}
		for _, other := range ids[:i] {
			if ids[i] == other {
				return false
			}
		}
	}
	return true
}
