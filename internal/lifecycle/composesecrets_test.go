package lifecycle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// Pages ask for the secrets of Compose at every poll. A Compose that does not answer is asked
// one time, one of them waits for it, and its answer counts when it comes.
func TestNobodyWaitsLongForComposeSecrets(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	files := []string{filepath.Join(dir, "app.compose.yaml")}
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".new"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, name+".new"), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	put("app.compose.yaml", "")
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
cd "$DOCKER_TEST_DIR" || exit 1
echo asked >> asked
until [ -e answer ]; do sleep 0.05; done
cat answer
`)
	t.Setenv("DOCKER_TEST_DIR", dir) // Compose sees this one: it starts with DOCKER_
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	was := composeSecretsWait
	composeSecretsWait = 1500 * time.Millisecond
	t.Cleanup(func() { composeSecretsWait = was })
	ask := func() (map[string]string, time.Duration) {
		at := time.Now()
		got := ComposeSecrets(dir, files, "")
		return got, time.Since(at)
	}

	if got, took := ask(); len(got) != 0 || took < composeSecretsWait || took > 10*time.Second {
		t.Fatalf("%v after %v", got, took)
	}
	if got, took := ask(); len(got) != 0 || took > composeSecretsWait/2 {
		t.Errorf("the next one: %v after %v", got, took)
	}
	put("answer", `{"services": {"app": {"secrets": [{"source": "DB_KEY"}]}}, "secrets": {"DB_KEY": {"environment": "SF_UNSET_DB_KEY"}}}`)
	got, end := map[string]string{}, time.Now().Add(20*time.Second)
	for len(got) == 0 && time.Now().Before(end) {
		time.Sleep(20 * time.Millisecond)
		got, _ = ask()
	}
	for range 20 { // and it stays
		if got, _ = ask(); len(got) != 1 || got["DB_KEY"] != "app.compose.yaml" {
			t.Fatalf("after the answer: %v", got)
		}
	}
	if asked, _ := os.ReadFile(filepath.Join(dir, "asked")); strings.Count(string(asked), "asked") != 1 {
		t.Errorf("Compose was asked: %q", asked)
	}
}
