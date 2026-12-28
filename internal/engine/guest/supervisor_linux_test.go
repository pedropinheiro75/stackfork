package guest

import (
	"syscall"
	"testing"
)

// Without a readiness pipe no admitted job can start, so this test only sees
// which jobs the supervisor refuses by their mode, volume and pipes.
func TestProbeAdmission(t *testing.T) {
	type job struct {
		mode   string
		volume Volume
	}
	admitted := map[job]bool{
		{"api", NoVolume}: true, {"api:peer", NoVolume}: true,
		{"api:create", VolumeA}: true, {"api:partial", VolumeA}: true, {"api:resume", VolumeA}: true, {"api:restore", VolumeA}: true,
		{"api:create", VolumeB}: true, {"api:resume", VolumeB}: true,
		{"api:restore", VolumeB}: true,
	}
	modes := []string{
		"api", "api:peer", "api:create", "api:partial", "api:resume", "api:restore", "api:", "api:other", "api:restore:peer",
		"status", "status:create", "status:resume", "status:restore", "forced", "",
	}
	refused := func(s *Supervisor, j job, secret []byte, ends *probeEnds) bool {
		t.Helper()
		child, err := s.start(j.mode, Budget{}, nil, j.volume, secret, ends)
		if child != nil || err == nil {
			t.Fatal("started a job without a readiness pipe", j.mode, j.volume)
		}
		return err == syscall.EINVAL
	}
	for _, mode := range modes {
		for _, volume := range []Volume{NoVolume, VolumeA, VolumeB, VolumeB + 1} {
			j := job{mode, volume}
			if refused(new(Supervisor), j, nil, new(probeEnds)) == admitted[j] {
				t.Error("wrong admission with pipes", mode, volume)
			}
			if !refused(new(Supervisor), j, []byte("secret"), new(probeEnds)) {
				t.Error("admitted a secret beside the pipes", mode, volume)
			}
			// A build status boot starts nothing but its own operation.
			if !refused(&Supervisor{statusMode: "status:restore"}, job{mode, VolumeB}, nil, new(probeEnds)) {
				t.Error("a build status boot admitted another volume", mode)
			}
		}
	}
	for _, mode := range modes[:13] {
		if !refused(new(Supervisor), job{mode, VolumeB}, nil, nil) {
			t.Error("admitted the API without its pipes", mode)
		}
	}
}
