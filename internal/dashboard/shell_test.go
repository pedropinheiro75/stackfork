package dashboard_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
)

// While the first inventory is loading, Docker and Proxy read "checking" in
// the busy state - never failed or off.
func TestLoadingStatusIsBusyNotFailed(t *testing.T) {
	srv, _, _, _ := seedStack(t)
	old := dashboard.IndexWait
	dashboard.IndexWait = 50 * time.Millisecond
	defer func() { dashboard.IndexWait = old }()
	t.Setenv("DOCKER_FAKE_PS_SLEEP", "1")
	body := indexBody(srv)
	for _, id := range []string{"docker-status", "proxy-status"} {
		el := regexp.MustCompile(`<span id="` + id + `" data-state="busy">.*?</span>Checking (Docker|the proxy)&hellip;</span>`).FindString(body)
		if !strings.Contains(el, "led-busy") {
			t.Errorf("#%s must be busy and say Checking while loading", id)
		}
	}
}

func TestSidebarHasEveryView(t *testing.T) {
	srv := newTestServer(t)
	body := doRequest(srv, "GET", "/", "127.0.0.1:55123", nil).Body.String()
	side := regexp.MustCompile(`(?s)<nav class="side".*?</nav>`).FindString(body)
	if side == "" {
		t.Fatal("nav.side missing")
	}
	items := regexp.MustCompile(`(?s)<button[^>]*data-view="([a-z]+)"[^>]*>(.*?)</button>`).FindAllStringSubmatch(side, -1)
	if len(items) != 5 {
		t.Fatalf("want 5 items, got %d:\n%s", len(items), side)
	}
	for i, want := range []struct{ view, name string }{{"environments", "Environments"}, {"repos", "Repositories"}, {"processes", "Processes"}, {"disk", "Disk"}, {"settings", "Settings"}} {
		if items[i][1] != want.view || !strings.Contains(items[i][2], `<span class="side-name">`+want.name+`</span>`) {
			t.Errorf("item %d: got %q %q, want %q %q", i, items[i][1], items[i][2], want.view, want.name)
		}
		if !strings.Contains(body, `id="view-`+want.view+`"`) {
			t.Errorf("missing #view-%s", want.view)
		}
	}
	if !regexp.MustCompile(`data-view="environments"[^>]*aria-current="page"`).MatchString(side) || strings.Count(side, `aria-current`) != 1 {
		t.Errorf("Environments is the one current item:\n%s", side)
	}
}
