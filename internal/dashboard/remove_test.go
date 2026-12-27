package dashboard_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// answers sets what the person says in the window of the system, and keeps the question.
func answers(t *testing.T, yes bool) *[]string {
	t.Helper()
	old, asked := dashboard.Confirm, new([]string)
	t.Cleanup(func() { dashboard.Confirm = old })
	dashboard.Confirm = func(_, text string) (bool, error) { *asked = append(*asked, text); return yes, nil }
	return asked
}

// postRemove posts a removal. With during it runs that as soon as the person agreed.
func postRemove(srv *dashboard.Server, host, project string, tweak func(*http.Request), during ...func()) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/actions", strings.NewReader(`{"action": "remove", "project": "`+project+`"}`))
	req.Host = host
	req.Header.Set("X-Stackfork-Token", srv.Token)
	req.Header.Set("Origin", "http://"+host)
	if tweak != nil {
		tweak(req)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(&atApproval{rec, during}, req)
	return rec
}

type atApproval struct {
	*httptest.ResponseRecorder
	run []func()
}

func (w *atApproval) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "approved") {
		for _, f := range w.run {
			f()
		}
	}
	return w.ResponseRecorder.Write(b)
}

// A removal asks in a window of the system, which names the volumes and the command by
// itself. Then it is `down --volumes --forget`, and the page hears of each step.
func TestRemoveAsksThenDeletesTheEnvironment(t *testing.T) {
	srv, host, project, dir := envServer(t, 55417)
	log := filepath.Join(t.TempDir(), "docker.log")
	t.Setenv("DOCKER_FAKE_LOG", log)
	t.Setenv("DOCKER_FAKE_VOLUMES", project+"_data\n")
	asked := answers(t, false)
	rec := postRemove(srv, host, project, nil)
	if want := `{"ok":false,"message":"cancelled; nothing was changed","cancelled":true}` + "\n"; rec.Code != 200 || rec.Body.String() != want {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], "Remove ") || !strings.HasSuffix((*asked)[0], "This deletes the volume "+project+"_data. Its data is lost.\n\nstackfork --instance "+project+" down --volumes --forget") {
		t.Fatalf("%q", *asked)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), " down ") {
		t.Fatalf("it ran without a yes:\n%s", b)
	}

	answers(t, true)
	counts := func() int {
		t.Helper()
		doRequest(srv, "GET", "/fragments/disk", host, nil)
		diskSettles(t, srv, host)
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "system df -v")
	}
	if first := counts(); first == 0 || counts() != first {
		t.Errorf("Disk counts at every poll, or never")
	}
	before := counts()
	state := func() string {
		t.Helper()
		var inv inventory.Inventory
		if err := json.Unmarshal(doRequest(srv, "GET", "/api/instances", host, nil).Body.Bytes(), &inv); err != nil || len(inv.Instances) != 1 {
			t.Fatalf("%v %+v", err, inv.Instances)
		}
		return fmt.Sprint(inv.Instances[0].View.Label, " ", len(inv.Instances[0].View.Actions))
	}
	if got := state(); got == "Removing… 0" {
		t.Errorf("nobody agreed: %s", got)
	}
	var during string
	rec = postRemove(srv, host, project, nil, func() { during = state() })
	if during != "Removing… 0" {
		t.Errorf("while it goes: %q", during)
	}
	lines, final := ndjson(t, rec.Body.String())
	if !strings.HasPrefix(rec.Body.String(), "{\"approved\":true}\n") || final["ok"] != true || len(lines) == 0 || lines[len(lines)-1] != "removed "+project {
		t.Fatalf("%s", rec.Body)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), " down --remove-orphans --volumes") {
		t.Errorf("the volumes stay:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(err) {
		t.Errorf("stackfork still knows it: %v", err)
	}
	if rec := doRequest(srv, "GET", "/api/instances", host, nil); rec.Code != 200 || strings.Contains(rec.Body.String(), project) {
		t.Errorf("the list has it for some seconds more: %d %s", rec.Code, rec.Body)
	}
	if rec := postRemove(srv, host, project, nil); rec.Code != 404 {
		t.Errorf("a second one: %d %s", rec.Code, rec.Body)
	}
	if counts() == before {
		t.Error("Disk has the sizes from before the removal")
	}
}

func TestRemoveThatFailsOrMayNotRun(t *testing.T) {
	srv, host, project, dir := envServer(t, 55418)
	asked := answers(t, true)
	for what, tweak := range map[string]func(*http.Request){
		"no token":       func(r *http.Request) { r.Header.Del("X-Stackfork-Token") },
		"another origin": func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
	} {
		if rec := postRemove(srv, host, project, tweak); rec.Code != 403 {
			t.Errorf("%s: %d", what, rec.Code)
		}
	}
	if rec := postRemove(srv, host, "sf-none-0123456789ab", nil); rec.Code != 404 || !strings.Contains(rec.Body.String(), "not in the list any more") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	t.Setenv("DOCKER_FAKE_VOLUMES_EXIT", "1")
	if rec := postRemove(srv, host, project, nil); !strings.Contains(rec.Body.String(), "could not list the Docker volumes of "+project) || strings.Contains(rec.Body.String(), "approved") {
		t.Errorf("nobody knows what goes: %s", rec.Body)
	}
	if len(*asked) != 0 {
		t.Fatalf("asked %q", *asked)
	}
	t.Setenv("DOCKER_FAKE_VOLUMES_EXIT", "0")
	t.Setenv("DOCKER_FAKE_VOLUMES", project+"_a\n"+project+"_b\n")
	t.Setenv("DOCKER_FAKE_EXIT", "7")
	rec := postRemove(srv, host, project, nil)
	if _, final := ndjson(t, rec.Body.String()); final["ok"] != false || final["cancelled"] != nil || final["message"] != "down exited with status 7" || !strings.Contains(rec.Body.String(), "approved") {
		t.Errorf("%s", rec.Body)
	}
	t.Setenv("DOCKER_FAKE_SAYS", "Volume a  Removing\nError response from daemon: volume is in use")
	if _, final := ndjson(t, postRemove(srv, host, project, nil).Body.String()); final["message"] != "Error response from daemon: volume is in use" {
		t.Errorf("the last words of the command: %v", final)
	}
	if len(*asked) != 2 || !strings.Contains((*asked)[0], "This deletes these volumes. Their data is lost.\n  "+project+"_a\n  "+project+"_b\n") {
		t.Errorf("%q", *asked)
	}
	if m, err := state.ReadManifest(filepath.Join(dir, "manifest.json")); err != nil || m == nil {
		t.Errorf("a removal that failed forgets nothing: %v %v", m, err)
	}
	if rec := doRequest(srv, "GET", "/api/instances", host, nil); strings.Contains(rec.Body.String(), "Removing") || !strings.Contains(rec.Body.String(), project) {
		t.Errorf("it is over: %s", rec.Body)
	}
}

// Nothing else can happen to a branch while somebody reads the question about it.
func TestRemoveHoldsTheBranch(t *testing.T) {
	srv, host, project, _ := envServer(t, 55420)
	old, second := dashboard.Confirm, ""
	t.Cleanup(func() { dashboard.Confirm = old })
	var asked string
	dashboard.Confirm = func(_, text string) (bool, error) {
		asked = text
		rec := postRemove(srv, host, project, nil)
		second = fmt.Sprint(rec.Code, " ", strings.TrimSpace(rec.Body.String()))
		return false, nil
	}
	if rec := postRemove(srv, host, project, nil); !strings.Contains(rec.Body.String(), "cancelled") {
		t.Errorf("%s", rec.Body)
	}
	if second != `409 {"ok":false,"message":"another action is still running"}` {
		t.Errorf("another removal meanwhile: %s", second)
	}
	if !strings.Contains(asked, "?\n\nIt has no Docker volumes.\n\nstackfork --instance "+project) {
		t.Errorf("%q", asked)
	}
	dashboard.Confirm = func(string, string) (bool, error) { return false, nil }
	if rec := postRemove(srv, host, project, nil); rec.Code != 200 {
		t.Errorf("it is free again: %d %s", rec.Code, rec.Body)
	}
}

// The page asks before it acts, and hears when there is nothing to ask about.
func TestAskEndpoint(t *testing.T) {
	srv, host, project, _ := envServer(t, 55419)
	t.Setenv("DOCKER_FAKE_VOLUMES", project+"_data\n")
	get := func(query string) *httptest.ResponseRecorder {
		return doRequest(srv, "GET", "/fragments/ask?"+query, host, nil)
	}
	for query, want := range map[string]int{
		"what=remove&project=" + project: 200, "what=stop&service=db&project=" + project: 204, "what=proxy": 204,
		"what=files&project=" + project: 400, "what=remove&project=sf-none-0123456789ab": 404, "what=remove": 404, "what=reset&project=" + project: 409,
	} {
		rec := get(query)
		if rec.Code != want || rec.Code < 300 && rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %s %v", query, rec.Code, rec.Body, rec.Header())
		}
	}
	if rec := get("what=remove&project=" + project); !strings.Contains(rec.Body.String(), project+"_data") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("%s", rec.Body)
	}
	if rec := doRequest(srv, "GET", "/fragments/ask?what=proxy", "evil.example", nil); rec.Code != 421 {
		t.Errorf("another host: %d", rec.Code)
	}
}

// While the person reads the question of the system, a terminal can start the branch. Then
// nothing is deleted: neither during that run, nor a volume that the question did not have.
func TestRemoveDeletesOnlyWhatItAskedAbout(t *testing.T) {
	srv, host, project, dir := envServer(t, 55421)
	log := filepath.Join(t.TempDir(), "docker.log")
	t.Setenv("DOCKER_FAKE_LOG", log)
	var asked int
	var meanwhile func()
	old := dashboard.Confirm
	t.Cleanup(func() { dashboard.Confirm = old })
	dashboard.Confirm = func(string, string) (bool, error) { asked++; meanwhile(); return true, nil }
	begin := func() *runs.Run {
		t.Helper()
		rec, err := runs.Begin(dir, runs.Meta{Command: "start-env", Trigger: "cli"})
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	stays := func(what, message string) {
		t.Helper()
		rec := postRemove(srv, host, project, nil)
		if _, final := ndjson(t, rec.Body.String()); final["ok"] != false || !strings.Contains(fmt.Sprint(final["message"]), message) {
			t.Errorf("%s: %s", what, rec.Body)
		}
		if m, err := state.ReadManifest(filepath.Join(dir, "manifest.json")); err != nil || m == nil {
			t.Errorf("%s: stackfork forgot it: %v", what, err)
		}
		if b, _ := os.ReadFile(log); strings.Contains(string(b), " down ") {
			t.Fatalf("%s: it was deleted:\n%s", what, b)
		}
	}
	rec := begin()
	stays("a run before the question", "a run of this branch is in progress")
	if asked != 0 {
		t.Error("it asked for nothing")
	}
	rec.Finish(nil)
	meanwhile = func() { rec = begin() }
	stays("a run that began during the question", "another run is in progress for this instance (run 2, start-env from cli")
	rec.Finish(nil)
	meanwhile = func() { t.Setenv("DOCKER_FAKE_VOLUMES", project+"_db\n") }
	stays("a volume that came during the question", "more Docker volumes than you confirmed ("+project+"_db)")
	meanwhile = func() { t.Setenv("DOCKER_FAKE_VOLUMES", "") }
	if rec := postRemove(srv, host, project, nil); !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("fewer volumes are fine: %s", rec.Body)
	}
}
