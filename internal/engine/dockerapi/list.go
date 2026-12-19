package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/identity"
)

const (
	listPath     = prefix + "/containers/json"
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	idPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	errSnapshot = errors.New("invalid project snapshot")
)

// Container is one service observation from a trusted snapshot. A running
// service can have one loopback mapping. Exited services have no mapping.
type Container struct {
	Project, Service, ID string
	ConfigHash           string
	Health               string // Optional observed status. Never include health check output.
	Running              bool
	ExitCode             uint8
	Target, Published    uint16
}

type mapping struct {
	IP, Type                string
	PrivatePort, PublicPort uint16
}

type summary struct {
	health        string
	exitCode      uint8
	ID            string `json:"Id"`
	Names         []string
	Labels        map[string]string
	State, Status string
	Ports         []mapping
}

// ProjectView copies a single project's observations. The caller selects
// and authorizes the project before constructing the handler. Requests
// cannot switch scope or refresh the snapshot.
func ProjectView(project string, observations []Container) (http.Handler, error) {
	return projectView(project, observations, nil)
}

type admission func(context.Context) error

func (check admission) allowed(w http.ResponseWriter, r *http.Request) bool {
	if check != nil && check(r.Context()) != nil {
		reject(w, http.StatusServiceUnavailable, "guest service unavailable")
		return false
	}
	return true
}

func projectView(project string, observations []Container, check admission) (http.Handler, error) {
	if !namePattern.MatchString(project) || len(observations) > 16 {
		return nil, errSnapshot
	}
	entries := make([]summary, 0, len(observations))
	names, ids, ports := map[string]bool{}, map[string]bool{}, map[uint16]bool{}
	for _, c := range observations {
		if c.ConfigHash != "" && !idPattern.MatchString(c.ConfigHash) {
			return nil, errSnapshot
		}
		if c.Project != project || !namePattern.MatchString(c.Service) || !idPattern.MatchString(c.ID) ||
			names[c.Service] || ids[c.ID] ||
			(c.Running && c.ExitCode != 0) || (c.Target == 0) != (c.Published == 0) ||
			(c.Published != 0 && (!c.Running || ports[c.Published])) {
			return nil, errSnapshot
		}
		names[c.Service], ids[c.ID] = true, true
		// Inventory checks for the root label's presence. Never disclose
		// the host checkout path through this experimental endpoint.
		row := summary{ID: c.ID, Names: []string{"/" + project + "-" + c.Service + "-1"},
			Labels: map[string]string{projectLabel: project, serviceLabel: c.Service, identity.LabelRoot: ""},
			State:  "exited", Status: fmt.Sprintf("Exited (%d)", c.ExitCode), Ports: []mapping{}}
		row.exitCode = c.ExitCode
		if c.ConfigHash != "" {
			row.Labels[hashLabel] = c.ConfigHash
		}
		if c.Running {
			row.State, row.Status = "running", "Up"
			row.health = c.Health
			switch c.Health {
			case "":
			case "starting":
				row.Status += " (health: starting)"
			case "healthy", "unhealthy":
				row.Status += " (" + c.Health + ")"
			default:
				return nil, errSnapshot
			}
		} else if c.Health != "" {
			return nil, errSnapshot
		}
		if c.Published != 0 {
			ports[c.Published] = true
			row.Ports = append(row.Ports, mapping{IP: "127.0.0.1", Type: "tcp", PrivatePort: c.Target, PublicPort: c.Published})
		}
		entries = append(entries, row)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path != listPath && strings.HasPrefix(r.URL.Path, prefix+"/containers/") && strings.HasSuffix(r.URL.Path, "/json") {
			inspect(w, r, entries, check)
			return
		}
		if r.URL.Path != listPath || r.Method != http.MethodGet {
			Handshake(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		q, ok := parseQuery(r.URL.RawQuery)
		if !ok || r.URL.ForceQuery || r.URL.RawPath != "" || r.RequestURI != r.URL.RequestURI() ||
			r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.Header.Get("Upgrade") != "" {
			reject(w, http.StatusBadRequest, "unsupported container query")
			return
		}
		if !check.allowed(w, r) {
			return
		}
		visible := make([]summary, 0, len(entries))
		for _, row := range entries {
			if q.requireHash && row.Labels[hashLabel] == "" {
				continue
			}
			if !q.all && row.State != "running" || q.project != "" && q.project != project ||
				q.service != "" && q.service != row.Labels[serviceLabel] {
				continue
			}
			visible = append(visible, row)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(visible)
	}), nil
}

type query struct {
	requireHash      bool
	all              bool
	project, service string
}

// Accept only the canonical form sent by the CLI. Round trips reject
// duplicate keys at both levels, including repeated JSON filter members.
func parseQuery(raw string) (query, bool) {
	if len(raw) > 1024 {
		return query{}, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil || values.Encode() != raw {
		return query{}, false
	}
	var q query
	for name, items := range values {
		if len(items) != 1 {
			return query{}, false
		}
		switch name {
		case "all":
			if items[0] != "1" {
				return query{}, false
			}
			q.all = true
		case "filters":
			var f map[string]map[string]bool
			if json.Unmarshal([]byte(items[0]), &f) != nil || len(f) != 1 || len(f["label"]) == 0 {
				return query{}, false
			}
			encoded, err := json.Marshal(f)
			if err != nil || string(encoded) != items[0] {
				return query{}, false
			}
			for k, v := range f["label"] {
				if k == hashLabel && v {
					q.requireHash = true
					continue
				}
				key, value, ok := strings.Cut(k, "=")
				if !v || !ok || !namePattern.MatchString(value) {
					return query{}, false
				}
				switch {
				case key == projectLabel && q.project == "":
					q.project = value
				case key == serviceLabel && q.service == "":
					q.service = value
				default:
					return query{}, false
				}
			}
		default:
			return query{}, false
		}
	}
	return q, true
}
