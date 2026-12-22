//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"archive/tar"
	"bytes"
	"context"
	_ "embed"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/docker/adapter.go
var dockerAdapter string

// Keep the guest build, including its entry point and pins, untouched.
// Only the Docker binary substitutes an HTTP entry point for the pipes.
func dockerProgram(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	pkg := filepath.Join(dir, apiPackage)
	for _, path := range []string{pkg, filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const entry = "func main() {"
	if strings.Count(apiSource, entry) != 1 {
		t.Fatal("unexpected API entry point")
	}
	source := strings.Replace(apiSource, entry, "func guestMain() {", 1)
	for name, data := range map[string]string{"go.mod": apiModule, filepath.Join(apiPackage, "main.go"): source, filepath.Join(apiPackage, "adapter.go"): dockerAdapter} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if out, err := apiCompiler(ctx, dir).CombinedOutput(); err != nil {
		t.Fatalf("compile Docker fixture: %v: %s", err, out)
	}
	binary, err := os.ReadFile(filepath.Join(dir, "api"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("API source %s, adapter %s, Docker program %s", digest([]byte(apiSource)), digest([]byte(dockerAdapter)), digest(binary))
	return binary
}

// Build a scratch filesystem locally. There is no parent image, package
// manager, shell, Dockerfile, build context or registry access.
func dockerRoot(t *testing.T, program []byte, path string) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range []struct {
		name string
		mode int64
		data []byte
	}{
		{"data/", 0700, nil}, {"api", 0555, program}, {"path", 0444, []byte(path)},
	} {
		h := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg}
		if f.data == nil {
			h.Typeflag, h.Uid, h.Gid = tar.TypeDir, 1001, 1001
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

type liveCheckout struct {
	checkoutFixture
	endpoint, project string
}

// Give only the Docker phase the selected socket. Neither the guest nor
// the VM harness's CLI subprocesses inherit this environment.
func (c liveCheckout) run(t *testing.T, input io.Reader, name string, args ...string) string {
	t.Helper()
	// Teardown can run after the test context is cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if name == "docker" {
		bin := filepath.Dir(c.cli)
		cmd = c.command(ctx, c.root, bin, filepath.Join(bin, name), args...)
	} else {
		cmd = c.stableCommand(ctx, append([]string{name}, args...)...)
	}
	cmd.Stdin = input
	cmd.Env = append(cmd.Env, "DOCKER_HOST="+c.endpoint, "STACKFORK_PROXY_NAME="+c.project+"-proxy", "STACKFORK_CONFIG_DIR="+filepath.Join(c.dir, "config"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v: %s", name, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (c liveCheckout) docker(t *testing.T, args ...string) string {
	t.Helper()
	return c.run(t, nil, "docker", args...)
}

func (c liveCheckout) sf(t *testing.T, name string, args ...string) string {
	t.Helper()
	return c.run(t, nil, name, args...)
}
