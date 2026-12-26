//go:build enginevm

package apple

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// The trusted sample needs only the standard library. Preserve its import
// path and Go version so the existing program and manifest pins still apply.
//
//go:embed testdata/api/main.go
var apiSource string

const apiPackage = "./internal/engine/apple/testdata/api"
const apiModule = "module github.com/pedropinheiro75/stackfork\n\ngo 1.26.10\n"

func compileAPI(ctx context.Context) (program []byte, err error) {
	dir, err := os.MkdirTemp("", "api-build-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err := os.Mkdir(filepath.Join(dir, "tmp"), 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(apiModule), 0600); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, apiPackage), 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, apiPackage, "main.go"), []byte(apiSource), 0600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := apiCompiler(ctx, dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("build API: %w\n%s", err, output)
	}
	return os.ReadFile(filepath.Join(dir, "api"))
}

func apiCompiler(ctx context.Context, dir string) *exec.Cmd {
	return fixtureCompiler(ctx, dir, "api", apiPackage)
}

func fixtureCompiler(ctx context.Context, dir, name, pkg string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build",
		"-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", name, pkg)
	cmd.Dir = dir
	// Let the Go command interrupt its tools before forcing it to exit.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = []string{
		"HOME=" + dir, "TMPDIR=" + filepath.Join(dir, "tmp"), "GOCACHE=" + filepath.Join(dir, "cache"),
		"GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off",
		"CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64", "GOMAXPROCS=2",
	}
	return cmd
}

var compiledAPI = sync.OnceValues(func() ([]byte, error) {
	return compileAPI(context.Background())
})

func buildAPI(t *testing.T) []byte {
	t.Helper()
	program, err := compiledAPI()
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(program)
}

func TestApplicationBuild(t *testing.T) {
	t.Setenv("GOFLAGS", "-invalid-fixture-flag")
	t.Setenv("GOWORK", "invalid-fixture-workspace")
	t.Setenv("STACKFORK_BUILD_CANARY", "synthetic")
	dir := t.TempDir()
	cmd := apiCompiler(t.Context(), dir)
	if cmd.Dir != dir || !filepath.IsAbs(cmd.Path) {
		t.Fatal("expected an absolute compiler path and a private build directory")
	}
	for _, item := range cmd.Environ() {
		if item == "STACKFORK_BUILD_CANARY=synthetic" || item == "GOFLAGS=-invalid-fixture-flag" || item == "GOWORK=invalid-fixture-workspace" {
			t.Fatal("inherited caller settings")
		}
	}
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := compileAPI(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancellation", err)
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatal("canceled build left files", err)
	}
	// Earlier VM tests may have populated the process cache before
	// the synthetic workspace settings took effect.
	fresh, err := compileAPI(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatal("successful build left files", err)
	}
	first := buildAPI(t)
	second := buildAPI(t)
	if len(first) == 0 || !bytes.Equal(first, fresh) || !bytes.Equal(first, second) {
		t.Fatal("inconsistent program")
	}
	first[0] ^= 1
	if bytes.Equal(first, second) {
		t.Fatal("application bytes shared between launches")
	}
	packApplication(t, dir)
}
