package metrics

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

var mib, gib = float64(1 << 20), float64(1 << 30)

func TestSamplerParseStats(t *testing.T) {
	out := `{"CPUPerc":"0.00%","MemUsage":"24.24MiB / 7.817GiB","Name":"sf-a-postgres-1"}
{"CPUPerc":"6.25%","MemUsage":"1.2GiB / 2GiB","ID":"aaaa11112222","Name":"sf-a-app-1"}
not json
{"CPUPerc":"--","MemUsage":"-- / --","Name":"sf-a-dead-1"}`
	got := parseStats(out)
	if len(got) != 2 {
		t.Fatalf("want 2 rows, got %d: %+v", len(got), got)
	}
	if got[0].Name != "sf-a-postgres-1" || got[0].CPU != 0 || got[0].Mem != int64(24.24*mib) {
		t.Errorf("row0 = %+v", got[0])
	}
	if got[1].CPU != 6.25 || got[1].Mem != int64(1.2*gib) || got[1].Limit != 2<<30 {
		t.Errorf("row1 = %+v", got[1])
	}
}

func TestSamplerParseDF(t *testing.T) {
	out := `{"Images":[{"Repository":"postgres","Tag":"17","Size":"459.3MB"},{"Repository":"<none>","Tag":"<none>","Size":"1MB"}],
"Volumes":[{"Name":"sf-a_pgdata","Size":"854.6MB"},{"Name":"other","Size":"N/A"}]}`
	df, err := parseDF(out)
	if err != nil {
		t.Fatal(err)
	}
	if df.images["postgres:17"] != 459300000 || df.volumes["sf-a_pgdata"] != 854600000 || df.volumes["other"] != 0 {
		t.Errorf("df = %+v", df)
	}
	if _, ok := df.images["<none>:<none>"]; ok {
		t.Error("untagged image kept")
	}
	if _, err := parseDF("garbage"); err == nil {
		t.Error("want error")
	}
}

func TestSamplerRingRetentionAndRange(t *testing.T) {
	var r ring
	t0 := time.Unix(1_000_000, 0)
	for i := 0; i < 8*360; i++ { // 8 h at 10 s
		r.add(point{T: t0.Add(time.Duration(i) * 10 * time.Second).Unix(), CPU: 1, Mem: 1}, retention)
	}
	now := t0.Add(8 * 360 * 10 * time.Second)
	if n := len(r.points()); n > 6*360+1 {
		t.Fatalf("kept %d points, want at most %d", n, 6*360+1)
	}
	if got := r.since(now.Add(-15 * time.Minute).Unix()); len(got) != 90 {
		t.Errorf("15m slice = %d, want 90", len(got))
	}
}

func fixture(t *testing.T) (*Sampler, *time.Time, *string) {
	now := time.Unix(2_000_000, 0)
	stats := `{"CPUPerc":"10.0%","MemUsage":"100MiB / 1GiB","ID":"aaaa11112222","Name":"sf-a-app-1"}`
	s := &Sampler{
		Docker: func(args ...string) (string, error) {
			if args[0] == "stats" {
				if stats == "ERR" {
					return "", errors.New("docker down")
				}
				return stats, nil
			}
			return `{"Images":[{"Repository":"app","Tag":"dev","Size":"1GB"}],"Volumes":[{"Name":"sf-a_data","Size":"2GB"}]}`, nil
		},
		Now: func() time.Time { return now },
		Targets: func() []Target {
			return []Target{
				{Project: "sf-a", Checkout: "main", Service: "app", Kind: "app", Where: "docker", ContainerIDs: []string{"aaaa11112222"}, Image: "app:dev", State: "running"},
				{Project: "sf-a", Checkout: "main", Service: "web", Kind: "host-app", Where: "host", State: "running", PID: 5, HostMeasured: true, HostCPU: 3, HostRSS: 1 << 20},
			}
		},
	}
	return s, &now, &stats
}

func TestSnapshotMissingSample(t *testing.T) {
	s, now, stats := fixture(t)
	targets := s.Targets()
	check := func(app, web bool) Resources {
		t.Helper()
		res := s.Snapshot(targets, time.Hour)
		data, err := json.Marshal(res.Services)
		if err != nil {
			t.Fatal(err)
		}
		var rows []map[string]any
		if err := json.Unmarshal(data, &rows); err != nil {
			t.Fatal(err)
		}
		for i, missing := range []bool{app, web} {
			if v, ok := rows[i]["sample_missing"]; ok != missing || (ok && v != true) {
				t.Fatalf("%s sample_missing = %v, want flag present only when missing (%v)", targets[i].Service, v, missing)
			}
		}
		return res
	}
	check(true, true)
	s.Targets = func() []Target { return targets }
	*stats = "ERR"
	s.Tick()
	check(true, false)
	*stats = `{"CPUPerc":"0.00%","MemUsage":"0B / 1GiB","ID":"aaaa11112222","Name":"sf-a-app-1"}`
	s.Tick()
	if r := check(false, false); r.Services[0].MemBytes != 0 || r.Services[0].CPUPct != 0 {
		t.Fatal("expected measured zero")
	}
	*stats = "ERR"
	s.Tick()
	if r := check(false, false); r.StatsError == "" {
		t.Fatal("missing warning on retained sample")
	}
	targets[0].State = "stopped"
	*now = now.Add(time.Minute)
	s.Tick()
	check(false, false)
	targets[0].State = "running"
	if r := check(true, false); len(r.Series[0].Points) != 1 || r.SampledAt == "" {
		t.Fatal("missing history across restart")
	}
	targets[1].HostMeasured = false
	*stats = `{"CPUPerc":"2%","MemUsage":"1MiB / 1GiB","ID":"aaaa11112222","Name":"sf-a-app-1"}`
	s.Tick()
	if r := check(false, true); r.Totals.MemBytes != 1<<20 {
		t.Fatalf("available subtotal = %+v", r.Totals)
	}
}

func TestSamplerTickSamplesAndGap(t *testing.T) {
	s, now, stats := fixture(t)
	s.Tick()
	*now = now.Add(10 * time.Second)
	s.Tick()
	*stats = "" // container gone from docker stats: stopped, no point
	*now = now.Add(10 * time.Second)
	s.Tick()
	*stats = `{"CPUPerc":"20.0%","MemUsage":"200MiB / 1GiB","ID":"aaaa11112222","Name":"sf-a-app-1"}`
	*now = now.Add(60 * time.Second)
	s.Tick()
	app := s.ring(s.Targets()[0]).points()
	if len(app) != 3 {
		t.Fatalf("app points = %v, want 3 (gap on the stopped tick)", app)
	}
	if app[2].T-app[1].T != 70 {
		t.Errorf("gap = %d s, want 70", app[2].T-app[1].T)
	}
	if h := s.ring(s.Targets()[1]).points(); len(h) != 4 || h[0].Mem != 1<<20 {
		t.Errorf("host points = %v", h)
	}
}

func TestSamplerStatsErrorKeepsHostSamples(t *testing.T) {
	s, _, stats := fixture(t)
	*stats = "ERR"
	s.Tick()
	if s.StatsError() == "" || len(s.ring(s.Targets()[0]).points()) != 0 || len(s.ring(s.Targets()[1]).points()) != 1 {
		t.Errorf("err=%q", s.StatsError())
	}
}

func TestSamplerIntervalSwitch(t *testing.T) {
	s, now, _ := fixture(t)
	if s.Interval() != 60*time.Second {
		t.Error("idle should be 60s")
	}
	s.Touch(false)
	if s.Interval() != 10*time.Second {
		t.Error("touched should be 10s")
	}
	*now = now.Add(31 * time.Second)
	if s.Interval() != 60*time.Second {
		t.Error("should fall back to 60s after 30s")
	}
}

func TestSamplerSnapshotShape(t *testing.T) {
	s, now, _ := fixture(t)
	s.Tick()
	s.RefreshDF()
	*now = now.Add(10 * time.Second)
	s.Tick()
	res := s.Snapshot(s.Targets(), time.Hour)
	b, _ := json.Marshal(res)
	var m map[string]any
	json.Unmarshal(b, &m)
	for _, k := range []string{"range", "since", "interval_s", "short_history", "machine", "totals", "series", "services", "disk", "images"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q in %s", k, b)
		}
	}
	if res.Totals.VolumesBytes != 2e9 || res.Totals.ImagesBytes != 1e9 || res.Totals.DiskBytes != 3e9 {
		t.Errorf("totals = %+v", res.Totals)
	}
	if res.Totals.CPUPct != 13 || res.Services[0].MemLimitBytes != 1<<30 {
		t.Errorf("cpu=%v svc=%+v", res.Totals.CPUPct, res.Services[0])
	}
	if !res.ShortHistory {
		t.Error("short history expected")
	}
}

func TestRingAddDoesNotCopyTheBuffer(t *testing.T) {
	var r ring
	var i int64
	for ; i < 3*360; i++ { // past retention, so the oldest points drop
		r.add(point{T: 1_000_000 + i*10, CPU: 1, Mem: 1}, retention)
	}
	if n := testing.AllocsPerRun(200, func() { i++; r.add(point{T: 1_000_000 + i*10}, retention) }); n > 0.1 {
		t.Errorf("%.2f allocations per add", n)
	}
	if n := len(r.points()); n > 6*360+1 || r.points()[0].T < 1_000_000+(i-6*360)*10 {
		t.Errorf("kept %d points", n)
	}
}

// A missing sample must disappear from both the Project page and the card.
func checkMissingUsage(t *testing.T, s *Sampler, target Target, points int) {
	t.Helper()
	targets := []Target{target}
	r := s.Snapshot(targets, retention)
	v := r.Services[0]
	if !v.SampleMissing || v.MemBytes != 0 || v.CPUPct != 0 || v.MemLimitBytes != 0 || r.Totals.MemBytes != 0 || r.Totals.CPUPct != 0 {
		t.Errorf("stale project reading: %+v, totals %+v", v, r.Totals)
	}
	if n, ok := s.Memory(targets); ok || n != 0 {
		t.Errorf("stale card reading: %d, known %t", n, ok)
	}
	if n := len(r.Series[0].Points); n != points {
		t.Errorf("history has %d points, want %d", n, points)
	}
}

func TestUsageAfterAbsence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gap    time.Duration
		tick   bool
		points int
	}{
		{"brief", time.Minute, true, 1},
		{"expired", 7 * time.Hour, true, 0},
		{"before_tick", 7 * time.Hour, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now, _ := fixture(t)
			targets := s.Targets
			app := targets()[:1]
			s.Tick()
			*now = now.Add(tc.gap)
			if tc.tick {
				s.Targets = func() []Target { return nil }
				s.Tick()
				s.Targets = targets
			}
			checkMissingUsage(t, s, app[0], tc.points)
			s.Tick()
			if n, ok := s.Memory(app); !ok || n != 100<<20 || s.Snapshot(app, retention).Services[0].SampleMissing {
				t.Fatalf("no new reading after return: %d, known %t", n, ok)
			}
		})
	}
}

func TestUsageHostIdentity(t *testing.T) {
	for _, name := range []string{"pid", "started"} {
		t.Run(name, func(t *testing.T) {
			s, now, _ := fixture(t)
			host := s.Targets()[1:]
			s.Targets = func() []Target { return host }
			host[0].StartedAt = *now
			s.Tick()
			*now = now.Add(3 * time.Second)
			if name == "pid" {
				host[0].PID = 9
			} else {
				host[0].StartedAt = *now
			}
			checkMissingUsage(t, s, host[0], 1)
			host[0].HostRSS = 3 << 20
			s.Tick()
			r := s.Snapshot(host, retention)
			if n, ok := s.Memory(host); !ok || n != 3<<20 || r.Totals.MemBytes != n || len(r.Series[0].Points) != 2 {
				t.Fatalf("replacement sample: %d, known %t, %+v", n, ok, r)
			}
		})
	}
}

func TestUsageSameName(t *testing.T) {
	s, _, _ := fixture(t)
	targets := s.Targets()
	targets[1].Service = targets[0].Service
	s.Targets = func() []Target { return targets }
	s.Tick()
	r := s.Snapshot(targets, retention)
	if n, ok := s.Memory(targets); !ok || n != 101<<20 || r.Totals.MemBytes != n {
		t.Errorf("combined memory: %d, known %t, totals %+v", n, ok, r.Totals)
	}
	for i, want := range []int64{100 << 20, 1 << 20} {
		if r.Services[i].MemBytes != want || len(r.Series[i].Points) != 1 || int64(r.Series[i].Points[0][2]) != want {
			t.Errorf("mixed sources: %+v, %+v", r.Services[i], r.Series[i])
		}
	}
}

func TestUsageDuringStatsError(t *testing.T) {
	s, now, stats := fixture(t)
	targets := s.Targets()
	s.Targets = func() []Target { return targets }
	s.Tick()
	*stats = "ERR"
	*now = now.Add(time.Minute)
	s.Tick()
	app := targets[:1]
	r := s.Snapshot(app, retention)
	if r.StatsError == "" || r.Totals.MemBytes != 100<<20 || r.Services[0].SampleMissing {
		t.Fatalf("missing last reading or warning: %+v", r)
	}
	if _, ok := s.Memory(app); ok {
		t.Fatal("card accepted stale Docker reading")
	}
	// A failing stats call for another service must not preserve a stopped app.
	targets[0].State = "stopped"
	targets = append(targets, Target{Project: "sf-b", Service: "db", State: "running", Where: "docker"})
	s.Tick()
	targets[0].State = "running"
	checkMissingUsage(t, s, targets[0], 1)
}

func TestUsageErrorExpiry(t *testing.T) {
	s, now, stats := fixture(t)
	app := s.Targets()[:1]
	s.Tick()
	*stats = "ERR"
	*now = now.Add(retention)
	s.Tick()
	if r := s.Snapshot(app, retention); r.Totals.MemBytes != 100<<20 || r.StatsError == "" {
		t.Fatal("lost last Docker reading at retention boundary")
	}
	*now = now.Add(time.Second)
	s.Tick()
	checkMissingUsage(t, s, app[0], 0)
}

func TestTickPrunesRingsOlderThanRetention(t *testing.T) {
	s, now, _ := fixture(t)
	s.Tick()
	*now = now.Add(retention + time.Minute)
	targets := s.Targets
	s.Targets = func() []Target { return nil } // the service is gone for good
	s.Tick()
	s.Targets = targets
	s.mu.Lock()
	n, current := len(s.rings), len(s.last)
	s.mu.Unlock()
	if current != 0 {
		t.Errorf("%d current readings kept", current)
	}
	if n != 0 {
		t.Errorf("%d rings kept", n)
	}
}

func TestFailedStatsKeepsTheLastValues(t *testing.T) {
	s, _, stats := fixture(t)
	s.Tick()
	*stats = "ERR"
	s.Tick()
	res := s.Snapshot(s.Targets(), 15*time.Minute)
	if res.Totals.MemBytes != 100<<20+1<<20 {
		t.Errorf("totals after a failed tick: %+v", res.Totals)
	}
	if n := len(s.ring(s.Targets()[0]).points()); n != 1 {
		t.Errorf("a failed tick adds no container point, got %d", n)
	}
}

func TestFailedDFBacksOff(t *testing.T) {
	s, now, _ := fixture(t)
	works := s.Docker
	calls := 0
	s.Docker = func(args ...string) (string, error) {
		calls++
		return "", errors.New("daemon busy")
	}
	// what the page can say about the sizes
	says := func(pending, failed bool) {
		t.Helper()
		if r := s.Snapshot(s.Targets(), time.Hour); r.DiskPending != pending || r.DiskFailed != failed {
			t.Errorf("pending %t, failed %t, want %t, %t", r.DiskPending, r.DiskFailed, pending, failed)
		}
	}
	says(true, false) // nobody counted yet, and 0 is a size
	wait := func() {
		for i := 0; i < 200; i++ {
			s.mu.Lock()
			busy := s.dfBusy
			s.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	s.Touch(true)
	wait()
	s.Touch(true)
	wait()
	if calls != 1 {
		t.Fatalf("df called %d times, want 1 (back off after a failure)", calls)
	}
	says(false, true)
	*now = now.Add(61 * time.Second)
	s.Touch(true)
	wait()
	if calls != 2 {
		t.Errorf("df called %d times after 61 s, want 2", calls)
	}
	began, answer := make(chan struct{}), make(chan struct{})
	s.Docker = func(args ...string) (string, error) {
		close(began)
		<-answer
		return works(args...)
	}
	*now = now.Add(61 * time.Second)
	s.Touch(true)
	<-began
	says(true, false) // the next try
	close(answer)
	wait()
	says(false, false)
	s.Docker = func(args ...string) (string, error) { return "", errors.New("daemon busy") }
	*now = now.Add(6 * time.Minute)
	s.Touch(true)
	wait()
	says(false, false) // it has the sizes from before
}

func TestTouchWakesRun(t *testing.T) {
	s, _, _ := fixture(t)
	s.Now = nil // real clock
	ticks := make(chan struct{}, 10)
	inner := s.Targets
	s.Targets = func() []Target { ticks <- struct{}{}; return inner() }
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { s.Run(stop); close(done) }()
	defer func() { close(stop); <-done }()
	<-ticks // the first tick
	time.Sleep(1100 * time.Millisecond)
	s.Touch(true)
	select {
	case <-ticks:
	case <-time.After(2 * time.Second):
		t.Fatal("no tick within 2 s of Touch")
	}
}

func TestIdleMemoryPerEnvironment(t *testing.T) {
	now := time.Now()
	s := &Sampler{sampled: now, last: map[serviceKey]latest{
		{"a", "web", ""}: {at: now.Unix(), mem: 3},
		{"b", "web", ""}: {at: now.Unix(), mem: 42},
		{"a", "db", ""}:  {at: now.Unix(), mem: 4},
	}}
	targets := []Target{{Project: "a", Service: "web", State: "running"}, {Project: "a", Service: "db", State: "running"}}
	if n, ok := s.Memory(targets); !ok || n != 7 {
		t.Fatalf("memory %d, known %v", n, ok)
	}
	targets[0].State = "stopped"
	if n, ok := s.Memory(targets); !ok || n != 4 {
		t.Fatalf("stale sample %d", n)
	}
	targets[1].Service = "missing"
	if _, ok := s.Memory(targets); ok {
		t.Fatal("reported incomplete sample")
	}
}

func TestUsageDockerIdentity(t *testing.T) {
	s, now, stats := fixture(t)
	app := s.Targets()[:1]
	s.Targets = func() []Target { return app }
	s.Tick()
	// Inventory saw a replacement before the next stats tick.
	app[0].ContainerIDs = []string{"bbbb11112222"}
	checkMissingUsage(t, s, app[0], 1)
	*stats = "ERR"
	s.Tick()
	checkMissingUsage(t, s, app[0], 1)
	if s.StatsError() == "" {
		t.Fatal("missing stats error")
	}
	*now = now.Add(time.Minute)
	*stats = `{"ID":"bbbb11112222","CPUPerc":"2%","MemUsage":"20MiB / 1GiB","Name":"sf-a-app-1"}`
	s.Tick()
	res := s.Snapshot(app, retention)
	if n, ok := s.Memory(app); !ok || n != 20<<20 || res.Services[0].CPUPct != 2 || len(res.Series[0].Points) != 2 {
		t.Fatalf("replacement reading: %d, known %t, %+v", n, ok, res)
	}
	// This time stats saw the replacement first.
	*stats = `{"ID":"cccc11112222","CPUPerc":"3%","MemUsage":"30MiB / 1GiB","Name":"sf-a-app-1"}`
	s.Tick()
	checkMissingUsage(t, s, app[0], 2)
	app[0].ContainerIDs = []string{"cccc11112222"}
	checkMissingUsage(t, s, app[0], 2)
}

func TestUsageDockerReplicas(t *testing.T) {
	s, _, stats := fixture(t)
	app := s.Targets()[:1]
	app[0].ContainerIDs = []string{"aaaa11112222", "bbbb11112222"}
	s.Targets = func() []Target { return app }
	first := *stats
	second := `{"ID":"bbbb11112222","CPUPerc":"2%","MemUsage":"20MiB / 1GiB","Name":"sf-a-app-2"}`
	*stats = second + "\n" + first
	s.Tick()
	if n, ok := s.Memory(app); !ok || n != 120<<20 || s.Snapshot(app, retention).Totals.CPUPct != 12 {
		t.Fatalf("replica total: %d, known %t", n, ok)
	}
	app[0].ContainerIDs = []string{"aaaa11112222"}
	checkMissingUsage(t, s, app[0], 1)
	s.Tick() // stats still show two
	checkMissingUsage(t, s, app[0], 1)
	app[0].ContainerIDs = []string{"aaaa11112222", "bbbb11112222"}
	*stats = first // stats show only one
	s.Tick()
	checkMissingUsage(t, s, app[0], 1)
	app[0].ContainerIDs = []string{""}
	*stats = `{"CPUPerc":"0%","MemUsage":"0B / 1GiB","Name":"sf-a-app-1"}`
	s.Tick()
	checkMissingUsage(t, s, app[0], 1)
}
