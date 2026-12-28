package dockerapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCreateProfile(t *testing.T) {
	// Digests of the bodies captured from Docker CLI 29.8.2 for testImage,
	// with redirected output and in a terminal with 32 rows and 112 columns.
	for console, want := range map[string]string{
		"0,0":    "fd94db4b304ffe5f48ebdfb4f14feb783acbb793e69b0c6297336b2eca361031",
		"32,112": "19c0b3048e2434b96c94979f16e9e839536c9b7f9d88b9db425158bb0ce04d51",
	} {
		sum := sha256.Sum256([]byte(createBody(testImage, console)))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Error(console, got)
		}
	}
}

func TestCreateConsole(t *testing.T) {
	for _, console := range []string{"32,112", "1,1", "65535,65535"} {
		t.Run(console, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveJob(t, t.Context(), unexpectedRun(t))
				p.console = console
				p.create()
				p.refuse("create")
			})
		})
	}
}

func TestNewJob(t *testing.T) {
	run := func(context.Context) (Result, error) { return Result{}, nil }
	digest := "@sha256:" + strings.Repeat("1", 64)
	for _, image := range []string{"", "local.invalid/task", "local.invalid/task:latest", "local.invalid/task:latest" + digest,
		"task" + digest, "local.invalid/Task" + digest, "local.invalid/../task" + digest, "local.invalid/task\"" + digest,
		"local.invalid/task" + digest + "\n", "local.invalid/task" + digest[:71], strings.Repeat("a", 512) + "/task" + digest} {
		if _, err := NewJob(t.Context(), image, run); err == nil {
			t.Errorf("accepted %q", image)
		}
	}
	if _, err := NewJob(t.Context(), testImage, nil); err == nil {
		t.Error("accepted a missing function")
	}
	a, err := NewJob(t.Context(), "localhost:5000/team/task"+digest, run)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewJob(t.Context(), testImage, run)
	if err != nil {
		t.Fatal(err)
	}
	if !idPattern.MatchString(a.id) || a.id == b.id {
		t.Fatal(a.id, b.id)
	}
}

func TestCreateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveJob(t, t.Context(), unexpectedRun(t))
		post := func(body, path string, change func(*http.Request)) int {
			t.Helper()
			r := p.request(path, []byte(body))
			r.Header.Set("Content-Type", "application/json")
			if change != nil {
				change(r)
			}
			resp, err := p.client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if reply := readAll(t, resp.Body); strings.Contains(reply, p.id) || strings.Contains(reply, "local.invalid") {
				t.Error(reply)
			}
			return resp.StatusCode
		}
		path := p.path("create")
		// The client answers 404 with an image pull.
		refuse := func(name, body string) {
			t.Helper()
			if got := post(body, path, nil); got != 400 {
				t.Errorf("%s: %d", name, got)
			}
		}
		refuse("empty", "")
		refuse("oversized", strings.Repeat("x", 1<<20))
		for _, console := range []string{"0,0", "32,112"} {
			exact := createBody(testImage, console)
			swap := func(from, to string) string {
				t.Helper()
				if strings.Count(exact, from) != 1 {
					t.Fatalf("ambiguous edit %q", from)
				}
				return strings.Replace(exact, from, to, 1)
			}
			for name, body := range map[string]string{
				"other image":  swap(strings.Repeat("1", 64), strings.Repeat("2", 64)),
				"terminal":     swap(`"Tty":false`, `"Tty":true`),
				"input":        swap(`"OpenStdin":false`, `"OpenStdin":true`),
				"environment":  swap(`"Env":null`, `"Env":["A=1"]`),
				"command":      swap(`"Cmd":null`, `"Cmd":["sh"]`),
				"privileged":   swap(`"Privileged":false`, `"Privileged":true`),
				"bind":         swap(`"Binds":null`, `"Binds":["/:/host"]`),
				"network":      swap(`"NetworkMode":"default"`, `"NetworkMode":"host"`),
				"kept":         swap(`"AutoRemove":true`, `"AutoRemove":false`),
				"same length":  swap(`"PidsLimit":0`, `"PidsLimit":1`),
				"duplicate":    swap(`{"Hostname":"",`, `{"Hostname":"","Hostname":"",`),
				"unknown":      swap(`{"Hostname":"",`, `{"Hostname":"","Extra":1,`),
				"short extra":  swap(`{"Hostname":"",`, `{"Hostname":"","A":1,`),
				"missing":      swap(`"Hostname":"",`, ""),
				"trailing":     exact + "\n",
				"second value": exact + exact,
				"truncated":    exact[:len(exact)-1],
			} {
				refuse(name+" with console "+console, body)
			}
		}
		for _, console := range []string{"", "0", ",", "32,", ",112", "32112", "0,112", "32,0", "00,0", "032,112", "32,0112",
			"+32,112", "-32,112", "-1,-1", "32,-0", "32, 112", " 32,112", "32,112 ", "32,112,1", "32.0,112", "3e1,112", "0x20,112",
			"3_2,112", `"32",112`, "null,112", "65536,112", "32,65536", "65536,65536", "99999,99999", "4294967328,1", "32,112],[0"} {
			refuse("console "+console, createBody(testImage, console))
		}
		exact := createBody(testImage, "0,0")
		for name, change := range map[string]func(*http.Request){
			"type":    func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
			"charset": func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=utf-8") },
			"chunked": func(r *http.Request) { r.ContentLength = -1 },
			"upgrade": func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "tcp") },
		} {
			if got := post(exact, path, change); got != 400 {
				t.Errorf("%s: %d", name, got)
			}
		}
		for _, suffix := range []string{"?name=x", "?platform=linux%2Famd64", "?"} {
			if got := post(exact, path+suffix, nil); got != 400 {
				t.Errorf("%s: %d", suffix, got)
			}
		}
		// None of these requests consumed the job.
		p.create()
		p.refuse("create")
	})
}

func TestCreateStalledBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveJob(t, t.Context(), unexpectedRun(t))
		conn, err := p.listener.dial()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		begin := time.Now()
		body := createBody(testImage, "0,0")
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", p.path("create"), len(body), body[:100]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Fatal(err)
		}
		// The server can wait another half second before it closes.
		if got := time.Since(begin); got < socketLimit || got > socketLimit+time.Second {
			t.Fatal(got)
		}
		p.create()
	})
}
