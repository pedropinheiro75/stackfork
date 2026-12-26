package state

import (
	"os"
	"slices"
	"testing"
	"time"
)

// The start of a process has another form on each system. The warning needs the same process
// in all of them, and goes when the app has a new one.
func TestProxyStaleAppsKnowsEveryStart(t *testing.T) {
	for system, c := range map[string]struct{ start, later string }{
		"macOS":   {"2020-01-02T12:00:00Z", "2020-01-02T12:00:01Z"},
		"Linux":   {"jiffies:4711", "jiffies:47110"},
		"Windows": {"filetime:132223104000000000", "filetime:132223104000000001"},
	} {
		t.Run(system, func(t *testing.T) {
			dir := t.TempDir()
			api, web := HostProc{PID: 50, StartedAt: c.start}, HostProc{PID: 60, StartedAt: c.start}
			SetProxyStale(dir, []string{"api", "web"}, map[string]HostProc{"api": api, "web": web, "job": api})
			all := func(HostProc) bool { return true }
			for name, now := range map[string]struct {
				procs   map[string]HostProc
				running func(HostProc) bool
				want    []string
			}{
				"the same processes":          {map[string]HostProc{"api": api, "web": web, "job": api}, all, []string{"api", "web"}},
				"a new one with the same pid": {map[string]HostProc{"api": {PID: 50, StartedAt: c.later}, "web": web}, all, []string{"web"}},
				"a new one at the same time":  {map[string]HostProc{"api": {PID: 51, StartedAt: c.start}, "web": web}, all, []string{"web"}},
				"the process of another app":  {map[string]HostProc{"api": web, "web": web}, all, []string{"web"}},
				"no longer registered":        {map[string]HostProc{"web": web}, all, []string{"web"}},
				"registered but gone":         {map[string]HostProc{"api": api, "web": web}, func(p HostProc) bool { return p.PID != 50 }, []string{"web"}},
			} {
				if got := proxyStaleApps(dir, now.procs, now.running); !slices.Equal(got, now.want) {
					t.Errorf("%s: %v, want %v", name, got, now.want)
				}
			}
		})
	}
}

// A real process, with the start that this system gives it.
func TestProxyStaleAppsLooksAtTheProcess(t *testing.T) {
	start, err := ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	procs := map[string]HostProc{
		"api":  {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args},
		"gone": {PID: os.Getpid(), StartedAt: "1970-01-01T00:00:00Z", Cmdline: os.Args}, // its pid is ours now
		"none": {PID: 1},
	}
	SetProxyStale(dir, []string{"api", "gone", "none"}, procs)
	if got := ProxyStaleApps(dir, procs); !slices.Equal(got, []string{"api"}) {
		t.Errorf("%v", got)
	}
	SetProxyStale(dir, nil, procs)
	if got := ProxyStaleApps(dir, procs); len(got) != 0 {
		t.Errorf("a cleared record: %v", got)
	}
}

// A record of an older version has only names: the time of the file decides.
func TestProxyStaleAppsReadsARecordOfNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(proxyStalePath(dir), []byte("api\nweb\njob\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2020, 1, 2, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(proxyStalePath(dir), at, at); err != nil {
		t.Fatal(err)
	}
	procs := map[string]HostProc{
		"api": {PID: 50, StartedAt: "2020-01-02T11:59:00Z"},
		"web": {PID: 60, StartedAt: "2020-01-02T12:01:00Z"}, // started again since then
		"job": {PID: 70, StartedAt: "jiffies:4711"},         // nothing to compare with the file
	}
	if got := proxyStaleApps(dir, procs, func(HostProc) bool { return true }); !slices.Equal(got, []string{"api"}) {
		t.Errorf("%v", got)
	}
	if got := proxyStaleApps(dir, procs, func(HostProc) bool { return false }); len(got) != 0 {
		t.Errorf("none of them runs: %v", got)
	}
}
