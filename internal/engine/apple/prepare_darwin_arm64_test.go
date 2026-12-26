package apple

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

func TestPrepareAfterClose(t *testing.T) {
	for _, sample := range []struct {
		name, file string
		prepare    func(string) (string, error)
		check      func(string, string) (int, error)
	}{
		{"api", "compose.yaml", PrepareSample, CheckPrepared},
		{"status", "status/compose.yaml", PrepareStatusSample, CheckPreparedStatus},
	} {
		for _, first := range []string{"server", "client"} {
			t.Run(sample.name+"/"+first, func(t *testing.T) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				source, err := os.ReadFile(filepath.Join("../composeplan/testdata", sample.file))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".git/HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "compose.yaml"), source, 0600); err != nil {
					t.Fatal(err)
				}
				next := func() (string, int) {
					t.Helper()
					base, err := sample.prepare(root)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := os.RemoveAll(base); err != nil {
							t.Error(err)
						}
					})
					port, err := sample.check(root, base)
					if err != nil {
						t.Fatal(err)
					}
					return base, port
				}

				original, port := next()
				ln, err := proxy.ListenLoopback(port)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				if _, busy := next(); busy == port {
					t.Fatal("selected an active listener")
				}
				closeSampleConnection(t, ln.(*net.TCPListener), first)
				if err := ln.Close(); err != nil {
					t.Fatal(err)
				}

				_, chosen := next()
				if (chosen == port) != (first == "client") {
					t.Fatalf("%s closed first, previous port %d, selected %d", first, port, chosen)
				}
				if prior, err := sample.check(root, original); err != nil || prior != port {
					t.Fatalf("original preparation now has port %d, error %v", prior, err)
				}
				lease, err := forward.Reserve(forward.Service{Project: [32]byte{1}, Slot: 1}, chosen)
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// An active close leaves that end of the connection in TIME_WAIT.
// Wait for each FIN so the close order does not depend on scheduling.
func closeSampleConnection(t *testing.T, ln *net.TCPListener, first string) {
	t.Helper()
	client, err := net.DialTimeout("tcp4", ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.Now().Add(3 * time.Second)
	if err := ln.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	server, err := ln.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if server.RemoteAddr().String() != client.LocalAddr().String() {
		t.Fatal("unexpected connection to the busy listener")
	}
	a, b := server, client.(*net.TCPConn)
	if first == "client" {
		a, b = b, a
	}
	for range 2 {
		if err := b.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := a.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("waiting for FIN: %v", err)
		}
		a, b = b, a
	}
}
