package guest

import (
	"context"
	"errors"
	"syscall"
	"testing"
)

func TestPostgresSupervisorAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := NewPostgresSupervisor(ctx, nil); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled boot returned %v, %v", s, err)
	}
	// An admitted request reaches the missing readiness pipe check in place.
	s := &Supervisor{postgres: &postgresBase{}}
	for _, mode := range []string{"postgres", "postgres:check", "graceful", "api", "job", "status", ""} {
		for _, volume := range []Volume{NoVolume, VolumeA, VolumeB} {
			child, err := s.Start(mode, Budget{}, nil, volume)
			allowed := mode == "postgres" && volume == NoVolume
			if child != nil || err == nil || (err == syscall.EINVAL) == allowed {
				t.Errorf("unexpected admission for %q, volume %v: %v", mode, volume, err)
			}
		}
	}
	for _, mode := range []string{"postgres", "postgres:check"} {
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
