package dockerapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestInspect(t *testing.T) {
	src := sample()
	src[0].ConfigHash = strings.Repeat("c", 64)
	src[1].ExitCode = 137
	h, err := ProjectView("sf-sample", src)
	if err != nil {
		t.Fatal(err)
	}
	src[0].ConfigHash = "private"
	if _, err := ProjectView("sf-sample", src); err == nil {
		t.Fatal("accepted invalid config hash")
	}
	for _, c := range src {
		path := prefix + "/containers/" + c.ID + "/json"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		var v inspection
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.ID != c.ID || v.Config.Labels[projectLabel] != c.Project || v.Config.Labels[serviceLabel] != c.Service ||
			v.State.Running != c.Running || v.State.ExitCode != c.ExitCode {
			t.Fatal(w)
		}
		for _, denied := range []string{"private", "Env", "Mounts", "HostConfig", "Command"} {
			if strings.Contains(w.Body.String(), denied) {
				t.Fatal("unexpected inspection field", denied)
			}
		}
		ports := v.NetworkSettings.Ports
		if c.Running {
			b := ports["18080/tcp"]
			if len(b) != 1 || b[0] != (binding{"127.0.0.1", "42001"}) || v.Config.Labels[hashLabel] != strings.Repeat("c", 64) {
				t.Fatal(v)
			}
		} else if len(ports) != 0 || v.State.Status != "exited" {
			t.Fatal(v)
		}
	}
	filter := "filters=" + url.QueryEscape(`{"label":{"com.docker.compose.config-hash":true,"com.docker.compose.project=sf-sample":true}}`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", listPath+"?all=1&"+filter, nil))
	var rows []summary
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || w.Code != 200 || len(rows) != 1 || rows[0].ID != src[0].ID {
		t.Fatal(w)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", listPath+"?"+filter+"&all=1", nil))
	if w.Code != 400 {
		t.Fatal(w)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", listPath+"?all=1", nil))
	if !strings.Contains(w.Body.String(), "Exited (137)") {
		t.Fatal(w)
	}
}

func TestInspectRefused(t *testing.T) {
	h, err := ProjectView("sf-sample", sample()[:1])
	if err != nil {
		t.Fatal(err)
	}
	base := prefix + "/containers/"
	path := base + sample()[0].ID + "/json"
	reject := func(r *http.Request, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code || strings.Contains(w.Body.String(), "sf-sample") || strings.Contains(w.Body.String(), "private") {
			t.Fatal(w)
		}
	}
	for _, id := range []string{sample()[0].ID[:12], sample()[1].ID, "sf-sample-api-1", "private", "../private"} {
		reject(httptest.NewRequest("GET", base+id+"/json", nil), 404)
	}
	for _, target := range []string{path + "?size=1", path + "?", base + "%61" + sample()[0].ID[1:] + "/json", "http://private" + path} {
		reject(httptest.NewRequest("GET", target, nil), 400)
	}
	reject(httptest.NewRequest("GET", path, strings.NewReader("private")), 400)
	upgrade := httptest.NewRequest("GET", path, nil)
	upgrade.Header.Set("Upgrade", "private")
	reject(upgrade, 400)
	reject(httptest.NewRequest("POST", path, nil), 501)
	reject(httptest.NewRequest("GET", strings.Replace(path, "v1.51", "v1.50", 1), nil), 501)
}
