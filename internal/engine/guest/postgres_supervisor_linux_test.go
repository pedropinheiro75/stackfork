package guest

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func TestPostgresReopenAdmission(t *testing.T) {
	h := PostgresHandoff{Store: new(recovery.Store)}
	h.A.Volume, h.B.Volume = uint32(VolumeA), uint32(VolumeB)
	check := func(phase string, input PostgresHandoff, admitted bool) {
		t.Helper()
		s := &Supervisor{pgPhase: phase}
		for _, start := range []func(Budget, *os.File, PostgresHandoff) (*Child, error){
			s.StartPostgresReopenProbe, s.StartPostgresSessionProbe,
		} {
			child, err := start(Budget{}, nil, input)
			// Only an admitted request should reach the missing readiness pipe.
			if child != nil || err == nil || (err == syscall.EINVAL) == admitted || s.sequence != 0 {
				t.Fatalf("phase %q, admitted %t: %v", phase, admitted, err)
			}
		}
	}
	check("", h, false)
	check("create", h, false)
	check("reopen", h, true)
	used := &Supervisor{pgPhase: "reopen", sequence: 1}
	if child, err := used.StartPostgresSessionProbe(Budget{}, nil, h); child != nil || err != syscall.EINVAL || used.sequence != 1 {
		t.Fatalf("admitted another session: %v", err)
	}
	bad := h
	bad.Store = nil
	check("reopen", bad, false)
	h.A, h.B = h.B, h.A
	check("reopen", h, false)
}

func TestPostgresCounterAdmission(t *testing.T) {
	blobs := fstest.MapFS{}
	if s, err := NewPostgresCounterSupervisor(t.Context(), blobs, CounterImage{}); s != nil || err != syscall.EINVAL {
		t.Fatalf("empty image returned %v, %v", s, err)
	}
	image := CounterImage{program: []byte("inert")}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := NewPostgresCounterSupervisor(ctx, blobs, image); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled boot returned %v, %v", s, err)
	}
	for _, mode := range []string{"", postgresInit, postgresVersion, "pg-session"} {
		if s, err := newPostgresSupervisor(t.Context(), blobs, mode, image); s != nil || err != syscall.EINVAL {
			t.Fatalf("unexpected image for %q returned %v, %v", mode, s, err)
		}
	}
	s := &Supervisor{pgPhase: "counter", postgres: &postgresBase{}}
	h := PostgresHandoff{Store: new(recovery.Store)}
	h.A.Volume, h.B.Volume = uint32(VolumeA), uint32(VolumeB)
	for _, start := range []func(Budget, *os.File, PostgresHandoff) (*Child, error){
		s.StartPostgresSessionProbe, s.StartPostgresReopenProbe,
	} {
		if child, err := start(Budget{}, nil, h); child != nil || err != syscall.EINVAL {
			t.Fatalf("admitted a probe: %v", err)
		}
	}
	for _, mode := range []string{"pg-session", "pg-counter", counterDB, counterApp, "visitapp", "job", "postgres"} {
		if child, err := s.Start(mode, Budget{}, nil, NoVolume); child != nil || err != syscall.EINVAL {
			t.Fatalf("admitted %q: %v", mode, err)
		}
	}
	result, err := s.RunJob(t.Context(), Budget{})
	noResult(t, result, err, syscall.EINVAL)
}

func TestPostgresSessionAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := NewPostgresSessionSupervisor(ctx, fstest.MapFS{}); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled session returned %v, %v", s, err)
	}
	if s, err := NewPostgresSessionSupervisor(t.Context(), nil); s != nil || err != syscall.EINVAL {
		t.Fatalf("missing files returned %v, %v", s, err)
	}
	s := &Supervisor{pgPhase: "session", postgres: &postgresBase{}}
	for _, mode := range []string{"pg-session", "pg-b-session", "pg-b-reopen", "pg-a-reopen", "postgres", postgresInit, postgresVersion, "job"} {
		for _, v := range []Volume{NoVolume, VolumeA, VolumeB} {
			if child, err := s.Start(mode, Budget{}, nil, v); child != nil || err != syscall.EINVAL {
				t.Fatalf("admitted %q on %d: %v", mode, v, err)
			}
		}
	}
	result, err := s.RunJob(t.Context(), Budget{})
	noResult(t, result, err, syscall.EINVAL)
	result, err = s.RunPostgresInit(t.Context(), Budget{})
	noResult(t, result, err, syscall.EINVAL)

	h := PostgresHandoff{Store: new(recovery.Store)}
	h.A.Volume, h.B.Volume = uint32(VolumeA), uint32(VolumeB)
	if child, err := s.StartPostgresReopenProbe(Budget{}, nil, h); child != nil || err != syscall.EINVAL {
		t.Fatalf("admitted ordinary reader: %v", err)
	}
	// Only the session with the correct handoff reaches the pipe check.
	if child, err := s.StartPostgresSessionProbe(Budget{}, nil, h); child != nil || err == nil || err == syscall.EINVAL || s.sequence != 0 {
		t.Fatalf("unexpected session admission: %v", err)
	}
	h.A, h.B = h.B, h.A
	if child, err := s.StartPostgresSessionProbe(Budget{}, nil, h); child != nil || err != syscall.EINVAL {
		t.Fatalf("swapped owners: %v", err)
	}
}

func TestPostgresHandoff(t *testing.T) {
	for _, owner := range []Volume{VolumeA, VolumeB} {
		t.Run(fmt.Sprintf("volume%d", owner), func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			root := &jobRoot{dir: t.TempDir()}
			data := root.path() + "/data"
			must(os.MkdirAll(data+"/cluster/global", 0700))
			control := make([]byte, 8192)
			must(os.WriteFile(data+"/cluster/PG_VERSION", []byte("17\n"), 0600))
			must(os.WriteFile(data+"/cluster/global/pg_control", control, 0600))
			dir := t.TempDir()
			must(os.Chmod(dir, 0700))
			store, err := recovery.OpenCommitted(dir)
			must(err)
			defer store.Close()
			h := PostgresHandoff{
				Store: store, Control: sha256.Sum256(control),
				A: recovery.Key{Project: [32]byte{1}, Volume: uint32(VolumeA)},
				B: recovery.Key{Project: [32]byte{2}, Volume: uint32(VolumeB)},
			}
			var target recovery.Record
			for _, key := range []recovery.Key{h.A, h.B} {
				r, err := store.Create(key)
				must(err)
				if key.Volume == uint32(owner) {
					target = r
				}
			}
			must(h.verify(root))
			reject := func(want recovery.Record) {
				t.Helper()
				if got, err := store.Load(want.Key); err != nil || got != want {
					t.Fatalf("invalid test record: %v %v", got, err)
				}
				if err := h.verify(root); !errors.Is(err, recovery.ErrInvalid) {
					t.Errorf("generation %d phase %d: %v", want.Generation, want.Phase, err)
				}
			}
			starting, err := store.Update(target, recovery.Starting)
			must(err)
			reject(starting)
			stopped, err := store.Update(starting, recovery.Stopped)
			must(err)
			reject(stopped)

			// Update increments the generation on start. Use a first-generation
			// SFR1 fixture so the phase alone must prevent launch.
			target.Phase = recovery.Starting
			record, err := binary.Append([]byte("SFR1"), binary.BigEndian, target)
			must(err)
			sum := sha256.Sum256(record)
			must(os.WriteFile(fmt.Sprintf("%s/volume-%08x", dir, owner), append(record, sum[:]...), 0600))
			reject(target)
		})
	}
}

func TestPostgresStorageAdmission(t *testing.T) {
	// Accepted requests reach the missing readiness pipe in place.
	// All others must fail before allocation, including on an ordinary boot.
	for _, phase := range []string{"", "create", "reopen"} {
		s := &Supervisor{pgPhase: phase}
		for _, mode := range []string{
			"pg-a-create", "pg-b-create", "pg-a-reopen", "pg-b-reopen",
			"pg-check-ordinary", "pg-check-version", "pg-check-suffix", "pg-check-null",
			"pg-setup", "pg-setup:extra", "pg-setup-child",
			"pg-session", "pg-session:extra", "pg-session-child",
			"pg-a-create:extra", "pg-check-null:extra", "pg-unknown",
		} {
			wantNull := phase == "create" && (mode == "pg-check-null" || mode == "pg-setup")
			wantNull = wantNull || phase == "reopen" && mode == "pg-session"
			if s.needsNull(mode) != wantNull {
				t.Errorf("phase %q mode %q: wrong device policy", phase, mode)
			}
			for _, volume := range []Volume{NoVolume, VolumeA, VolumeB} {
				allowed := false
				switch mode {
				case "pg-a-create":
					allowed = phase == "create" && volume == VolumeA
				case "pg-b-create", "pg-b-reopen":
					allowed = mode == "pg-b-"+phase && volume == VolumeB
				case "pg-check-ordinary", "pg-check-version", "pg-check-suffix", "pg-check-null":
					allowed = phase == "create" && volume == NoVolume
				}
				child, err := s.Start(mode, Budget{}, nil, volume)
				if child != nil || err == nil || (err == syscall.EINVAL) == allowed {
					t.Errorf("phase %q mode %q volume %d: %v", phase, mode, volume, err)
				}
				if allowed {
					if _, err := s.start(mode, Budget{}, nil, volume, []byte("test"), nil); err != syscall.EINVAL {
						t.Errorf("%s admitted a secret: %v", mode, err)
					}
					if _, err := s.start(mode, Budget{}, nil, volume, nil, new(probeEnds)); err != syscall.EINVAL {
						t.Errorf("%s admitted probe pipes: %v", mode, err)
					}
				}
			}
		}
	}
}

func TestPostgresSetupAdmission(t *testing.T) {
	for _, s := range []*Supervisor{
		{}, {jobOnly: true, program: postgresVersion}, {pgPhase: "reopen"},
		{pgPhase: "create", sequence: 1}, {pgPhase: "create", stopping: true},
	} {
		result, err := s.RunPostgresSetupProbe(t.Context(), Budget{})
		noResult(t, result, err, syscall.EINVAL)
	}
	for _, tc := range endedContexts(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := &Supervisor{pgPhase: "create", changed: make(chan os.Signal, 1)}
			result, err := s.RunPostgresSetupProbe(tc.ctx, Budget{})
			noResult(t, result, err, tc.want)
			if !s.stopping || s.sequence != 0 {
				t.Fatal("canceled setup started or left the boot usable")
			}
			result, err = s.RunPostgresSetupProbe(t.Context(), Budget{})
			noResult(t, result, err, syscall.EINVAL)
		})
	}
}

func TestPostgresSupervisorInitFailure(t *testing.T) {
	ready, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	if err := send.Close(); err != nil {
		t.Fatal(err)
	}
	output, _ := startCapture(t)
	child := &Child{Status: syscall.WaitStatus(syscall.SIGKILL), OOMKills: 1}
	result, err := new(Supervisor).follow(t.Context(), postgresInit, child, ready, output)
	noResult(t, result, err, errJobExit)
	if err.Error() != "guest job did not exit on its own (status=9 oom_kills=1)" {
		t.Fatal(err)
	}
}

func TestPostgresInitAdmission(t *testing.T) {
	base := &postgresBase{release: func() error { return nil }}
	for _, s := range []*Supervisor{
		{}, {pgPhase: "create"}, {jobOnly: true, program: postgresVersion, postgres: base},
		{jobOnly: true, program: postgresInit}, {program: postgresInit, postgres: base},
		{jobOnly: true, program: postgresInit + ":extra", postgres: base},
	} {
		result, err := s.RunPostgresInit(t.Context(), Budget{})
		noResult(t, result, err, syscall.EINVAL)
		if s.needsNull(postgresInit) {
			t.Fatal("admitted device")
		}
	}
	for _, tc := range endedContexts(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := &Supervisor{jobOnly: true, program: postgresInit, postgres: base, changed: make(chan os.Signal, 1)}
			if !s.needsNull(postgresInit) || s.needsNull(postgresInit+":extra") {
				t.Fatal("wrong device policy")
			}
			for _, v := range []Volume{NoVolume, VolumeA, VolumeB} {
				if _, err := s.Start(postgresInit, Budget{}, nil, v); err != syscall.EINVAL {
					t.Fatal("direct start", v, err)
				}
			}
			result, err := s.RunJob(t.Context(), Budget{})
			noResult(t, result, err, syscall.EINVAL)
			result, err = s.RunPostgresInit(tc.ctx, Budget{})
			noResult(t, result, err, tc.want)
			if !s.stopping || s.sequence != 0 {
				t.Fatal("incomplete cancellation")
			}
			result, err = s.RunPostgresInit(t.Context(), Budget{})
			noResult(t, result, err, syscall.EINVAL)
		})
	}
}

func TestPostgresSupervisorAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := NewPostgresSupervisor(ctx, nil); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled boot returned %v, %v", s, err)
	}
	// An admitted request reaches the missing readiness pipe check in place.
	s := &Supervisor{postgres: &postgresBase{}}
	for _, mode := range []string{"postgres", "postgres:check", "postgres:version", "graceful", "api", "job", "status", ""} {
		for _, volume := range []Volume{NoVolume, VolumeA, VolumeB} {
			child, err := s.Start(mode, Budget{}, nil, volume)
			allowed := mode == "postgres" && volume == NoVolume
			if child != nil || err == nil || (err == syscall.EINVAL) == allowed {
				t.Errorf("unexpected admission for %q, volume %v: %v", mode, volume, err)
			}
		}
	}
	for _, mode := range []string{"postgres", "postgres:check", "postgres:version"} {
		if _, err := new(Supervisor).Start(mode, Budget{}, nil, NoVolume); err != syscall.EINVAL {
			t.Fatal("ordinary boot admitted the reader", mode, err)
		}
	}
	if _, err := s.StartWithSecret("postgres", Budget{}, nil, []byte("sample")); err != syscall.EINVAL {
		t.Fatal("admitted a secret", err)
	}
	if _, err := s.start("postgres", Budget{}, nil, NoVolume, nil, new(probeEnds)); err != syscall.EINVAL {
		t.Fatal("admitted probe pipes", err)
	}
	s.sequence = 1
	if _, err := s.Start("postgres", Budget{}, nil, NoVolume); err != syscall.EINVAL {
		t.Fatal("admitted another reader", err)
	}
}

func TestPostgresSupervisorCanceledShutdown(t *testing.T) {
	s := &Supervisor{postgres: &postgresBase{release: func() error {
		t.Fatal("released the base before reaping")
		return nil
	}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Shutdown(ctx, 0); !errors.Is(err, context.Canceled) || !s.stopping {
		t.Fatal("canceled shutdown did not stop admission", err)
	}
}

func TestPostgresVersionAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	blobs := fstest.MapFS{}
	if s, err := NewPostgresVersionSupervisor(ctx, blobs); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("accepted canceled supervisor", s, err)
	}
	if r, err := openPostgresRuntime(ctx, blobs); r != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("accepted canceled runtime", r, err)
	}
	if path, release, err := OpenPostgresBase(t.Context(), nil); err != syscall.EINVAL || path != "" || release != nil {
		t.Fatal("accepted missing blobs", path, err)
	}
	if os.Getpid() != 1 {
		if r, err := openPostgresRuntime(t.Context(), blobs); r != nil || err != syscall.EPERM {
			t.Fatal("opened outside guest init", r, err)
		}
		if err := new(postgresRuntime).bind("", postgresCodeDirs[:]); err != syscall.EPERM {
			t.Fatal("bound outside guest init", err)
		}
	}
	s := &Supervisor{jobOnly: true, postgres: &postgresBase{}, program: postgresVersion}
	for _, mode := range []string{"postgres", postgresVersion, "job", "hello", "api"} {
		if _, err := s.Start(mode, Budget{}, nil, NoVolume); err != syscall.EINVAL {
			t.Fatal("admitted direct start", mode, err)
		}
	}
}
