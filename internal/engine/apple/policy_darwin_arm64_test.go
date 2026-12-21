//go:build enginevm

package apple

import (
	"encoding/binary"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestLaunchPolicy(t *testing.T) {
	encode := func(t *testing.T, p probe.Launch) []byte {
		t.Helper()
		raw, err := binary.Append(nil, binary.BigEndian, p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	reject := func(t *testing.T, raw []byte) {
		t.Helper()
		if got, err := probe.Admit(raw); err == nil || got != (probe.Launch{}) {
			t.Fatal("admitted invalid launch")
		}
	}
	p := probe.Launch{
		Version: 1,
		Primary: relay.Route{Project: [32]byte{1}, Generation: 4, Service: 1},
		File:    grant.Scope{Project: [32]byte{1}, Generation: 4, Job: 1},
		Budget:  guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32},
	}
	for mode := probe.Normal; mode <= probe.SharedWake; mode++ {
		p.Mode = mode
		switch mode {
		case probe.TwoProjects:
			p.Peer = relay.Route{Project: [32]byte{2}, Generation: 11, Service: 1}
		case probe.StopProject, probe.SleepSeries, probe.StopSeries, probe.SharedWake:
			p.Peer = relay.Route{Project: [32]byte{2}, Generation: 3, Service: 1}
		}
		raw := encode(t, p)
		if got, err := probe.Admit(raw); err != nil || got != p {
			t.Fatal("rejected mode", mode, err)
		}
		for n := range len(raw) {
			reject(t, raw[:n])
		}
		reject(t, append(raw, 0))
	}
	for name, change := range map[string]func(*probe.Launch){
		"version": func(p *probe.Launch) { p.Version++ },
		"mode":    func(p *probe.Launch) { p.Mode++ },
		"project": func(p *probe.Launch) { p.Primary.Project[1]++; p.File.Project = p.Primary.Project },
		"service": func(p *probe.Launch) { p.Primary.Service++ },
		"generation": func(p *probe.Launch) {
			p.Mode = probe.Normal
			p.Peer = relay.Route{}
			p.Primary.Generation = 0
			p.File.Generation = 0
		},
		"peer absent":     func(p *probe.Launch) { p.Peer = relay.Route{} },
		"extra peer":      func(p *probe.Launch) { p.Mode = probe.Normal },
		"peer project":    func(p *probe.Launch) { p.Peer.Project = p.Primary.Project },
		"peer service":    func(p *probe.Launch) { p.Peer.Service++ },
		"peer generation": func(p *probe.Launch) { p.Peer.Generation++ },
		"underflow":       func(p *probe.Launch) { p.Primary.Generation = 1; p.File.Generation = 1; p.Peer.Generation = 0 },
		"wake overflow": func(p *probe.Launch) {
			p.Primary.Generation = ^uint64(0)
			p.File.Generation = p.Primary.Generation
			p.Peer.Generation = p.Primary.Generation - 1
		},
		"overflow": func(p *probe.Launch) {
			p.Mode = probe.TwoProjects
			p.Primary.Generation = ^uint64(0)
			p.File.Generation = p.Primary.Generation
			p.Peer.Generation = 6
		},
		"file project":    func(p *probe.Launch) { p.File.Project = p.Peer.Project },
		"file generation": func(p *probe.Launch) { p.File.Generation-- },
		"file job":        func(p *probe.Launch) { p.File.Job++ },
		"cpu":             func(p *probe.Launch) { p.Budget.CPU++ },
		"memory":          func(p *probe.Launch) { p.Budget.Memory-- },
		"tasks":           func(p *probe.Launch) { p.Budget.Tasks = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			wrong := p
			change(&wrong)
			reject(t, encode(t, wrong))
		})
	}
}
