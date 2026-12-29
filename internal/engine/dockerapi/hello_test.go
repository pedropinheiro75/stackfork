package dockerapi

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
)

// The name is authorized as it is. Nothing expands it or compares its parts.
func TestHelloJob(t *testing.T) {
	if _, err := NewHelloJob(t.Context(), nil); err == nil {
		t.Error("accepted a missing function")
	}
	run := func(context.Context) (Result, error) { return Result{Stdout: []byte("hello\n")}, nil }
	if _, err := NewJob(t.Context(), HelloReference, run); err == nil {
		t.Error("the digest matcher accepted a bare name")
	}
	synctest.Test(t, func(t *testing.T) {
		job, err := NewHelloJob(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		p := servePeer(t, job, HelloReference)
		digest := "@sha256:" + strings.Repeat("1", 64)
		for _, image := range []string{"", "hello-worl", "hello-worlds", "Hello-world", " hello-world", "hello-world ", "hello-world:latest",
			"hello-world:linux", "hello-world" + digest, "library/hello-world", "docker.io/library/hello-world", "docker.io/library/hello-world" + digest, testImage} {
			r := p.request(p.path("create"), []byte(createBody(image, "0,0")))
			r.Header.Set("Content-Type", "application/json")
			resp, err := p.client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			// 404 would make the client pull the image.
			if resp.StatusCode != 400 {
				t.Errorf("%q: %d", image, resp.StatusCode)
			}
		}
		for name, body := range map[string]string{
			"command":     strings.Replace(createBody(HelloReference, "0,0"), `"Cmd":null`, `"Cmd":["/hello"]`, 1),
			"entrypoint":  strings.Replace(createBody(HelloReference, "0,0"), `"Entrypoint":null`, `"Entrypoint":["/hello"]`, 1),
			"environment": strings.Replace(createBody(HelloReference, "0,0"), `"Env":null`, `"Env":["A=1"]`, 1),
		} {
			r := p.request(p.path("create"), []byte(body))
			r.Header.Set("Content-Type", "application/json")
			resp, err := p.client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if body == createBody(HelloReference, "0,0") || resp.StatusCode != 400 {
				t.Errorf("%s: %d", name, resp.StatusCode)
			}
		}
		// None of these used up the job. It then runs once.
		p.create()
		out := p.attach()
		defer out.Close()
		wait := p.wait()
		defer wait.Close()
		p.start()
		if got, err := io.ReadAll(out); err != nil || !strings.Contains(string(got), "hello\n") {
			t.Error("lost the output", len(got), err)
		}
		if got := readAll(t, wait); got != `{"StatusCode":0}`+"\n" {
			t.Error("unexpected status", got)
		}
		p.finished(nil)
	})
}
