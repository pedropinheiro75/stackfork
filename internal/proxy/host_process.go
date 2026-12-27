package proxy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Control stays in private state. There is no admin HTTP endpoint, PID file
// or Docker socket in the forwarding path. Writers hold the proxy lock.
type hostConfig struct {
	Generation string
	Port       int
	Routes     []Route
}

func hostPath(base string) string { return filepath.Join(Dir(base), "host.json") }
func hostLock(base string) string { return filepath.Join(Dir(base), "host.lock") }
func hostAck(base string) string  { return filepath.Join(Dir(base), "host-ready") }

func UsesHost(base string) bool {
	_, err := os.Stat(hostPath(base))
	return !os.IsNotExist(err)
}

func HostRunning(base string) bool { return state.Held(hostLock(base)) }

func readHost(base string) (hostConfig, error) {
	var cfg hostConfig
	b, err := os.ReadFile(hostPath(base))
	if err != nil {
		return cfg, err
	}
	err = json.Unmarshal(b, &cfg)
	return cfg, err
}

// AcknowledgedHostRoutes returns the routes installed by the host child.
// During reload host.json can point at a new watcher while the child still
// forwards to the previous one. Until it acknowledges that generation,
// there is no confirmed route to advertise.
func AcknowledgedHostRoutes(base string, port int) map[string]Route {
	cfg, err := readHost(base)
	if err != nil || cfg.Generation == "" || cfg.Port != port {
		return nil
	}
	b, err := os.ReadFile(hostAck(base))
	var ack string
	if err != nil || json.Unmarshal(b, &ack) != nil || ack != cfg.Generation || !HostRunning(base) {
		return nil
	}
	routes := make(map[string]Route, len(cfg.Routes))
	for _, r := range cfg.Routes {
		if _, duplicate := routes[r.Hostname]; duplicate {
			return nil
		}
		routes[r.Hostname] = r
	}
	return routes
}

// SelectCaddy only changes the backend after an explicit stop.
func SelectCaddy(base string) error {
	return WithLock(base, func() error {
		if HostRunning(base) {
			return errors.New("run proxy down before switching to Caddy")
		}
		if err := os.Remove(hostPath(base)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	})
}

// SetHost starts or reloads the child. It acknowledges a configuration only
// after binding the listener and installing the complete route table.
func SetHost(base string, port int, routes []Route) (result error) {
	if _, err := HostHandler(port, routes); err != nil {
		return err
	}
	running := HostRunning(base)
	// A failed first bind must not select a new backend.
	if !UsesHost(base) {
		defer func() {
			if result != nil {
				os.Remove(hostPath(base))
			}
		}()
	}
	if running {
		old, err := readHost(base)
		if err != nil {
			return err
		}
		if old.Port != port {
			return errors.New("run proxy down before changing the host proxy port")
		}
	}
	cfg := hostConfig{Generation: rand.Text(), Port: port, Routes: routes}
	if err := state.WritePrivate(hostPath(base), cfg); err != nil {
		return err
	}
	if !running {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(exe, "--state-dir", base, "proxy", "serve", cfg.Generation)
		cmd.SysProcAttr = state.DetachAttr()
		// The long-lived listener does not need a checkout or its environment.
		cmd.Dir = Dir(base)
		cmd.Env = []string{"HOME=" + base, "USERPROFILE=" + base}
		if root := os.Getenv("SystemRoot"); root != "" {
			cmd.Env = append(cmd.Env, "SystemRoot="+root)
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		go cmd.Wait()
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var ack string
		b, _ := os.ReadFile(hostAck(base))
		if json.Unmarshal(b, &ack) == nil {
			if ack == "error-"+cfg.Generation {
				return fmt.Errorf("cannot listen on 127.0.0.1:%d", port)
			}
			if ack == cfg.Generation && HostRunning(base) {
				return WritePort(base, port)
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("host proxy did not acknowledge the route update")
}

func StopHost(base string) error {
	last, _ := readHost(base)
	if err := state.WritePrivate(hostPath(base), hostConfig{Generation: rand.Text(), Routes: last.Routes}); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for HostRunning(base) {
		if time.Now().After(deadline) {
			return errors.New("host proxy did not stop")
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}

func ServeHost(base, generation string) error {
	lock, err := state.TryLock(hostLock(base))
	if err != nil {
		return err
	}
	defer lock.Release()
	cfg, err := readHost(base)
	if err != nil || cfg.Generation != generation || generation == "" {
		return errors.New("stale host proxy configuration")
	}
	gatewayPort := func() int { return GatewayPort(base) }
	handler, err := hostHandler(cfg.Port, cfg.Routes, gatewayPort)
	if err != nil {
		return err
	}
	ln, err := ListenLoopback(cfg.Port)
	if err != nil {
		state.WritePrivate(hostAck(base), "error-"+generation)
		return err
	}
	defer ln.Close()
	var current atomic.Pointer[http.Handler]
	current.Store(&handler)
	var idle sync.Map
	server := &http.Server{
		ConnState: func(c net.Conn, state http.ConnState) {
			if state == http.StateIdle {
				idle.Store(c, true)
			} else {
				idle.Delete(c)
			}
		},
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*current.Load()).ServeHTTP(w, r) }),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
	}
	defer func() {
		// An intentional stop closes idle keep-alives immediately. Leaving
		// them in TIME_WAIT prevents an exclusive rebind on the next up.
		idle.Range(func(k, v any) bool {
			if c, ok := k.(*net.TCPConn); ok {
				c.SetLinger(0)
			}
			return true
		})
		server.Close()
	}()
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	if err := state.WritePrivate(hostAck(base), generation); err != nil {
		return err
	}
	var previous os.FileInfo
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			fi, err := os.Stat(hostPath(base))
			if err != nil {
				return err
			}
			if previous != nil && os.SameFile(previous, fi) && fi.ModTime() == previous.ModTime() {
				continue
			}
			previous = fi
			next, err := readHost(base)
			if err != nil {
				return err
			}
			if next.Generation == generation {
				continue
			}
			if next.Port == 0 {
				return nil
			}
			if next.Port != cfg.Port {
				return errors.New("host proxy port changed")
			}
			h, err := hostHandler(next.Port, next.Routes, gatewayPort)
			if err != nil {
				return err
			}
			current.Store(&h)
			generation = next.Generation
			if err := state.WritePrivate(hostAck(base), generation); err != nil {
				return err
			}
		}
	}
}

// ErrPortInUse reports that a listener already accepts connections on the
// port. It never matches syscall.EADDRINUSE, because forward.Reclaim retries
// that error and must not wait for an active listener.
var ErrPortInUse = errors.New("proxy port already in use")

// ListenLoopback reserves an exclusive IPv4 loopback listener. Port zero
// asks the kernel to select an available port.
func ListenLoopback(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, errors.New("invalid loopback port")
	}
	if port == 0 {
		return bindLoopback(HostTarget("host", 0))
	}
	return listenHost(port, net.DialTimeout)
}

// LoopbackPortBusy checks whether an exclusive bind would fail without
// connecting to an existing service. It leaves the port unreserved.
// ListenLoopback still checks for wildcard listeners at startup.
func LoopbackPortBusy(port int) bool {
	ln, err := bindLoopback(HostTarget("host", port))
	if err != nil {
		return true
	}
	return ln.Close() != nil
}

// A successful loopback connection also detects an existing wildcard
// listener. Keep the exclusive bind as the final check against a race.
func listenHost(port int, dial func(string, string, time.Duration) (net.Conn, error)) (net.Listener, error) {
	addr := HostTarget("host", port)
	if conn, err := dial("tcp4", addr, 300*time.Millisecond); err == nil {
		conn.Close()
		return nil, ErrPortInUse
	}
	return bindLoopback(addr)
}

func bindLoopback(addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: exclusiveBind}
	return lc.Listen(context.Background(), "tcp4", addr)
}
