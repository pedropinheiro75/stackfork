package dashboard

import (
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

const hostileName = `<img src=x onerror=alert(1)>`

func running(i *inventory.Instance) { i.State = inventory.StateRunning }

// The web process can answer while its database is still down.
func partialApp(pending bool, wake string) inventory.Instance {
	return runInst(nil, func(i *inventory.Instance) {
		i.State, i.IdlePending, i.WakeURL = inventory.StatePartial, pending, wake
		i.IdleMinutes = 30
		i.Apps = []inventory.AppLink{
			{Label: "App", Source: "entry", Running: true, URL: "http://127.0.0.1:21001"},
			{Label: "Docs", Source: "link", Running: true, URL: "http://127.0.0.1:21002"},
		}
	})
}

// What Open visits, and the other addresses in the menu.
var entryCases = []struct {
	name string
	inst inventory.Instance
	want []string
	not  []string
}{
	{"pending partial with wake", partialApp(true, "http://branch.localhost"), []string{
		`href="http://branch.localhost" target="_blank" rel="noopener" data-key="P/wake"`, `>Start manually<`, `>Open Docs</span>`,
	}, []string{"Open App", "21001", `data-key="P/up"`}},
	{"pending partial without wake", partialApp(true, ""), []string{
		`data-key="P/up"`, `>Start manually</button>`, `>Open Docs</span>`,
	}, []string{"Open App", "21001", `/wake"`}},
	{"ordinary partial", partialApp(false, ""), []string{
		`data-key="P/up" title="Start the stopped services">Start</button>`, `data-key="P/open" aria-label="Open App of acme-web feature-login"`, `>Open Docs</span>`,
	}, []string{`/wake"`}},
	{"running entry and links", runInst(nil, func(i *inventory.Instance) {
		running(i)
		i.Apps = []inventory.AppLink{
			{Label: "App", Source: "entry", Running: true, URL: "http://acme.localhost:26607/app", Direct: "http://127.0.0.1:20060/app"},
			{Label: "Dashboard", Source: "link", Running: true, URL: "http://127.0.0.1:20061/admin"},
			{Label: "Email", Source: "link", Running: true, URL: "http://127.0.0.1:20062"},
		}
	}), []string{
		`<a class="icon-btn icon-btn-line" href="http://acme.localhost:26607/app" target="_blank" rel="noopener" data-key="P/open" aria-label="Open App of acme-web feature-login" title="Open App: http://acme.localhost:26607/app">`,
		`<a class="twig-address" href="http://acme.localhost:26607/app" target="_blank" rel="noopener" data-key="P/address" title="http://acme.localhost:26607/app">acme.localhost:26607/app</a>`,
		`data-key="P/menu/link0" href="http://127.0.0.1:20061/admin"`, `>Open Dashboard</span>`,
		`data-key="P/menu/link1" href="http://127.0.0.1:20062"`, `>Open Email</span>`,
	}, []string{"Open App</span>"}},
	{"a stopped branch has no address to open", runInst(nil, func(i *inventory.Instance) {
		i.Hostname = "acme-web-feature-login.localhost"
		i.Apps = []inventory.AppLink{
			{Label: "App", Source: "entry", URL: "http://127.0.0.1:20060/app"},
			{Label: "Dashboard", Source: "link", URL: "http://127.0.0.1:20061"},
		}
	}), []string{`<span class="twig-address" title="acme-web-feature-login.localhost">acme-web-feature-login.localhost</span>`,
		`data-key="P/menu/link0" disabled title="starts with the stack"><span class="menu-label">Open Dashboard</span><span class="menu-hint">not running</span></button>`}, []string{"href=", "Open App"}},
	{"a named link without its service says why", runInst(nil, func(i *inventory.Instance) {
		running(i)
		i.Apps = []inventory.AppLink{{Label: "Mail", Source: "link", Warning: "link mail:8025 is not in this stack"}, {Label: "web", Source: "service", URL: "http://127.0.0.1:1"}}
	}), []string{`disabled title="link mail:8025 is not in this stack"><span class="menu-label">Open Mail</span><span class="menu-hint">not available</span>`}, []string{"Open web"}},
	{"an entry without its service is a warning", runInst(nil, func(i *inventory.Instance) {
		running(i)
		i.Apps = []inventory.AppLink{
			{Label: "App", Source: "entry", Warning: "entry nginx:80 is not in this stack"},
			{Label: "Mail", Source: "link", Running: true, URL: "http://127.0.0.1:1025"},
		}
		i.Warnings = []string{"entry nginx:80 is not in this stack"}
	}), []string{`data-notice="warnings"`, `<li>entry nginx:80 is not in this stack</li>`, ">Open Mail</span>"}, []string{`data-key="P/open"`}},
	{"a hostile link name is escaped", runInst(nil, func(i *inventory.Instance) {
		running(i)
		i.Apps = []inventory.AppLink{{Label: hostileName, Source: "link", Running: true, URL: "http://127.0.0.1:1/x"}}
	}), []string{`>Open &lt;img src=x onerror=alert(1)&gt;</span>`}, []string{"<img src=x"}},
	{"an address that is not for a browser", runInst(nil, func(i *inventory.Instance) {
		running(i)
		i.Apps = []inventory.AppLink{{Label: "Queue", Source: "link", Running: true, URL: "javascript:alert(1)"}}
	}), nil, []string{"javascript:", "Open Queue"}},
	{"a guessed app", runInst(nil, func(i *inventory.Instance) {
		running(i)
		i.Apps = []inventory.AppLink{{Label: "App", Source: "service", Service: "web", Running: true, URL: "http://127.0.0.1:3000", Guessed: true}}
	}), []string{`data-key="P/open"`, `>127.0.0.1:3000</a>`}, nil},
	{"an app that only the knowledge file knows", runInst(nil, func(i *inventory.Instance) {
		i.Apps = []inventory.AppLink{{Label: "App", Source: "knowledge", Hint: "run `npm run dev`"}}
	}), []string{`data-key="P/menu/host" data-copy="run`, ">How to run the local app<"}, []string{"href="}},
}

func init() {
	for _, c := range entryCases {
		c.name = "entry: " + c.name
		rowCases = append(rowCases, c)
	}
}

// Open App follows the entry; a link chip never stands in for a missing entry.
func TestOpenAppPrefersEntry(t *testing.T) {
	openApp := func(apps []inventory.AppLink, none bool) *inventory.Action {
		return decided(inventory.Instance{State: inventory.StateRunning, Apps: apps, EntryNone: none}).View.Action(inventory.ActOpen)
	}
	link := inventory.AppLink{Label: "Dashboard", Source: "link", Running: true, URL: "http://l"}
	svc := inventory.AppLink{Label: "App", Source: "service", Running: true, URL: "http://s"}
	ent := inventory.AppLink{Label: "App", Source: "entry", Running: true, URL: "http://e"}
	if a := openApp([]inventory.AppLink{link, ent, svc}, false); a == nil || a.URL != "http://e" {
		t.Fatalf("entry first: %+v", a)
	}
	if a := openApp([]inventory.AppLink{{Label: "App", Source: "entry", Warning: "w"}, link, svc}, false); a != nil {
		t.Fatalf("a missing entry must not fall back: %+v", a)
	}
	if a := openApp([]inventory.AppLink{link, svc}, false); a == nil || a.URL != "http://s" {
		t.Fatalf("guessed strip: %+v", a)
	}
	if a := openApp([]inventory.AppLink{svc}, true); a != nil {
		t.Errorf("entry none must not guess: %+v", a)
	}
	if a := openApp([]inventory.AppLink{svc, {Label: "App", Source: "route", Running: true, URL: "http://r"}}, true); a == nil || a.URL != "http://r" {
		t.Errorf("a host route wins over none: %+v", a)
	}
	if a := openApp([]inventory.AppLink{link}, false); a != nil {
		t.Fatalf("a link alone is not the app: %+v", a)
	}
}
