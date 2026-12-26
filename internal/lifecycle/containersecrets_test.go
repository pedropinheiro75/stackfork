package lifecycle

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/redact"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// dockerWith is a docker whose containers were made with these environments. The words
// of STACKFORK_TEST_SAID go to stderr, with exit 1.
func dockerWith(t *testing.T, containers map[string][]string) {
	t.Helper()
	dir := t.TempDir()
	var ids, answer strings.Builder
	for service, env := range containers {
		b, err := json.Marshal(map[string]any{"service": service, "env": env})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&ids, service+"-id")
		fmt.Fprintln(&answer, string(b))
	}
	for name, text := range map[string]string{"ids": ids.String(), "answer": answer.String()} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
cd "$STACKFORK_TEST_DOCKER" || exit 1
if [ "$1" = ps ]; then echo "$*" > asked; cat ids; exit; fi
echo "$*" >> asked
cat answer
[ -z "$STACKFORK_TEST_SAID" ] || { echo "$STACKFORK_TEST_SAID" >&2; exit 1; }
`)
	t.Setenv("STACKFORK_TEST_DOCKER", dir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A container has the values that it was made with, whatever the references and the
// overrides have now.
func TestContainerSecrets(t *testing.T) {
	dir := envInstance(t)
	info, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	containers := map[string][]string{
		"web": {
			"NPM_TOKEN=old-token-123",        // a reference
			"AUTH_LINE=Bearer old-token-123", // the same one inside a value
			"STRIPE_KEY=sk-old-0123456789",   // an override that is not there any more
			"API_KEY=literal-key",            // the project writes this one itself
			"DB_PASSWORD=file-secret",        // and this one is in its env file
			"PLAIN=x", "PATH=/bin", "EMPTY_TOKEN=", "no sign",
		},
		"gone": {"OLD_TOKEN=of-a-service-that-is-gone"}, // the project does not have it any more
	}
	dockerWith(t, containers)
	masks := func(known ...redact.Secret) string {
		t.Helper()
		got, err := ContainerSecrets(t.Context(), "sf-p", dir, info, known)
		if err != nil {
			return err.Error()
		}
		var all []string
		for _, s := range got.Secrets {
			all = append(all, s.Name+"="+s.Value)
		}
		slices.Sort(all)
		for service, names := range got.Unknown {
			all = append(all, "unknown "+service+": "+strings.Join(names, ","))
		}
		return strings.Join(all, " ")
	}
	want := "NPM_TOKEN=old-token-123 NPM_TOKEN=old-token-123 gone/OLD_TOKEN=of-a-service-that-is-gone web/STRIPE_KEY=sk-old-0123456789"
	if got := masks(); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	asked, _ := os.ReadFile(filepath.Join(os.Getenv("STACKFORK_TEST_DOCKER"), "asked"))
	if lines := strings.Split(string(asked), "\n"); lines[0] != "ps -aq --no-trunc --filter label=com.docker.compose.project=sf-p" || !strings.HasPrefix(lines[1], "container inspect --format ") || !strings.Contains(lines[1], " web-id") {
		t.Errorf("%s", asked)
	}
	// a container that went away meanwhile has no log either
	t.Setenv("STACKFORK_TEST_SAID", "Error response from daemon: No such container: db-id")
	if got := masks(); got != want {
		t.Errorf("one went away: %s", got)
	}
	t.Setenv("STACKFORK_TEST_SAID", "Cannot connect to the Docker daemon")
	if got := masks(); got != "Cannot connect to the Docker daemon" {
		t.Errorf("docker does not answer: %s", got)
	}
	t.Setenv("STACKFORK_TEST_SAID", "")
	if got := masks(redact.Secret{Name: "npm_token", Value: "new-token-123"}, redact.Secret{Name: "npm_token", Value: "old-token-123"}); got != "gone/OLD_TOKEN=of-a-service-that-is-gone web/STRIPE_KEY=sk-old-0123456789" {
		t.Errorf("a value that is remembered is no news: %s", got)
	}
	// the container is from before the project changed the text around the secret
	dockerWith(t, map[string][]string{"web": {"NPM_TOKEN=old-token-123", "AUTH_LINE=Basic old-token-123"}, "db": {"X=1"}})
	if got := masks(); got != "NPM_TOKEN=old-token-123 unknown web: NPM_TOKEN" {
		t.Errorf("another text around it: %s", got)
	}
	dockerWith(t, nil)
	if got := masks(); got != "" {
		t.Errorf("no container: %s", got)
	}
}

func TestSecretsInAValue(t *testing.T) {
	vault := map[string]bool{"DB_PASSWORD": true, "TOK": true}
	for _, c := range []struct{ template, value, want string }{
		{"${TOK}", "a-value", "TOK=a-value"},
		{"postgres://app:${DB_PASSWORD}@db/app", "postgres://app:hunter@22@db/app", "DB_PASSWORD=hunter@22"},
		{"${TOK}:${DB_PASSWORD}", "one:two", "DB_PASSWORD=two TOK=one"},
		// a value can have the text that is between the two: nobody knows where the first one ends
		{"${TOK}:${DB_PASSWORD}", "first:secret:secondsecret", "DB_PASSWORD=secondsecret DB_PASSWORD=secret:secondsecret TOK=first TOK=first:secret"},
		{"<${TOK}--${DB_PASSWORD}--${TOK}>", "<a---b--c>", "DB_PASSWORD=-b DB_PASSWORD=b TOK=a TOK=a- TOK=c"},
		{"a$$b ${TOK} (x)+", "a$b v.1\nv.2 (x)+", "TOK=v.1\nv.2"},
		{"${OTHER} ${TOK}", "${OTHER} v", "TOK=v"},
		{"new ${TOK}", "old v", "?"}, // the project changed since
		{"${TOK} new", "v old", "?"},
		{"${TOK}:${DB_PASSWORD}", "one", "?"},
		{"${TOK}${DB_PASSWORD}", "onetwo", "?"}, // nothing says where one ends
	} {
		var got []string
		found, ok := templateOf(c.template, vault).secrets(c.value)
		for _, s := range found {
			got = append(got, s.Name+"="+s.Value)
		}
		if !ok {
			got = []string{"?"}
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%q, %q: %q, want %q", c.template, c.value, s, c.want)
		}
	}
	if _, ok := templateOf("${TOK}:${TOK}:${TOK}", vault).secrets(strings.Repeat("a:", 100)); ok {
		t.Error("there are too many ways to cut it")
	}
	known := map[string][]string{"TOK": {"one", "first:secret"}, "DB_PASSWORD": {"secondsecret"}}
	for _, c := range []struct {
		template, value string
		want            bool
	}{
		{"${TOK}:${DB_PASSWORD}", "first:secret:secondsecret", true}, {"${TOK}${DB_PASSWORD}", "onesecondsecret", true},
		{"${TOK}:${DB_PASSWORD}", "two:secondsecret", false}, {"${TOK}:${DB_PASSWORD}!", "one:secondsecret", false}, {"x${TOK}", "one", false},
	} {
		if got := templateOf(c.template, vault).has(c.value, known); got != c.want {
			t.Errorf("%q has %q: %v", c.template, c.value, got)
		}
	}
}

// A secret-like value that a change takes from a local app is still in the app and its
// log. The name says so until the app starts again. A container and a plain value need
// no such word.
func TestReplacedSecretsOfALocalApp(t *testing.T) {
	dir := envInstance(t)
	replaced := func() string {
		t.Helper()
		var out []string
		for _, app := range []string{"app", "web"} {
			names, err := ReplacedSecrets(dir, app)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, app+strings.Join(append([]string{""}, names...), " "))
		}
		return strings.Join(out, ", ")
	}
	set := func(service string, values map[string]string, unset ...string) {
		t.Helper()
		if err := SetEnvOverrides(dir, service, values, unset, true); err != nil {
			t.Fatal(err)
		}
	}
	set("app", map[string]string{"API_TOKEN": "first-value", "PLAIN": "1", "X_KEY": "same"})
	set("web", map[string]string{"API_TOKEN": "first-value"})
	set("app", map[string]string{"PLAIN": "2", "X_KEY": "same"})
	if got := replaced(); got != "app, web" {
		t.Errorf("nothing was replaced: %s", got)
	}
	set("app", map[string]string{"API_TOKEN": "second-value"})
	set("web", map[string]string{"API_TOKEN": "second-value"})
	set("app", map[string]string{"API_TOKEN": "third-value"}, "X_KEY")
	if got := replaced(); got != "app API_TOKEN X_KEY, web" {
		t.Error(got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, state.EnvOverridesFile)); strings.Contains(string(b), "first-value") || strings.Contains(string(b), "same") {
		t.Errorf("the old values are not kept: %s", b)
	}
	if err := HostLogStarts(dir, "app"); err != nil {
		t.Fatal(err)
	}
	if got := replaced(); got != "app, web" {
		t.Errorf("the app started again: %s", got)
	}
	// also when nothing is left to override
	if _, _, err := ClearEnvOverrides(dir, ""); err != nil {
		t.Fatal(err)
	}
	if o, _ := state.ReadEnvOverrides(dir); o.Count() != 0 || replaced() != "app API_TOKEN, web" {
		t.Errorf("after a clear: %+v", o)
	}
	if err := HostLogStarts(dir, "app"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, state.EnvOverridesFile)); !os.IsNotExist(err) {
		t.Errorf("a file that says nothing goes: %v", err)
	}
	if err := HostLogStarts(dir, "app"); err != nil {
		t.Errorf("nothing to forget: %v", err)
	}
}
