package dockerapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const hashLabel = "com.docker.compose.config-hash"

type binding struct {
	HostIP   string `json:"HostIp"`
	HostPort string
}

type healthState struct{ Status string }

type inspection struct {
	ID     string `json:"Id"`
	Name   string
	Config struct{ Labels map[string]string }
	State  struct {
		Status   string
		Running  bool
		ExitCode uint8
		Health   *healthState `json:"Health,omitempty"`
	}
	NetworkSettings struct{ Ports map[string][]binding }
}

// Compose follows a filtered list with an inspection for each full ID.
// Answer only from the same snapshot, with no host paths or process data.
func inspect(w http.ResponseWriter, r *http.Request, entries []summary, check admission) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || r.RequestURI != r.URL.Path ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.Header.Get("Upgrade") != "" {
		reject(w, http.StatusBadRequest, "unsupported inspection request")
		return
	}
	if !check.allowed(w, r) {
		return
	}
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix+"/containers/"), "/json")
	for _, row := range entries {
		if id != row.ID {
			continue
		}
		var v inspection
		v.ID, v.Name = row.ID, row.Names[0]
		v.Config.Labels = row.Labels
		v.State.Status, v.State.Running, v.State.ExitCode = row.State, row.State == "running", row.exitCode
		if row.health != "" {
			v.State.Health = &healthState{Status: row.health}
		}
		v.NetworkSettings.Ports = make(map[string][]binding)
		for _, p := range row.Ports {
			key := strconv.Itoa(int(p.PrivatePort)) + "/tcp"
			v.NetworkSettings.Ports[key] = []binding{{HostIP: p.IP, HostPort: strconv.Itoa(int(p.PublicPort))}}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
		return
	}
	reject(w, http.StatusNotFound, "unknown container")
}
