//go:build enginecli && (darwin || linux)

package dockerapi

import (
	"context"
	"strings"
	"testing"
)

// TestDockerHello checks the literal request of the installed client. The
// function stands in for the program, so this proves nothing about the image.
func TestDockerHello(t *testing.T) {
	serve := func(t *testing.T, run func(context.Context) (Result, error)) *jobClient {
		t.Helper()
		job, err := NewHelloJob(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		return serveClientJob(t, job)
	}
	create := "POST " + prefix + "/containers/create"
	t.Run("success", func(t *testing.T) {
		c := serve(t, func(context.Context) (Result, error) { return Result{Stdout: []byte("out\n")}, nil })
		if code, stdout, stderr := c.run(t, "hello-world"); code != 0 || stdout != "out\n" || stderr != "" {
			t.Fatal(code, len(stdout), len(stderr))
		}
		c.sent(t, create, "POST "+prefix+"/containers/ID/attach?stderr=1&stdout=1&stream=1",
			"POST "+prefix+"/containers/ID/wait?condition=removed", "POST "+prefix+"/containers/ID/start")
		c.settled(t)
		if err := c.Err(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		c := serve(t, unexpectedRun(t))
		for _, args := range [][]string{
			{"hello-world:latest"},
			{"docker.io/library/hello-world"},
			{"hello-world@sha256:" + strings.Repeat("1", 64)},
			{"hello-world", "/hello"},
			{"--entrypoint", "/hello", "hello-world"},
			{"--env", "A=1", "hello-world"},
			{"--volume", "/tmp:/tmp", "hello-world"},
			{testImage},
		} {
			code, stdout, stderr := c.run(t, args...)
			if code != 125 || stdout != "" || !strings.Contains(stderr, "unsupported container options or image") {
				t.Fatal(args, code, len(stdout), len(stderr))
			}
			// The client must not follow with a pull or a second create.
			c.sent(t, create)
		}
	})
}
