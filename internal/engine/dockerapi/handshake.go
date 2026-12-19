// Package dockerapi experiments with Docker client negotiation. It opens
// no socket and has no access to the guest or the host Docker daemon.
package dockerapi

import (
	"encoding/json"
	"net/http"
	"regexp"
)

const version = "1.51"
const prefix = "/v" + version

var versionPath = regexp.MustCompile(`^/v[0-9]+\.[0-9]+/version$`)

// Handshake serves only the discovery requests for an experimental Linux
// arm64 guest. Never mount it as a fallback to a real Docker daemon.
func Handshake(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.Header.Get("Upgrade") != "" ||
		r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.RequestURI != r.URL.Path {
		reject(w, http.StatusBadRequest, "unsupported request framing or target")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		reject(w, http.StatusNotImplemented, "unsupported Docker operation")
		return
	}
	switch r.URL.Path {
	case "/_ping":
		w.Header().Set("API-Version", version)
		w.Header().Set("OSType", "linux")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", "2")
		if r.Method == http.MethodGet {
			w.Write([]byte("OK"))
		}
	case "/version", prefix + "/version":
		if r.Method != http.MethodGet {
			reject(w, http.StatusNotImplemented, "unsupported Docker operation")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"Version":       "0.0.0-experimental",
			"ApiVersion":    version,
			"MinAPIVersion": version,
			"Os":            "linux", "Arch": "arm64",
			"Platform": map[string]string{"Name": "Stackfork"},
		})
	default:
		if versionPath.MatchString(r.URL.Path) {
			reject(w, http.StatusBadRequest, "only Docker API "+version+" is supported")
			return
		}
		reject(w, http.StatusNotImplemented, "unsupported Docker operation")
	}
}

func reject(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"message": message})
}
