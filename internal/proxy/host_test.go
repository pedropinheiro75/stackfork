package proxy

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHostValidation(t *testing.T) {
	good := Route{Hostname: "app.localhost", Target: "127.0.0.1:4567"}
	for _, routes := range [][]Route{
		{good, good},
		{{Hostname: "bad.invalid", Target: good.Target}},
		{{Hostname: good.Hostname, Target: "localhost:1234"}},
		{{Hostname: good.Hostname, Target: "127.0.0.1:8080"}},
		{{Hostname: good.Hostname, Target: "127.0.0.1:70000"}},
		{{Hostname: good.Hostname, Target: good.Target, IdleProject: "bad"}},
		{{Hostname: "stackfork.localhost", Target: good.Target, IdleProject: "sf-one"}},
	} {
		if _, err := HostHandler(8080, routes); err == nil {
			t.Fatal("accepted", routes)
		}
	}
	h, err := HostHandler(8080, []Route{good})
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"localhost", "unknown.localhost", "app.localhost:80", "app.localhost.invalid", "app.localhost:8080:8080"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatalf("%s: %d", host, w.Code)
		}
	}
}

func testHostProxy(t *testing.T, project string, app http.HandlerFunc) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(app)
	t.Cleanup(up.Close)
	h, err := HostHandler(8080, []Route{{Hostname: "app.localhost", Target: up.Listener.Addr().String(), IdleProject: project}})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func TestHostForward(t *testing.T) {
	for _, project := range []string{"", "sf-test"} {
		s := testHostProxy(t, project, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if r.Host != "app.localhost:8080" || r.RequestURI != "/a%2Fb?k=1&k=2" || r.Method != "POST" || string(b) != "request" {
				t.Errorf("changed request %s %s %s", r.Method, r.Host, r.RequestURI)
			}
			for name, want := range map[string]string{
				"Forwarded": "", "X-Real-IP": "", "X-Forwarded-Port": "", "X-Forwarded-For": "127.0.0.1", "X-Forwarded-Host": r.Host, "X-Forwarded-Proto": "http", "X-Stackfork-Project": project,
			} {
				if r.Header.Get(name) != want {
					t.Errorf("%s = %q", name, r.Header.Get(name))
				}
			}
			w.WriteHeader(201)
		})
		req, _ := http.NewRequest("POST", s.URL+"/a%2Fb?k=1&k=2", strings.NewReader("request"))
		req.Host = "app.localhost:8080"
		for _, name := range []string{"Forwarded", "X-Real-IP", "X-Forwarded-Port", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Stackfork-Project"} {
			req.Header.Set(name, "fake")
		}
		resp, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 201 {
			t.Fatal(resp.Status)
		}
	}
}

func TestHostStream(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	s := testHostProxy(t, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: ready")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	req, _ := http.NewRequest("GET", s.URL, nil)
	req.Host = "app.localhost"
	client := s.Client()
	client.Timeout = 3 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "data: ready\n" {
		t.Fatalf("%q %v", line, err)
	}
}

func TestHostUpgrade(t *testing.T) {
	s := testHostProxy(t, "", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			t.Error("upgrade lost")
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprint(buf, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
		buf.Flush()
		frame := make([]byte, 8)
		if _, err := io.ReadFull(buf, frame); err != nil {
			t.Error(err)
			return
		}
		conn.Write([]byte{0x81, 2, frame[6] ^ frame[2], frame[7] ^ frame[3]})
	})
	c, err := net.DialTimeout("tcp", s.Listener.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	// RFC 6455 section 1.3 handshake example.
	nonce := base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
	fmt.Fprintf(c, "GET /hmr HTTP/1.1\r\nHost: app.localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", nonce)
	reader := bufio.NewReader(c)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil || resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	c.Write([]byte{0x81, 0x82, 1, 2, 3, 4, 'o' ^ 1, 'k' ^ 2})
	frame := make([]byte, 4)
	if _, err := io.ReadFull(reader, frame); err != nil || string(frame) != "\x81\x02ok" {
		t.Fatalf("%x %v", frame, err)
	}
}

// Model a wildcard listener with an in-memory connection. No test ever
// needs to bind a public interface to prove the probe rejects it.
func TestHostWildcardConflict(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	ln, err := listenHost(0, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		if network != "tcp4" || addr != "127.0.0.1:0" || timeout <= 0 {
			t.Fatal("unexpected probe")
		}
		return client, nil
	})
	if ln != nil {
		ln.Close()
		t.Fatal("bound despite a successful probe")
	}
	if err == nil {
		t.Fatal("missing conflict error")
	}
	peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("probe leaked: %v", err)
	}
}
