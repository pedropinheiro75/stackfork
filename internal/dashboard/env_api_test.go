package dashboard_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

type envReq struct {
	Project  string                         `json:"project"`
	Services map[string]lifecycle.EnvChange `json:"services,omitempty"`
}

// envOf changes one service.
func envOf(project, service string, set map[string]string, unset ...string) envReq {
	return envReq{project, map[string]lifecycle.EnvChange{service: {Set: set, Unset: unset}}}
}

type envResp struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Run     int    `json:"run"`
}

func envServer(t *testing.T, port int) (srv *dashboard.Server, host, project, dir string) {
	t.Helper()
	newBase, legacyBase, project := preparedFixture(t)
	srv, err := dashboard.New(newBase, legacyBase, "test", port)
	if err != nil {
		t.Fatal(err)
	}
	return srv, "127.0.0.1:" + itoa(port), project, filepath.Join(newBase, project)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func postEnv(t *testing.T, srv *dashboard.Server, host string, body envReq, tweak func(*http.Request)) (int, envResp, string) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/env", bytes.NewReader(b))
	req.Host = host
	req.Header.Set("X-Stackfork-Token", srv.Token)
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("Content-Type", "application/json")
	if tweak != nil {
		tweak(req)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	var resp envResp
	json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp, rec.Body.String()
}

func TestEnvPostRefusesWithoutTokenOrOrigin(t *testing.T) {
	srv, host, project, dir := envServer(t, 55401)
	body := envOf(project, "db", map[string]string{"ENABLE_X": "false"})
	if code, _, _ := postEnv(t, srv, host, body, func(r *http.Request) { r.Header.Del("X-Stackfork-Token") }); code != 403 {
		t.Errorf("no token: %d", code)
	}
	if code, _, _ := postEnv(t, srv, host, body, func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); code != 403 {
		t.Errorf("bad origin: %d", code)
	}
	if code, _, _ := postEnv(t, srv, host, body, func(r *http.Request) { r.Header.Del("Origin") }); code != 403 {
		t.Errorf("no origin: %d", code)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 {
		t.Error("a refused request wrote an override")
	}
}

func TestEnvPostSetAppliesOnlyThatServiceAsOneRun(t *testing.T) {
	srv, host, project, dir := envServer(t, 55402)
	log := filepath.Join(t.TempDir(), "docker.log")
	t.Setenv("DOCKER_FAKE_LOG", log)
	t.Setenv("DOCKER_FAKE_PS", project+"\n") // db runs
	code, resp, raw := postEnv(t, srv, host, envOf(project, "db", map[string]string{"ENABLE_X": "false"}), nil)
	if code != 200 || !resp.OK || resp.Run == 0 {
		t.Fatalf("%d %s", code, raw)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Services["db"]["ENABLE_X"] != "false" {
		t.Fatalf("not stored: %+v", o)
	}
	if resp.Message != "Variables saved. db started again." {
		t.Errorf("message %q", resp.Message)
	}
	logged, _ := os.ReadFile(log)
	var ups []string
	for _, l := range strings.Split(string(logged), "\n") {
		if strings.HasPrefix(l, "compose ") && strings.Contains(l, " up ") {
			ups = append(ups, l)
		}
	}
	if len(ups) != 1 || !strings.HasSuffix(ups[0], " up -d --no-deps --wait --wait-timeout 180 db") || !strings.Contains(ups[0], "compose.env-overrides.json") {
		t.Fatalf("expected one recreate of db only: %q", ups)
	}
	r, err := runs.Get(dir, resp.Run)
	if err != nil || r.Command != "env" || len(r.Steps) != 1 || !strings.Contains(r.Steps[0].Text, "db") {
		t.Fatalf("run: %+v %v", r, err)
	}
	// unset restores the project default
	code, resp, raw = postEnv(t, srv, host, envOf(project, "db", nil, "ENABLE_X"), nil)
	if code != 200 || !resp.OK {
		t.Fatalf("unset: %d %s", code, raw)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 {
		t.Errorf("not removed: %+v", o)
	}
}

func TestEnvPostRefusesSecretLikeNamesPointingToSecrets(t *testing.T) {
	srv, host, project, dir := envServer(t, 55403)
	code, resp, _ := postEnv(t, srv, host, envOf(project, "db", map[string]string{"API_TOKEN": "hunter2"}), nil)
	if code != 400 || resp.OK || !strings.Contains(resp.Message, "Settings → Secrets") {
		t.Fatalf("%d %+v", code, resp)
	}
	if strings.Contains(resp.Message, "hunter2") {
		t.Error("the message echoes the value")
	}
	// a line of an env file that somebody pasted in the place of a name
	code, resp, _ = postEnv(t, srv, host, envOf(project, "db", map[string]string{"X=hunter2_TOKEN": "1"}), nil)
	if code != 400 || !strings.Contains(resp.Message, "invalid variable name") || strings.Contains(resp.Message, "hunter2") {
		t.Errorf("%d %+v", code, resp)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 {
		t.Error("a secret-like name was stored")
	}
}

func TestEnvPostRejectsBadInput(t *testing.T) {
	srv, host, project, dir := envServer(t, 55404)
	set := map[string]string{"A": "1"}
	for name, body := range map[string]envReq{
		"unknown project":         envOf("sf-nope-1", "db", set),
		"unknown service":         envOf(project, "zzz", set),
		"bad name":                envOf(project, "db", map[string]string{"1A": "1"}),
		"nothing to do":           {Project: project},
		"nothing in a service":    envOf(project, "db", nil),
		"no name of a service":    envOf(project, "", set),
		"one of two is wrong":     {project, map[string]lifecycle.EnvChange{"db": {Set: set}, "zzz": {Set: set}}},
		"one variable is no more": {project, map[string]lifecycle.EnvChange{"db": {Set: set, Unset: []string{"GONE"}}}},
	} {
		if code, resp, _ := postEnv(t, srv, host, body, nil); code != 400 || resp.OK || resp.Message == "" {
			t.Errorf("%s: %d %+v", name, code, resp)
		}
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 || runs.Latest(dir) != nil || runs.Busy(dir) {
		t.Errorf("all or nothing: %+v", o)
	}
}

// A save can change several services: one write, and one run with a step for each. One
// that the stack does not have any more can only lose what it had.
func TestEnvPostChangesSeveralServicesInOneRun(t *testing.T) {
	srv, host, project, dir := envServer(t, 55405)
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.HostProcs = map[string]state.HostProc{"web": {PID: 1}}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	o, _ := state.ReadEnvOverrides(dir)
	for _, v := range [][3]string{{"db", "A", "1"}, {"db", "B", "1"}, {"gone", "X", "1"}} {
		if err := o.Set(v[0], v[1], v[2]); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.Write(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_PS", project+"\n")
	code, resp, raw := postEnv(t, srv, host, envReq{project, map[string]lifecycle.EnvChange{
		"web": {Set: map[string]string{"LOG_LEVEL": "debug"}}, "db": {Set: map[string]string{"A": "2"}, Unset: []string{"B"}}, "gone": {Unset: []string{"X"}}}}, nil)
	if code != 200 || !resp.OK || resp.Message != "Variables saved. db started again. web will have them after the next start." {
		t.Fatalf("%d %s", code, raw)
	}
	if o, _ := state.ReadEnvOverrides(dir); fmt.Sprint(o.Services) != "map[db:map[A:2] web:map[LOG_LEVEL:debug]]" {
		t.Errorf("%+v", o.Services)
	}
	r, err := runs.Get(dir, resp.Run)
	if err != nil || r.Command != "env" || len(r.Steps) != 3 {
		t.Fatalf("one run, one step for each: %+v %v", r, err)
	}
	if code, resp, _ := postEnv(t, srv, host, envOf(project, "gone", map[string]string{"Y": "1"}), nil); code != 400 || !strings.Contains(resp.Message, `unknown service "gone"; valid names: db, web`) {
		t.Errorf("a service that is gone: %d %+v", code, resp)
	}
}

// The variables are stored before anything starts again, so an answer that says that
// it failed says that too, and names the run with the reason. An old run says nothing.
func TestEnvPostSaysWhatFailedAfterTheSave(t *testing.T) {
	srv, host, project, dir := envServer(t, 55409)
	t.Setenv("DOCKER_FAKE_PS", project+"\n")
	t.Setenv("DOCKER_FAKE_EXIT", "7")
	code, resp, raw := postEnv(t, srv, host, envOf(project, "db", map[string]string{"A": "1"}), nil)
	if code != 200 || resp.OK || resp.Run == 0 || resp.Message != "Variables saved, but db did not start again." {
		t.Fatalf("%d %s", code, raw)
	}
	o, _ := state.ReadEnvOverrides(dir)
	if o.Services["db"]["A"] != "1" {
		t.Errorf("%+v", o)
	}
	// it names the one that failed, not the first one
	if err := o.Set("a-gone", "X", "1"); err != nil {
		t.Fatal(err)
	}
	if err := o.Write(dir); err != nil {
		t.Fatal(err)
	}
	_, resp, raw = postEnv(t, srv, host, envReq{project, map[string]lifecycle.EnvChange{"a-gone": {Unset: []string{"X"}}, "db": {Set: map[string]string{"A": "3"}}}}, nil)
	if resp.OK || resp.Message != "Variables saved, but db did not start again." {
		t.Errorf("%s", raw)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services": {"db": {}}}`), 0o600); err != nil { // not the one that was prepared
		t.Fatal(err)
	}
	code, resp, raw = postEnv(t, srv, host, envOf(project, "db", map[string]string{"A": "2"}), nil)
	if code != 200 || resp.OK || resp.Run != 0 || !strings.HasPrefix(resp.Message, "Variables saved, but nothing started again: Snapshot changed") || runs.Busy(dir) {
		t.Errorf("no run began: %d %s", code, raw)
	}
}

// A save waits for the instance lock while somebody starts the branch in a terminal. It
// has the run lock from the beginning, so that start comes after it or not at all: the
// values are never stored under another run, and the answer names the run of the save.
func TestEnvPostKeepsOtherRunsOut(t *testing.T) {
	srv, host, project, dir := envServer(t, 55413)
	t.Setenv("DOCKER_FAKE_PS", project+"\n")
	lock, err := state.AcquireLock(filepath.Join(dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		code int
		envResp
	}
	saved := make(chan answer, 1)
	go func() {
		code, resp, _ := postEnv(t, srv, host, envOf(project, "db", map[string]string{"A": "1"}), nil)
		saved <- answer{code, resp}
	}()
	for end := time.Now().Add(5 * time.Second); !runs.Busy(dir); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the save does not hold the run lock")
		}
	}
	if _, err := runs.Begin(dir, runs.Meta{Command: "up", Trigger: "cli", NoWait: true}); !errors.Is(err, runs.ErrBusy) {
		t.Fatalf("a start comes between: %v", err)
	}
	lock.Release()
	got := <-saved
	r, err := runs.Get(dir, got.Run)
	if got.code != 200 || !got.OK || err != nil || r.Command != "env" {
		t.Fatalf("%+v, run %+v %v", got, r, err)
	}
	if rec, err := runs.Begin(dir, runs.Meta{Command: "up", Trigger: "cli", NoWait: true}); err != nil {
		t.Errorf("the save is over: %v", err)
	} else {
		rec.Finish(nil)
	}
}

// D9: a running up makes the dashboard answer busy and write nothing.
func TestEnvPostIsBusyWhileARunOwnsTheInstance(t *testing.T) {
	srv, host, project, dir := envServer(t, 55406)
	rec, err := runs.Begin(dir, runs.Meta{Command: "up", Trigger: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	code, resp, _ := postEnv(t, srv, host, envOf(project, "db", map[string]string{"A": "1"}), nil)
	rec.Finish(nil)
	if code != http.StatusConflict || resp.OK || !strings.Contains(resp.Message, "busy") {
		t.Fatalf("%d %+v", code, resp)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 {
		t.Error("busy request wrote an override")
	}
}

// A start is a run and a stop is none: both make a save wait.
func TestEnvPostIsBusyWhileTheDashboardDoesSomething(t *testing.T) {
	srv, host, project, dir := envServer(t, 55407)
	t.Setenv("DOCKER_FAKE_SLEEP", "0.5")
	for _, action := range []string{"up", "down"} {
		done := make(chan int, 1)
		go func() {
			code, _ := postAction(t, srv, host, actionRequestFixture{Action: action, Project: project})
			done <- code
		}()
		time.Sleep(100 * time.Millisecond)
		code, resp, _ := postEnv(t, srv, host, envOf(project, "db", map[string]string{"A": "1"}), nil)
		if code != http.StatusConflict || !strings.Contains(resp.Message, "busy") {
			t.Errorf("%s: %d %+v", action, code, resp)
		}
		<-done
		if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 {
			t.Errorf("%s: a busy request wrote an override", action)
		}
	}
}

func TestEnvGetNeverCarriesAMaskedValue(t *testing.T) {
	srv, host, project, dir := envServer(t, 55408)
	if err := lifecycle.SetEnvOverrides(dir, "db", map[string]string{"API_TOKEN": "s3cr3t-value", "ENABLE_X": "true", "DATABASE_URL": "postgres://app:s3cr3t-value@db/app"}, nil, true); err != nil {
		t.Fatal(err)
	}
	rec := doRequest(srv, "GET", "/api/env?project="+project, host, nil)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "s3cr3t-value") {
		t.Fatalf("%d %s", rec.Code, body)
	}
	var got struct {
		Services []lifecycle.EnvService `json:"services"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Services) == 0 {
		t.Fatalf("%v %s", err, body)
	}
	var tok *lifecycle.EnvVar
	for i, v := range got.Services[0].Vars {
		if v.Name == "API_TOKEN" {
			tok = &got.Services[0].Vars[i]
		}
	}
	if tok == nil || !tok.Masked || tok.Value != nil {
		t.Fatalf("API_TOKEN: %+v", tok)
	}
	if rec := doRequest(srv, "GET", "/api/env?project=nope", host, nil); rec.Code != 400 {
		t.Errorf("bad project: %d", rec.Code)
	}
}

// The response says what really happened to each service (I3).
func TestEnvPostReportsStoppedAndMissingContainers(t *testing.T) {
	srv, host, project, dir := envServer(t, 55410)
	log := filepath.Join(t.TempDir(), "docker.log")
	t.Setenv("DOCKER_FAKE_LOG", log)
	t.Setenv("DOCKER_FAKE_PS_ALL", project+"\n") // db exists, nothing runs
	_, resp, raw := postEnv(t, srv, host, envOf(project, "db", map[string]string{"A": "1"}), nil)
	if !resp.OK || resp.Message != "Variables saved. db will have them after the next start." {
		t.Fatalf("%s", raw)
	}
	logged, _ := os.ReadFile(log)
	if !strings.Contains(string(logged), " up -d --no-deps --no-start db") {
		t.Errorf("docker calls:\n%s", logged)
	}
	t.Setenv("DOCKER_FAKE_PS_ALL", "")
	_, resp, raw = postEnv(t, srv, host, envOf(project, "db", map[string]string{"B": "1"}), nil)
	if !resp.OK || resp.Message != "Variables saved. db will have them after the next start." {
		t.Fatalf("%s", raw)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 2 {
		t.Errorf("overrides stay stored: %+v", o)
	}
}
