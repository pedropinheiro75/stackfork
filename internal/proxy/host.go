package proxy

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
)

// HostHandler compiles a complete routing table before it becomes visible.
// Neither a URL nor any client header can select an upstream address.
func HostHandler(port int, routes []Route) (http.Handler, error) {
	return hostHandler(port, routes, nil)
}

func hostHandler(port int, routes []Route, gatewayPort func() int) (http.Handler, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("invalid proxy port")
	}
	table := make(map[string]Route, len(routes))
	for _, route := range routes {
		host, err := identity.BrowserHostname("", route.Hostname)
		if err != nil || host != route.Hostname {
			return nil, errors.New("invalid proxy hostname")
		}
		if _, exists := table[host]; exists {
			return nil, fmt.Errorf("duplicate route for %s", host)
		}
		_, service, err := net.SplitHostPort(route.Target)
		n, parseErr := strconv.Atoi(service)
		if err != nil || parseErr != nil || n < 1 || n > 65535 || n == port || route.Target != HostTarget("host", n) {
			return nil, fmt.Errorf("invalid proxy target for %s", host)
		}
		if route.IdleProject != "" && (!identity.InstancePattern.MatchString(route.IdleProject) || host == identity.ReservedHostname) {
			return nil, errors.New("invalid idle route")
		}
		table[host] = route
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, p, err := net.SplitHostPort(host); err == nil && p == strconv.Itoa(port) {
			host = h
		}
		route, ok := table[host]
		if !ok || r.URL.IsAbs() || r.Method == http.MethodConnect {
			http.NotFound(w, r)
			return
		}
		// The detached host can outlive the dashboard that installed this
		// route. A successor may register a new port before it reloads us.
		if route.IdleProject != "" && gatewayPort != nil && route.Target != HostTarget("host", gatewayPort()) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Wake unavailable. Check the Stackfork dashboard and try again.", http.StatusServiceUnavailable)
			return
		}
		rp := httputil.ReverseProxy{
			Transport: localTransport,
			ErrorLog:  log.New(io.Discard, "", 0),
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme = "http"
				pr.Out.URL.Host = route.Target
				pr.Out.Host = pr.In.Host
				for name := range pr.Out.Header {
					lower := strings.ToLower(name)
					if strings.HasPrefix(lower, "x-forwarded-") || lower == "x-real-ip" || lower == "x-stackfork-project" {
						pr.Out.Header.Del(name)
					}
				}
				pr.SetXForwarded()
				if route.IdleProject != "" {
					pr.Out.Header.Set("X-Stackfork-Project", route.IdleProject)
				} else {
					pr.Out.Header.Del("X-Stackfork-Probe")
				}
			},
		}
		rp.ServeHTTP(w, r)
	}), nil
}

// No environment proxy, DNS lookup or proxy authentication for local apps.
var localTransport = &http.Transport{
	DialContext:     (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	IdleConnTimeout: 60 * time.Second,
}
