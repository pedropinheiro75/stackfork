package guest

import (
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func TestCounterLaunch(t *testing.T) {
	pipe := func() (*os.File, *os.File) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close(); w.Close() })
		return r, w
	}
	read, ready := pipe()
	request, send := pipe()
	receive, reply := pipe()
	input, output := pipe()
	_, answer := pipe()
	other, foreign := pipe()
	db := [2]*os.File{request, reply}
	app := [4]*os.File{input, answer, send, receive}
	h := PostgresHandoff{Store: new(recovery.Store), Control: [32]byte{1}}
	h.A.Volume, h.B.Volume = uint32(VolumeA), uint32(VolumeB)
	h.A.Project[0], h.B.Project[0] = 1, 2
	boot := func() *Supervisor { return &Supervisor{pgPhase: "counter", postgres: &postgresBase{}} }
	started := func() *Supervisor {
		t.Helper()
		s := boot()
		job, err := s.admitDatabase(h, false, 7, ready, db)
		if err != nil || job.argument != "open" || *job.handoff != h || !slices.Equal(job.extra, db[:]) {
			t.Fatal(job, err)
		}
		child := &Child{PID: 12}
		s.sequence, s.children, s.counter.database = 1, map[int]*Child{12: child}, child
		return s
	}
	s := boot()
	if !s.needsNull(counterDB) || s.needsNull(counterApp) || s.needsNull("pg-session") {
		t.Fatal("device policy")
	}
	if _, err := s.StartCounterApplication(0, app); err != syscall.EINVAL {
		t.Fatal(err)
	}
	job, err := s.admitDatabase(h, true, 0, ready, db)
	if err != nil || job.argument != "create" {
		t.Fatal(job, err)
	}
	if _, err := s.admitDatabase(h, true, 0, ready, db); err != syscall.EINVAL {
		t.Fatal("second database", err)
	}
	for _, edit := range []func(*PostgresHandoff){
		func(v *PostgresHandoff) { v.Store = nil },
		func(v *PostgresHandoff) { v.B.Project = v.A.Project },
		func(v *PostgresHandoff) { v.A.Volume, v.B.Volume = v.B.Volume, v.A.Volume },
		func(v *PostgresHandoff) { v.Control = [32]byte{} },
	} {
		bad := h
		edit(&bad)
		if _, err := boot().admitDatabase(bad, false, 7, ready, db); err != syscall.EINVAL {
			t.Fatal("handoff", err)
		}
	}
	if _, err := boot().admitDatabase(h, true, 7, ready, db); err != syscall.EINVAL {
		t.Fatal("nonzero create", err)
	}
	if _, err := boot().admitDatabase(h, false, -1, ready, db); err != syscall.EINVAL {
		t.Fatal("negative prior", err)
	}
	for _, phase := range []string{"", "session", "create", "reopen"} {
		s := boot()
		s.pgPhase = phase
		if _, err := s.admitDatabase(h, false, 7, ready, db); err != syscall.EINVAL {
			t.Fatal(phase, err)
		}
	}
	closed, _ := pipe()
	closed.Close()
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, ends := range [][2]*os.File{{nil, reply}, {closed, reply}, {file, reply}, {read, reply}, {request, ready}, {request, send}, {reply, request}} {
		s := boot()
		if _, err := s.admitDatabase(h, false, 7, ready, ends); err != syscall.EINVAL {
			t.Fatal("database ends", err)
		}
		if _, err := s.admitDatabase(h, false, 7, ready, db); err != syscall.EINVAL {
			t.Fatal("database retry", err)
		}
	}
	for i, invalid := range []*os.File{read, ready, foreign, other, receive, output, answer, input, send, receive, input, answer} {
		bad := app
		bad[i%4] = invalid
		s := started()
		if _, err := s.admitApplication(7, bad); err != syscall.EINVAL {
			t.Fatal(i, err)
		}
		if _, err := s.admitApplication(7, app); err != syscall.EINVAL {
			t.Fatal("retry", err)
		}
	}
	for _, edit := range []func(*Supervisor){
		func(s *Supervisor) { s.stopping = true },
		func(s *Supervisor) { s.pending = &Child{} },
		func(s *Supervisor) { s.children[12] = &Child{PID: 12} },
		func(s *Supervisor) { delete(s.children, 12) },
		func(s *Supervisor) { s.sequence++ },
	} {
		s := started()
		edit(s)
		if _, err := s.admitApplication(7, app); err != syscall.EINVAL {
			t.Fatal("child state", err)
		}
	}
	if _, err := started().admitApplication(8, app); err != syscall.EINVAL {
		t.Fatal("wrong prior", err)
	}
	s = started()
	request.Close()
	reply.Close()
	ready.Close()
	job, err = s.admitApplication(7, app)
	if err != nil || job.argument != "7" || job.handoff != nil || !slices.Equal(job.extra, app[1:]) {
		t.Fatal(job, err)
	}
	if _, err = s.admitApplication(7, app); err != syscall.EINVAL {
		t.Fatal("second app", err)
	}
}
