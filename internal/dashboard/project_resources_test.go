package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/metrics"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

func resourcesServer(t *testing.T) *Server {
	t.Helper()
	insts := []inventory.Instance{
		{Project: "sf-a", Branch: "main", State: "running", Services: []inventory.Service{
			{Name: "app", Image: "acme-app:dev", Base: "node:22", State: "running", ContainerIDs: []string{"aaaa11112222"}},
			{Name: "db", Image: "postgres:17", Kind: "postgres", State: "running", ContainerIDs: []string{"bbbb11112222"}},
		}},
		{Project: "sf-b", Branch: "feature/x", State: "partial", Lane: 3, View: inventory.View{State: "partial"}, Services: []inventory.Service{
			{Name: "db", Image: "postgres:17", State: "running", ContainerIDs: []string{"cccc11112222"}},
			{Name: "host:web", Label: "web", Kind: "host", State: "running", Host: &inventory.HostInfo{
				PID: 4242, Measured: true, RSSBytes: 300 << 20, CPUPercent: 2.5, StartedAt: "2026-10-26T10:00:00Z"}},
		}},
		{Project: "sf-other", Branch: "main", State: "running", Services: []inventory.Service{{Name: "app", Image: "x:1", State: "running", ContainerIDs: []string{"dddd11112222"}}}},
	}
	s, err := New(t.TempDir(), t.TempDir(), "test", 55512)
	if err != nil {
		t.Fatal(err)
	}
	s.cache.last, s.cache.lastAt = inventory.Inventory{Instances: insts}, time.Now().Add(time.Hour)
	s.RescanAfter = time.Hour
	s.repos.res = &repos.Result{Repos: []repos.Repo{{Name: "acme", Path: "/r/acme", Worktrees: []repos.Worktree{
		{Path: "/r/acme", Branch: "main", Main: true, Instance: &inventory.InstanceRef{Project: "sf-a"}},
		{Path: "/r/acme/.worktrees/x", Branch: "feature/x", Instance: &inventory.InstanceRef{Project: "sf-b"}},
	}}}}
	s.repos.at = time.Now().Add(time.Hour)

	now := time.Unix(2_000_000, 0)
	m := &metrics.Sampler{
		Now: func() time.Time { return now },
		Targets: func() []metrics.Target {
			var all []metrics.Target
			for _, in := range insts {
				all = append(all, resourceTargets(in)...)
			}
			return all
		},
		Docker: func(args ...string) (string, error) {
			if args[0] == "stats" {
				return `{"CPUPerc":"6.25%","MemUsage":"1.5GiB / 2GiB","ID":"aaaa11112222","Name":"sf-a-app-1"}
{"CPUPerc":"0.00%","MemUsage":"100MiB / 2GiB","ID":"bbbb11112222","Name":"sf-a-db-1"}
{"CPUPerc":"1.0%","MemUsage":"50MiB / 2GiB","ID":"cccc11112222","Name":"sf-b-db-1"}
{"CPUPerc":"90%","MemUsage":"1GiB / 2GiB","ID":"dddd11112222","Name":"sf-other-app-1"}`, nil
			}
			return `{"Images":[{"Repository":"postgres","Tag":"17","Size":"400MB"},{"Repository":"acme-app","Tag":"dev","Size":"600MB"}],
"Volumes":[{"Name":"sf-a_pgdata","Size":"800MB"},{"Name":"sf-b_pgdata","Size":"100MB"},{"Name":"sf-other_pgdata","Size":"5GB"}]}`, nil
		},
	}
	m.Tick()
	now = now.Add(10 * time.Second)
	m.Tick()
	m.RefreshDF()
	s.sm = m
	return s
}

func getResources(s *Server, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/project/resources?"+query, nil)
	req.Host = "127.0.0.1:55512"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestProjectResourcesShape(t *testing.T) {
	rec := getResources(resourcesServer(t), "name=acme&range=1h")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var res metrics.Resources
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Range != "1h" || len(res.Series) != 4 || len(res.Services) != 4 {
		t.Fatalf("range=%s series=%d services=%d", res.Range, len(res.Series), len(res.Services))
	}
	kinds := map[string]string{}
	for _, s := range res.Series {
		kinds[s.Checkout+"/"+s.Service] = s.Kind + "/" + s.Where
	}
	want := map[string]string{"main/app": "app/docker", "main/db": "database/docker", "feature/x/db": "database/docker", "feature/x/web": "host-app/host"}
	for k, v := range want {
		if kinds[k] != v {
			t.Errorf("%s = %q, want %q (all: %v)", k, kinds[k], v, kinds)
		}
	}
	// 6.25 + 0 + 1 + 2.5, and nothing from the other repo's instance
	if res.Totals.CPUPct != 9.8 || res.Totals.VolumesBytes != 900e6 || res.Totals.ImagesBytes != 1000e6 || res.Totals.DiskBytes != 1900e6 {
		t.Errorf("totals = %+v", res.Totals)
	}
	if len(res.Images) != 2 || len(res.Disk) != 2 || res.Disk[0].VolumesBytes != 800e6 {
		t.Errorf("images=%v disk=%v", res.Images, res.Disk)
	}
	for _, s := range res.Series {
		if len(s.Points) != 2 {
			t.Errorf("%s has %d points, want 2", s.Service, len(s.Points))
		}
	}
	if web := res.Services[3]; web.PID != 4242 || web.MemBytes != 300<<20 {
		t.Errorf("web = %+v", web)
	}
	// the charts have the colour of each branch, and the tile of each container
	if body := rec.Body.String(); !strings.Contains(body, `"branches":[{"project":"sf-a","branch":"main","lane":0,"state":"running","tiles":{"app":"node","db":"postgres"}},{"project":"sf-b","branch":"feature/x","lane":3,"state":"partial","tiles":{"db":""}}]`) {
		t.Errorf("branches: %s", body)
	}
}

func TestBranchLabel(t *testing.T) {
	for branch, want := range map[string]string{"fix/one": "fix/one", "detached-07c0f1ab99": "detached @ 07c0f1a", "detached-07": "detached-07", "detached-feature-payments": "detached-feature-payments", "detached-07c0f1ab-fix": "detached-07c0f1ab-fix", "x-detached-07c0f1ab99": "x-detached-07c0f1ab99"} {
		if got := branchLabel(branch); got != want {
			t.Errorf("%s: %q, want %q", branch, got, want)
		}
	}
}

// A resource request must not wake Docker for disk sizes when inventory
// can serve the entire dashboard from local state.
func TestProjectResourcesDeferredDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := resourcesServer(t)
		s.cache.last.Instances = s.cache.last.Instances[:1]
		in := &s.cache.last.Instances[0]
		in.Sleeping, in.State = true, inventory.StateStopped
		for i := range in.Services {
			in.Services[i].State = inventory.StateStopped
		}
		s.cache.last.Docker.Deferred = true
		now := s.sm.Now().Add(6 * time.Minute) // disk sizes are stale, history is still available
		s.sm.Now = func() time.Time { return now }
		docker := s.sm.Docker
		var calls []string
		s.sm.Docker = func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			return docker(args...)
		}
		read := func() {
			t.Helper()
			rec := getResources(s, "name=acme&range=1h")
			synctest.Wait()
			var res metrics.Resources
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil {
				t.Fatalf("resources: %d %s", rec.Code, rec.Body)
			}
			if res.DiskDeferred != s.cache.last.Docker.Deferred {
				t.Fatalf("wrong disk deferral flag: %t", res.DiskDeferred)
			}
			if res.IntervalS != 10 || len(res.Series) != 2 || len(res.Series[0].Points) != 2 || res.Totals.DiskBytes != 1800e6 {
				t.Fatalf("lost active sampling, history or cached sizes: %+v", res)
			}
		}
		read()
		if len(calls) != 0 {
			t.Fatalf("deferred resource read called Docker: %v", calls)
		}

		// This project is still stopped, but Docker checks have resumed.
		s.cache.last.Docker = inventory.DockerStatus{Reachable: true}
		read()
		read()
		if len(calls) != 1 || !strings.HasPrefix(calls[0], "system df ") {
			t.Fatalf("expected one disk refresh after deferral, got %v", calls)
		}
	})
}

func TestProjectResourcesErrors(t *testing.T) {
	s := resourcesServer(t)
	if rec := getResources(s, "name=nope&range=1h"); rec.Code != 404 {
		t.Errorf("unknown project: %d", rec.Code)
	}
	if rec := getResources(s, "name=acme&range=2d"); rec.Code != 400 {
		t.Errorf("bad range: %d", rec.Code)
	}
}

// Warm starts the sampler once through the injected StartSampler, and Close stops it.
func TestWarmStartsSamplerOnceAndCloseStopsIt(t *testing.T) {
	s, err := New(t.TempDir(), t.TempDir(), "test", 55512)
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	var stop <-chan struct{}
	s.StartSampler = func(m *metrics.Sampler, ch <-chan struct{}) { starts++; stop = ch }
	s.Warm()
	s.Warm()
	if starts != 1 {
		t.Fatalf("starts = %d, want 1", starts)
	}
	select {
	case <-stop:
		t.Fatal("stopped before Close")
	default:
	}
	s.Close()
	s.Close()
	select {
	case <-stop:
	default:
		t.Fatal("Close did not stop the sampler")
	}
}

func TestResourceReplacement(t *testing.T) {
	s := resourcesServer(t)
	s.cache.last.Docker.Reachable = true
	card := func() string {
		t.Helper()
		inv, err := s.cardInventory()
		if err != nil {
			t.Fatal(err)
		}
		return inv.Instances[0].Memory
	}
	if got := card(); got != "1636 MiB" {
		t.Fatalf("original card memory = %q", got)
	}
	s.cache.last.Instances[0].Services[0].ContainerIDs = []string{"ffff11112222"}
	if got := card(); got != "" {
		t.Fatalf("stale card memory = %q", got)
	}
	rec := getResources(s, "name=acme&range=1h")
	var res metrics.Resources
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || len(res.Services) != 4 || !res.Services[0].SampleMissing || res.Services[1].SampleMissing || res.Totals.MemBytes != 450<<20 {
		t.Fatalf("resources after replacement: %d %s", rec.Code, rec.Body)
	}
}
