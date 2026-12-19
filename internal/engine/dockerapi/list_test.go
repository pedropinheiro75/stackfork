package dockerapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func sample() []Container {
	return []Container{
		{Project: "sf-sample", Service: "api", ID: strings.Repeat("a", 64), Running: true, Target: 18080, Published: 42001},
		{Project: "sf-sample", Service: "worker", ID: strings.Repeat("b", 64)},
	}
}
func TestProjectView(t *testing.T) {
	src := sample()
	h, err := ProjectView("sf-sample", src)
	if err != nil {
		t.Fatal(err)
	}
	src[0].ID = "private"
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", listPath, nil))
			var rows []summary
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || w.Code != 200 || len(rows) != 1 || rows[0].ID != strings.Repeat("a", 64) || len(rows[0].Ports) != 1 || rows[0].Ports[0].IP != "127.0.0.1" {
				t.Error(w)
			}
		})
	}
	wg.Wait()
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"all=1", 2}, {"filters=" + url.QueryEscape(`{"label":{"com.docker.compose.project=sf-other":true}}`), 0},
		{"filters=" + url.QueryEscape(`{"label":{"com.docker.compose.service=worker":true}}`), 0},
		{"all=1&filters=" + url.QueryEscape(`{"label":{"com.docker.compose.service=worker":true}}`), 1},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", listPath+"?"+tc.raw, nil))
		var rows []summary
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || w.Code != 200 || rows == nil || len(rows) != tc.want {
			t.Fatal(w)
		}
	}
}

func TestInvalidSnapshot(t *testing.T) {
	for _, edit := range []func(*Container){
		func(c *Container) { c.Project = "other" }, func(c *Container) { c.Service = "worker" }, func(c *Container) { c.Service = "api,bad" },
		func(c *Container) { c.ID = "short" }, func(c *Container) { c.ID = strings.Repeat("b", 64) }, func(c *Container) { c.Running = false }, func(c *Container) { c.ExitCode = 1 },
		func(c *Container) { c.Published = 0 }, func(c *Container) { c.Target = 0 },
	} {
		src := sample()
		edit(&src[0])
		if h, err := ProjectView("sf-sample", src); err == nil || h != nil {
			t.Fatal(src)
		}
	}
}

func TestInvalidListRequest(t *testing.T) {
	h, err := ProjectView("sf-sample", sample())
	if err != nil {
		t.Fatal(err)
	}
	bad := []string{"?", "?all=1&all=1", "?all=0", "?all=1&", "?limit=1", "?filters=%zz", "?filters=" + strings.Repeat("x", 1025)}
	for _, filter := range []string{`{}`, `{"label":{}}`, `{"label":{"com.docker.compose.service=api":false}}`, `{"label":{"private=value":true}}`, `{"label":{"com.docker.compose.project=a":true,"com.docker.compose.project=b":true}}`, `{"label":{"com.docker.compose.service=api":true,"com.docker.compose.service=api":true}}`, `{"label":{},"label":{"com.docker.compose.project=sf-sample":true}}`} {
		bad = append(bad, "?filters="+url.QueryEscape(filter))
	}
	refused := func(r *http.Request) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code < 400 || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "sf-sample") {
			t.Fatal(w)
		}
	}
	for _, suffix := range bad {
		refused(httptest.NewRequest("GET", listPath+suffix, nil))
	}
	refused(httptest.NewRequest("GET", "http://private"+listPath, nil))
	refused(httptest.NewRequest("GET", "/v1.50/containers/json", nil))
	refused(httptest.NewRequest("GET", listPath, strings.NewReader("private")))
	refused(httptest.NewRequest("POST", listPath, nil))
}

func TestListLimits(t *testing.T) {
	src := sample()
	src[1].Running = true
	src[1].Target, src[1].Published = 8100, src[0].Published
	if _, err := ProjectView("sf-sample", src); err == nil {
		t.Fatal("duplicate host port")
	}
	if _, err := ProjectView("other,project", nil); err == nil {
		t.Fatal("invalid project")
	}
	var many []Container
	for i := range 17 {
		many = append(many, Container{Project: "sf", Service: fmt.Sprintf("app-%d", i), ID: fmt.Sprintf("%064x", i+1)})
	}
	if _, err := ProjectView("sf", many[:16]); err != nil {
		t.Fatal(err)
	}
	if _, err := ProjectView("sf", many); err == nil {
		t.Fatal("too many services")
	}
}
