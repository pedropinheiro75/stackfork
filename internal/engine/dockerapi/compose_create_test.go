package dockerapi

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestComposeProfile(t *testing.T) {
	// Digest of the body captured from Compose 5.5.0. The random temporary
	// directory of the capture is replaced with this fixed one.
	sum := sha256.Sum256([]byte(composeBody("sf-attached", "/private/tmp/sf-attached", sampleProject.Image)))
	if got := hex.EncodeToString(sum[:]); got != "c7cfd7291b85cd412508381cfe546916495e28bd61354df4327776bc32e36154" {
		t.Error(got)
	}
	// The captured hash is that of the documented service and nothing else.
	sum = sha256.Sum256([]byte(`{"command":null,"entrypoint":null,"image":"hello-world","network_mode":"none"}`))
	if got := hex.EncodeToString(sum[:]); got != composeHash {
		t.Error(got)
	}
	// A path can't end its JSON string.
	if got := composeBody("a", `/tmp/","Env":["A=1"],"<x>`, sampleProject.Image); !strings.Contains(got, `"/tmp/\",\"Env\":[\"A=1\"],\"\u003cx\u003e"`) {
		t.Error(got)
	}
}

func TestComposeCreateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveCompose(t, t.Context(), unexpectedRun(t))
		_, path := p.target("create")
		post := func(path, body string, change func(*http.Request)) (int, string) {
			t.Helper()
			r := p.request("POST", path, body)
			r.Header.Set("Content-Type", "application/json")
			if change != nil {
				change(r)
			}
			resp, err := p.client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			return resp.StatusCode, readAll(t, resp.Body)
		}
		swap := func(from, to string) string {
			t.Helper()
			if strings.Count(p.body, from) != 1 {
				t.Fatalf("ambiguous edit %q", from)
			}
			return strings.Replace(p.body, from, to, 1)
		}
		for name, body := range map[string]string{
			"empty":        "",
			"oversized":    strings.Repeat("x", 1<<20),
			"truncated":    p.body[:len(p.body)-1],
			"trailing":     p.body + "\n",
			"docker run":   createBody(HelloReference, "0,0"),
			"other digest": swap(sampleProject.Image, "sha256:"+strings.Repeat("b", 64)),
			"image tag":    swap(`"Image":"hello-world"`, `"Image":"hello-world:latest"`),
			"project":      swap(`compose.project":"sf-sample"`, `compose.project":"sf-simple"`),
			"directory":    swap(`working_dir":"/private/tmp/sf-sample"`, `working_dir":"/private/tmp/sf-simple"`),
			"file":         swap("/compose.yaml", "/another.yaml"),
			"two files":    swap("/compose.yaml", "/compose.yaml,/b.yaml"),
			"service":      swap(`compose.service":"hello"`, `compose.service":"other"`),
			"number":       swap(`container-number":"1"`, `container-number":"2"`),
			"one-off":      swap(`oneoff":"False"`, `oneoff":"True"`),
			"config hash":  swap(composeHash, strings.Repeat("0", 64)),
			"version":      swap(`"5.5.0"`, `"5.5.1"`),
			"extra label":  swap(`"Labels":{`, `"Labels":{"a":"b",`),
			"command":      swap(`"Cmd":null`, `"Cmd":["sh"]`),
			"entrypoint":   swap(`"Entrypoint":null`, `"Entrypoint":["sh"]`),
			"environment":  swap(`"Env":null`, `"Env":["A=1"]`),
			"user":         swap(`"User":""`, `"User":"0"`),
			"terminal":     swap(`"Tty":false`, `"Tty":true`),
			"bind":         swap(`"Binds":null`, `"Binds":["/:/host"]`),
			"network":      swap(`"NetworkMode":"none"`, `"NetworkMode":"host"`),
			"port":         swap(`"PortBindings":{}`, `"PortBindings":{"80/tcp":[{}]}`),
			"privileged":   swap(`"Privileged":false`, `"Privileged":true`),
			"capability":   swap(`"CapAdd":null`, `"CapAdd":["ALL"]`),
			"device":       swap(`"Devices":null`, `"Devices":[{}]`),
			"restart":      swap(`"RestartPolicy":{"Name":""`, `"RestartPolicy":{"Name":"always"`),
			"same length":  swap(`"ShmSize":0`, `"ShmSize":1`),
			"duplicate":    swap(`{"Hostname":"",`, `{"Hostname":"","Hostname":"",`),
			"networks":     swap(`"ReadonlyPaths":null}}`, `"ReadonlyPaths":null},"NetworkingConfig":{}}`),
		} {
			status, reply := post(path, body, nil)
			// The client answers 404 with an image pull.
			if status != 400 || reply != `{"message":"unsupported container options or image"}`+"\n" {
				t.Error(name, status, reply)
			}
		}
		base := prefix + "/containers/create"
		for _, target := range []string{base, base + "?name=", base + "?name=sf-sample-hello-2", base + "?name=sf-sample-hello-1&platform=linux",
			base + "?platform=&name=sf-sample-hello-1", base + "?name=sf%2Dsample-hello-1", "/containers/create?name=sf-sample-hello-1"} {
			if status, _ := post(target, p.body, nil); status != 400 {
				t.Error(target, status)
			}
		}
		for name, change := range map[string]func(*http.Request){
			"type":    func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
			"chunked": func(r *http.Request) { r.ContentLength = -1; r.Body = io.NopCloser(strings.NewReader(p.body)) },
			"upgrade": func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "tcp") },
		} {
			if status, _ := post(path, p.body, change); status != 400 {
				t.Error(name, status)
			}
		}
		// None of these used up the job.
		p.read("create", 201)
		p.refuse("create")
	})
}

// A slow client can't hold the job, but it gets a complete answer. Each body
// here outlasts the server's own write timeout.
func TestComposeCreateDeadline(t *testing.T) {
	const sent = 100
	const late = socketLimit - time.Second
	const refused = `{"message":"unsupported container options or image"}` + "\n"
	body := composeBody(sampleProject.Name, sampleProject.Directory, sampleProject.Image)
	for name, test := range map[string]struct {
		tail   string // Sent late. Without it, the body stays incomplete.
		status int
		after  time.Duration
	}{
		"incomplete": {"", 400, socketLimit},
		"invalid":    {body[sent:len(body)-1] + "!", 400, late},
		"valid":      {body[sent:], 201, late},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveCompose(t, t.Context(), unexpectedRun(t))
				begin := time.Now()
				conn := p.partial(body[:sent])
				if test.tail != "" {
					time.Sleep(late)
					if _, err := io.WriteString(conn, test.tail); err != nil {
						t.Fatal(err)
					}
				}
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				reply := readAll(t, resp.Body)
				if got := time.Since(begin); resp.StatusCode != test.status || got != test.after {
					t.Error(resp.Status, got)
				}
				if test.status == 400 {
					if reply != refused || p.stage() != jobIdle {
						t.Error(reply, p.stage())
					}
					p.read("create", 201)
				} else if !strings.Contains(reply, p.job.id) {
					t.Error(reply)
				}
				p.refuse("create")
			})
		})
	}
}

// A client that doesn't read the refusal loses it after a second limit.
func TestComposeCreateUnread(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveCompose(t, t.Context(), unexpectedRun(t))
		conn := p.partial(p.body[:100])
		time.Sleep(2 * socketLimit)
		synctest.Wait()
		if got := readAll(t, conn); got != "" {
			t.Errorf("%q", got)
		}
		p.read("create", 201)
	})
}

// partial opens a connection and sends a create request with only the start
// of its body.
func (p *composePeer) partial(head string) net.Conn {
	p.t.Helper()
	conn, err := p.dial()
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { conn.Close() })
	_, path := p.target("create")
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", path, len(p.body), head); err != nil {
		p.t.Fatal(err)
	}
	return conn
}
