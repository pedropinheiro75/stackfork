package dashboard_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/cli"
	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// prepareWithSecret re-prepares an already-prepared fixture instance with a
// named secret (env:SF_TEST_DASHBOARD_LOGS_CANARY), so its manifest carries
// a reference the dashboard's log redaction can resolve.
func prepareWithSecret(t *testing.T, newBase, project string) string {
	t.Helper()
	m, err := state.ReadManifest(filepath.Join(newBase, project, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	composePath := filepath.Join(m.Root, "compose.yaml")
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"--root", m.Root, "--state-dir", newBase,
		"--secret", "npm_token=env:SF_TEST_DASHBOARD_LOGS_CANARY",
		"prepare", "--force", "-f", composePath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("prepare with secret failed: %s", errBuf.String())
	}
	return m.Root
}

func getLogs(t *testing.T, srv *dashboard.Server, host, project, extraQuery string) *httptest.ResponseRecorder {
	t.Helper()
	url := "/api/logs?project=" + project
	if extraQuery != "" {
		url += "&" + extraQuery
	}
	req := httptest.NewRequest("GET", url, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

type logLine struct {
	Service, Time, Text string
	Before              bool
}

// logLines reads the answer of GET /api/logs, one JSON object per line.
func logLines(t *testing.T, rec *httptest.ResponseRecorder) (out []logLine) {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("GET /api/logs: status %d, body %s", rec.Code, rec.Body.String())
	}
	for text := range strings.Lines(rec.Body.String()) {
		var l logLine
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatalf("%v: %q", err, text)
		}
		out = append(out, l)
	}
	return out
}

// Without follow the answer ends after the last lines of each container.
func TestLogsTailDefault(t *testing.T) {
	newBase, legacyBase, project := preparedFixture(t)
	t.Setenv("DOCKER_FAKE_LOGS", "web-1  | 2026-12-26T14:02:11Z listening on :3000\n")
	calls := filepath.Join(t.TempDir(), "docker.log")
	t.Setenv("DOCKER_FAKE_LOG", calls)
	srv, err := dashboard.New(newBase, legacyBase, "test", 55401)
	if err != nil {
		t.Fatal(err)
	}
	got := logLines(t, getLogs(t, srv, "127.0.0.1:55401", project, ""))
	if want := (logLine{Service: "web", Time: "2026-12-26T14:02:11.000000000Z", Text: "listening on :3000"}); len(got) != 1 || got[0] != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
	if b, _ := os.ReadFile(calls); !strings.HasSuffix(strings.TrimSpace(string(b)), " --profile * logs --no-color --timestamps --tail 500") {
		t.Errorf("%s", b)
	}
	for query, code := range map[string]int{"tail=x": 400, "tail=-1": 400, "tail=10001": 400, "tail=0": 200} {
		if rec := getLogs(t, srv, "127.0.0.1:55401", project, query); rec.Code != code {
			t.Errorf("%s: %d", query, rec.Code)
		}
	}
	if rec := getLogs(t, srv, "127.0.0.1:55401", "sf-none-0123456789ab", ""); rec.Code != 404 {
		t.Errorf("an unknown environment: %d", rec.Code)
	}
}

// TestLogsCanarySecretRedacted covers task 4.3's check: a canary secret in
// log output is redacted the same way `stackfork logs` redacts it.
func TestLogsCanarySecretRedacted(t *testing.T) {
	newBase, legacyBase, project := preparedFixture(t)
	const canary = "canary-dashboard-logs-4-3"
	t.Setenv("SF_TEST_DASHBOARD_LOGS_CANARY", canary)

	// Re-prepare with a named secret so the manifest carries a reference
	// to resolve at log time (mirrors internal/cli's own canary test).
	prepareWithSecret(t, newBase, project)

	t.Setenv("DOCKER_FAKE_LOGS", "app-1  | token is "+canary+"\n")
	srv, err := dashboard.New(newBase, legacyBase, "test", 55402)
	if err != nil {
		t.Fatal(err)
	}
	rec := getLogs(t, srv, "127.0.0.1:55402", project, "")
	if rec.Code != 200 {
		t.Fatalf("GET /api/logs: status %d, body %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), canary) {
		t.Fatalf("logs leaked the secret value: %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "[redacted:npm_token]") {
		t.Fatalf("expected a redaction marker, got %q", rec.Body.String())
	}
}

// What runs keeps the values that it started with, and so does its log. A page that
// opens the logs again after a change still gets none of them.
func TestLogsMaskWhatTheBranchStillHas(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	newBase, legacyBase, project := preparedFixture(t)
	dir := filepath.Join(newBase, project)
	const old, now = "old-canary-123456", "new-canary-123456"
	t.Setenv("DOCKER_FAKE_LOGS", "db-1  | 2026-12-26T14:02:11Z key "+old+"\ndb-1  | 2026-12-26T14:02:12Z key "+now+"\n")
	t.Setenv("DOCKER_FAKE_MADE", `{"service": "db", "env": ["API_TOKEN=`+old+`", "PATH=/bin"]}`)
	set := func(service string, values map[string]string, unset ...string) {
		t.Helper()
		if err := lifecycle.SetEnvOverrides(dir, service, values, unset, true); err != nil {
			t.Fatal(err)
		}
	}
	set("db", map[string]string{"API_TOKEN": old})
	// the page of a dashboard that started after the change knows no more than this one
	texts := func() string {
		t.Helper()
		srv, err := dashboard.New(newBase, legacyBase, "test", 55405)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range logLines(t, getLogs(t, srv, "127.0.0.1:55405", project, "")) {
			out = append(out, l.Service+" "+l.Text)
		}
		return strings.Join(out, " | ")
	}
	set("db", map[string]string{"API_TOKEN": now}) // as with --no-restart
	if got := texts(); got != "db key [redacted:db/API_TOKEN] | db key [redacted:db/API_TOKEN]" {
		t.Errorf("another value: %s", got)
	}
	set("db", nil, "API_TOKEN")
	if got := texts(); strings.Contains(got, old) || !strings.Contains(got, "[redacted:db/API_TOKEN]") {
		t.Errorf("no value: %s", got)
	}

	// Docker cannot say what a local app started with
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.HostProcs = map[string]state.HostProc{"web": {PID: 1}}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "host-web.log"), []byte("key "+old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_LOGS", "")
	set("web", map[string]string{"API_TOKEN": old})
	if got := texts(); got != "host:web key [redacted:web/API_TOKEN]" {
		t.Errorf("a local app: %s", got)
	}
	for what, change := range map[string]func(){"another value": func() { set("web", map[string]string{"API_TOKEN": now}) }, "no value": func() { set("web", nil, "API_TOKEN") }} {
		set("web", map[string]string{"API_TOKEN": old})
		if err := lifecycle.HostLogStarts(dir, "web"); err != nil {
			t.Fatal(err)
		}
		change()
		if got := texts(); strings.Contains(got, old) || !strings.HasPrefix(got, "host:web stackfork hides this log. It can have an earlier value of API_TOKEN") {
			t.Errorf("a local app with %s: %s", what, got)
		}
	}
}

// Another process starts the branch with a new value of the same reference: the one
// that the dashboard read before does not count.
func TestLogsMaskTheValuesOfAStartFromATerminal(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	newBase, legacyBase, project := preparedFixture(t)
	npmrc := filepath.Join(t.TempDir(), "npmrc")
	const old, now = "old-canary-123456", "new-canary-123456"
	token := func(v string) {
		t.Helper()
		if err := os.WriteFile(npmrc, []byte("//npm.pkg.github.com/:_authToken="+v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	token(old)
	m, err := state.ReadManifest(filepath.Join(newBase, project, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.Secrets = map[string]string{"npm_token": "npmrc:" + npmrc + "#npm.pkg.github.com"}
	if err := state.WritePrivate(filepath.Join(newBase, project, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_LOGS", "db-1  | 2026-12-26T14:02:11Z key "+old+"\n")
	srv, err := dashboard.New(newBase, legacyBase, "test", 55406)
	if err != nil {
		t.Fatal(err)
	}
	if got := logLines(t, getLogs(t, srv, "127.0.0.1:55406", project, "")); len(got) != 1 || got[0].Text != "key [redacted:npm_token]" {
		t.Fatalf("%+v", got)
	}
	token(now)
	if err := state.WritePrivate(filepath.Join(newBase, project, lifecycle.SecretsGivenFile), time.Now().UTC()); err != nil { // as Execute does
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_LOGS", "db-1  | 2026-12-26T14:02:11Z key "+old+"\ndb-1  | 2026-12-26T14:02:12Z key "+now+"\n")
	for _, l := range logLines(t, getLogs(t, srv, "127.0.0.1:55406", project, "")) {
		if l.Text != "key [redacted:npm_token]" {
			t.Errorf("%+v", l)
		}
	}
}

// TestLogsMissingProjectRejected covers the required `project` query param.
func TestLogsMissingProjectRejected(t *testing.T) {
	newBase, legacyBase, _ := preparedFixture(t)
	srv, err := dashboard.New(newBase, legacyBase, "test", 55403)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/logs", nil)
	req.Host = "127.0.0.1:55403"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("expected 400 without project, got %d", rec.Code)
	}
}

// TestLogsMaxConcurrentStreams covers task 4.3's cap: an 11th concurrent
// follow request gets 429 while 10 are already streaming.
func TestLogsMaxConcurrentStreams(t *testing.T) {
	newBase, legacyBase, project := preparedFixture(t)
	t.Setenv("DOCKER_FAKE_SLEEP", "0.5")
	srv, err := dashboard.New(newBase, legacyBase, "test", 55404)
	if err != nil {
		t.Fatal(err)
	}
	host := "127.0.0.1:55404"

	var wg sync.WaitGroup
	codes := make([]int, 11)
	ctxs := make([]context.CancelFunc, 11)
	for i := 0; i < 11; i++ {
		wg.Add(1)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ctxs[i] = cancel
		go func(i int) {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/api/logs?project="+project+"&follow=1", nil)
			req.Host = host
			req = req.WithContext(ctx)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			codes[i] = rec.Code
		}(i)
	}
	// Let all 11 requests get past the query parsing and into the
	// semaphore check before any of them can finish their (slow) sleep.
	time.Sleep(100 * time.Millisecond)
	wg.Wait()
	for _, cancel := range ctxs {
		cancel()
	}

	rejected := 0
	for _, c := range codes {
		if c == 429 {
			rejected++
		}
	}
	if rejected == 0 {
		t.Fatalf("expected at least one 429 among 11 concurrent streams (cap 10), got codes=%v", codes)
	}
}
