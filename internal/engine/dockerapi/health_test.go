package dockerapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestObservedHealth(t *testing.T) {
	for observed, status := range map[string]string{"": "Up", "starting": "Up (health: starting)", "healthy": "Up (healthy)", "unhealthy": "Up (unhealthy)"} {
		c := sample()[0]
		c.Health = observed
		h, err := ProjectView(c.Project, []Container{c})
		if err != nil {
			t.Fatal(err)
		}
		read := func(path string) []byte {
			t.Helper()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != 200 || strings.Contains(w.Body.String(), "Log") || strings.Contains(w.Body.String(), "Output") {
				t.Fatal(w)
			}
			return w.Body.Bytes()
		}
		var rows []summary
		if err := json.Unmarshal(read(listPath), &rows); err != nil || len(rows) != 1 || rows[0].State != "running" || rows[0].Status != status {
			t.Fatal(rows, err)
		}
		var v struct {
			State struct{ Health json.RawMessage }
		}
		if err := json.Unmarshal(read(prefix+"/containers/"+c.ID+"/json"), &v); err != nil {
			t.Fatal(err)
		}
		want := ""
		if observed != "" {
			want = `{"Status":"` + observed + `"}`
		}
		if string(v.State.Health) != want {
			t.Fatalf("health = %s, want %s", v.State.Health, want)
		}
	}
	for _, invalid := range []string{"Healthy", "health: starting", "healthy ", "unknown", "healthy\nprivate"} {
		c := sample()[0]
		c.Health = invalid
		if h, err := ProjectView(c.Project, []Container{c}); h != nil || err != errSnapshot {
			t.Fatal("accepted invalid observation")
		}
	}
	c := sample()[1]
	c.Health = "healthy"
	if h, err := ProjectView(c.Project, []Container{c}); h != nil || err != errSnapshot {
		t.Fatal("accepted health for an exited job")
	}
}
