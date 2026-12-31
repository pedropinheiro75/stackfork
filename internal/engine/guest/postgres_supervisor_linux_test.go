package guest

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"testing/fstest"
)

func TestPostgresStorageAdmission(t *testing.T) {
	// Accepted requests reach the missing readiness pipe in place.
	// All others must fail before allocation, including on an ordinary boot.
	for _, phase := range []string{"", "create", "reopen"} {
		s := &Supervisor{pgPhase: phase}
		for _, mode := range []string{
			"pg-a-create", "pg-b-create", "pg-a-reopen", "pg-b-reopen",
			"pg-check-ordinary", "pg-check-version", "pg-check-suffix", "pg-check-null",
			"pg-setup", "pg-setup:extra", "pg-setup-child",
			"pg-a-create:extra", "pg-check-null:extra", "pg-unknown",
		} {
			wantNull := phase == "create" && (mode == "pg-check-null" || mode == "pg-setup")
			if s.needsNull(mode) != wantNull {
				t.Errorf("phase %q mode %q: wrong device policy", phase, mode)
			}
			for _, volume := range []Volume{NoVolume, VolumeA, VolumeB} {
				allowed := false
				switch mode {
				case "pg-a-create", "pg-a-reopen":
					allowed = mode == "pg-a-"+phase && volume == VolumeA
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
		if err := new(postgresRuntime).bind(""); err != syscall.EPERM {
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
