package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/secretstore"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

func cacheClock(t *testing.T, now *time.Time) {
	t.Helper()
	old := secretCache.now
	secretCache.now = func() time.Time { return *now }
	t.Cleanup(func() { secretCache.now = old })
}

func TestLogSecretsNeedACheckForOPUntilTheValuesAreRemembered(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	t.Setenv("SF_TEST_LOGSEC_ENV", "env-value-123456")
	dir := t.TempDir()
	info := &state.Manifest{Root: t.TempDir(), Secrets: map[string]string{
		"STRIPE": "op://Dev/acme-stripe/test-key", "PLAIN": "env:SF_TEST_LOGSEC_ENV"}}
	now := time.Now()
	cacheClock(t, &now)

	if _, err := LogSecrets(dir, info); !errors.Is(err, ErrCheckSecrets) {
		t.Fatalf("empty cache with an op:// reference: %v", err)
	}
	CacheSecrets(dir, SecretValues{"STRIPE": {Ref: "op://Dev/acme-stripe/test-key", Value: "op-value-123456"}}, SecretsGiven(dir))
	got, err := LogSecrets(dir, info)
	if err != nil || len(got) != 2 {
		t.Fatalf("remembered: %v %v", got, err)
	}
	now = now.Add(SecretCacheTTL + time.Minute)
	if _, err := LogSecrets(dir, info); !errors.Is(err, ErrCheckSecrets) {
		t.Fatalf("an 8 hour old cache must be gone: %v", err)
	}
}

func TestLogSecretsNeedNoCheckWithoutOP(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	t.Setenv("SF_TEST_LOGSEC_ENV", "env-value-123456")
	info := &state.Manifest{Root: t.TempDir(), Secrets: map[string]string{"PLAIN": "env:SF_TEST_LOGSEC_ENV"}}
	got, err := LogSecrets(t.TempDir(), info)
	if err != nil || len(got) != 1 || got[0].Value != "env-value-123456" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := LogSecrets(t.TempDir(), &state.Manifest{Root: t.TempDir()}); err != nil {
		t.Fatalf("no secrets: %v", err)
	}
}

func gateInfo(t *testing.T, refs map[string]string) *state.Manifest {
	t.Helper()
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	return &state.Manifest{Root: t.TempDir(), Secrets: refs}
}

// Review I4: the dashboard log view must not show a log it cannot redact,
// whatever the reference kind: an unresolved env: or npmrc: ${VAR} (the
// dashboard has no shell environment) or a locked keychain gates like op://.
func TestLogSecretsGateForEveryUnresolvedKind(t *testing.T) {
	npmrc := filepath.Join(t.TempDir(), "npmrc")
	os.WriteFile(npmrc, []byte("//npm.pkg.github.com/:_authToken=${SF_TEST_GATE_NPM}\n"), 0o600)
	locked := testsupport.FakeExe(t, filepath.Join(t.TempDir(), "security"), "#!/bin/sh\necho 'User interaction is not allowed.' >&2\nexit 36\n")
	old := *secretstore.Default
	secretstore.Default.GOOS, secretstore.Default.Security = "darwin", locked
	t.Cleanup(func() { *secretstore.Default = old })
	os.Unsetenv("SF_TEST_GATE_ENV")
	os.Unsetenv("SF_TEST_GATE_NPM")
	for name, tc := range map[string]struct{ ref, want string }{
		"env":      {"env:SF_TEST_GATE_ENV", "shell environment"},
		"npmrc":    {"npmrc:" + npmrc + "#npm.pkg.github.com", "shell environment"},
		"keychain": {"keychain:acme-locked", "Unlock the keychain"},
		"op":       {"op://Dev/acme-stripe/test-key", ""},
	} {
		got, err := LogSecrets(t.TempDir(), gateInfo(t, map[string]string{"TOK": tc.ref}))
		if !errors.Is(err, ErrCheckSecrets) || got != nil {
			t.Errorf("%s: %v %v", name, got, err)
			continue
		}
		if !strings.HasPrefix(err.Error(), ErrCheckSecrets.Error()) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: gate text %q lacks %q", name, err, tc.want)
		}
		if strings.Contains(err.Error(), "acme-locked") || strings.Contains(err.Error(), "SF_TEST_GATE") {
			t.Errorf("%s: gate text names the reference: %q", name, err)
		}
	}
}

// A value remembered for another reference is not this reference's value
// (the map was changed since): the gate shows again.
func TestLogSecretsCacheIsKeyedByReference(t *testing.T) {
	dir := t.TempDir()
	CacheSecrets(dir, SecretValues{"TOK": {Ref: "op://Dev/old/key", Value: "old-value-123456"}}, SecretsGiven(dir))
	if _, err := LogSecrets(dir, gateInfo(t, map[string]string{"TOK": "op://Dev/new/key"})); !errors.Is(err, ErrCheckSecrets) {
		t.Fatalf("a stale value must not count: %v", err)
	}
	got, err := LogSecrets(dir, gateInfo(t, map[string]string{"TOK": "op://Dev/old/key"}))
	if err != nil || len(got) != 1 || got[0].Value != "old-value-123456" {
		t.Fatalf("same reference: %v %v", got, err)
	}
	// the new reference gives its own value, and what ran before can still have the others
	CacheSecrets(dir, SecretValues{"TOK": {Ref: "env:SF_TEST_GATE_OLD", Value: "stale-env-value-9"}}, SecretsGiven(dir))
	t.Setenv("SF_TEST_GATE_NEW", "fresh-env-value-9")
	got, err = LogSecrets(dir, gateInfo(t, map[string]string{"TOK": "env:SF_TEST_GATE_NEW"}))
	if s := fmt.Sprint(got); err != nil || s != "[{TOK fresh-env-value-9} {TOK old-value-123456} {TOK stale-env-value-9}]" {
		t.Fatalf("remapped env: %s %v", s, err)
	}
	if v, _ := CachedSecrets(dir); len(v) != 1 || v["TOK"].Value != "fresh-env-value-9" {
		t.Errorf("a run takes the new one: %v", v)
	}
}

// The value of a reference changes, and another process starts the environment: what
// was read before the start can be the old one.
func TestLogSecretsAfterAStartFromATerminal(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	npmrc := filepath.Join(t.TempDir(), "npmrc")
	token := func(v string) {
		t.Helper()
		if err := os.WriteFile(npmrc, []byte("//npm.pkg.github.com/:_authToken="+v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	token("first-token-123")
	dir := t.TempDir()
	const op = "op://Dev/acme/key"
	info := &state.Manifest{Root: t.TempDir(), Secrets: map[string]string{"tok": "npmrc:" + npmrc + "#npm.pkg.github.com"}}
	now := time.Now()
	cacheClock(t, &now)
	masks := func() string {
		t.Helper()
		got, err := LogSecrets(dir, info)
		if err != nil {
			return strings.ReplaceAll(err.Error(), "\n", " / ")
		}
		return fmt.Sprint(got)
	}
	// startElsewhere is what another process leaves: its time, and nothing in our memory
	startElsewhere := func() {
		t.Helper()
		now = now.Add(time.Second)
		if err := state.WritePrivate(filepath.Join(dir, SecretsGivenFile), now.UTC()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	if got := masks(); got != "[{tok first-token-123}]" {
		t.Fatal(got)
	}
	token("second-token-123")
	if got := masks(); got != "[{tok first-token-123}]" {
		t.Errorf("nothing started, so nothing has the new one: %s", got)
	}
	startElsewhere()
	if got := masks(); got != "[{tok first-token-123} {tok second-token-123}]" {
		t.Errorf("after a start: %s", got)
	}
	// one that needs a prompt waits for a check
	info.Secrets["key"] = op
	CacheSecrets(dir, SecretValues{"key": {Ref: op, Value: "first-op-value"}, "tok": {Ref: info.Secrets["tok"], Value: "second-token-123"}}, SecretsGiven(dir))
	if got := masks(); got != "[{key first-op-value} {tok first-token-123} {tok second-token-123}]" {
		t.Error(got)
	}
	startElsewhere()
	if got := masks(); got != "Check secrets to view logs / The environment started from a terminal after the last check, and a value can be a new one." {
		t.Error(got)
	}
	CacheSecrets(dir, SecretValues{"key": {Ref: op, Value: "second-op-value"}, "tok": {Ref: info.Secrets["tok"], Value: "second-token-123"}}, SecretsGiven(dir))
	if got := masks(); got != "[{key first-op-value} {key second-op-value} {tok first-token-123} {tok second-token-123}]" {
		t.Errorf("after the check: %s", got)
	}
	// its own start knows what it gave
	now = now.Add(time.Second)
	if err := noteSecretsGiven(dir, SecretValues{"key": {Ref: op, Value: "third-op-value"}, "tok": {Ref: info.Secrets["tok"], Value: "third-token-123"}}); err != nil {
		t.Fatal(err)
	}
	if got := masks(); !strings.Contains(got, "{key third-op-value}") || !strings.Contains(got, "{tok third-token-123}") || !strings.Contains(got, "{key first-op-value}") {
		t.Errorf("after its own start: %s", got)
	}
	b, err := os.ReadFile(filepath.Join(dir, SecretsGivenFile))
	if err != nil || strings.Contains(string(b), "third") || len(b) > 40 {
		t.Errorf("the file has the time only: %s %v", b, err)
	}
	// a file that nobody can read says nothing of the last start
	file := filepath.Join(dir, SecretsGivenFile)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	delete(info.Secrets, "key")
	if got := masks(); got != "Check secrets to view logs / The environment starts just now. Check again in a moment." {
		t.Errorf("a file that cannot be read: %s", got)
	}
	info.Secrets["key"] = op
	if err := state.WritePrivate(file, now.UTC()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(SecretCacheTTL + time.Minute)
	CacheSecrets(dir, SecretValues{"key": {Ref: op, Value: "last-op-value"}}, SecretsGiven(dir))
	if got := masks(); got != "[{key last-op-value} {tok second-token-123}]" {
		t.Errorf("the old ones go after %v: %s", SecretCacheTTL, got)
	}
}

func TestLogSecretsNeedTheOverrides(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.EnvOverridesFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LogSecrets(dir, gateInfo(t, nil)); err == nil {
		t.Errorf("nobody knows what to mask: %v", got)
	}
}

// An apply takes the value that a reference has now. A remembered one counts where the
// store would ask the person, or where the dashboard cannot see the value.
func TestApplyTakesTheValueOfNow(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	npmrc := filepath.Join(t.TempDir(), "npmrc")
	if err := os.WriteFile(npmrc, []byte("//npm.pkg.github.com/:_authToken=new-token-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, tools := t.TempDir(), t.TempDir()
	tools, _ = filepath.EvalSymlinks(tools)
	old := *secretstore.Default
	secretstore.Default.OpPaths = []string{testsupport.FakeExe(t, filepath.Join(tools, "op"), "#!/bin/sh\necho asked-the-person\n")}
	t.Cleanup(func() { *secretstore.Default = old })
	os.Unsetenv("SF_TEST_APPLY_ENV")
	refs := map[string]string{"npm": "npmrc:" + npmrc + "#npm.pkg.github.com", "env": "env:SF_TEST_APPLY_ENV", "op": "op://Dev/acme/key"}
	values := SecretValues{}
	for name, ref := range refs {
		values[name] = SecretValue{Ref: ref, Value: "remembered-" + name}
	}
	CacheSecrets(dir, values, SecretsGiven(dir))
	got, err := applySecrets(dir, &state.Manifest{Root: t.TempDir(), Secrets: refs})
	if err != nil || got["npm"].Value != "new-token-123" || got["env"].Value != "remembered-env" || got["op"].Value != "remembered-op" {
		t.Errorf("%v %v", got, err)
	}
}

// A check takes as long as a person needs for a prompt. A start meanwhile can have
// found another value, whatever the clock says about the two.
func TestAStartDuringACheck(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("shell script tool")
	}
	dir, tools := t.TempDir(), t.TempDir()
	tools, _ = filepath.EvalSymlinks(tools)
	old := *secretstore.Default
	secretstore.Default.OpPaths = []string{testsupport.FakeExe(t, filepath.Join(tools, "op"), "#!/bin/sh\ncd '"+tools+"' || exit 1\ncat value\n[ ! -f start ] || cp start given\n")} // a store gets no variables of ours
	t.Cleanup(func() { *secretstore.Default = old })
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// the store answers with the first value, and the start writes its file before the answer is there
	put(filepath.Join(tools, "value"), "first-op-value")
	put(filepath.Join(tools, "start"), `"2001-01-01T00:00:00Z"`) // the clock went back meanwhile
	if err := os.Symlink(filepath.Join(dir, SecretsGivenFile), filepath.Join(tools, "given")); err != nil {
		t.Fatal(err)
	}
	info := &state.Manifest{Root: t.TempDir(), Secrets: map[string]string{"key": "op://Dev/acme/key"}}
	check := func() string {
		t.Helper()
		if _, err := CheckSecrets(dir, info); err != nil {
			t.Fatal(err)
		}
		got, err := LogSecrets(dir, info)
		if err != nil {
			return strings.ReplaceAll(err.Error(), "\n", " / ")
		}
		return fmt.Sprint(got)
	}
	if got := check(); got != "Check secrets to view logs / The environment started from a terminal after the last check, and a value can be a new one." {
		t.Errorf("a start during the check: %s", got)
	}
	os.Remove(filepath.Join(tools, "start"))
	put(filepath.Join(tools, "value"), "second-op-value")
	if got := check(); got != "[{key first-op-value} {key second-op-value}]" {
		t.Errorf("the next check: %s", got)
	}
}

// The same for a value that the dashboard reads itself, for the logs.
func TestAStartWhileTheLogsReadAValue(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("shell script tool")
	}
	dir, tools := t.TempDir(), t.TempDir()
	// a keychain whose value changes, with a start each time, until "starts" is empty
	tool := testsupport.FakeExe(t, filepath.Join(tools, "security"), "#!/bin/sh\ncd '"+tools+"' || exit 1\n"+`n=$(wc -l < reads | tr -d ' ')
echo read >> reads
echo "value-number-$n"
[ "$n" -ge "$(cat starts)" ] || echo "\"start $n\"" > `+"'"+filepath.Join(dir, SecretsGivenFile)+"'\n")
	old := *secretstore.Default
	secretstore.Default.GOOS, secretstore.Default.Security = "darwin", tool
	t.Cleanup(func() { *secretstore.Default = old })
	info := &state.Manifest{Root: t.TempDir(), Secrets: map[string]string{"key": "keychain:acme-key"}}
	for _, c := range []struct{ starts, want string }{
		{"2", "[{key value-number-0} {key value-number-1} {key value-number-2}]"},
		{"99", "Check secrets to view logs / The environment starts just now. Check again in a moment."},
	} {
		for name, text := range map[string]string{"reads": "", "starts": c.starts} {
			if err := os.WriteFile(filepath.Join(tools, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		os.Remove(filepath.Join(dir, SecretsGivenFile))
		withCache(dir, func(c *cachedValues, _ time.Time) { clear(c.now); c.old = nil })
		got, err := LogSecrets(dir, info)
		text := fmt.Sprint(got)
		if err != nil {
			text = strings.ReplaceAll(err.Error(), "\n", " / ")
		}
		if text != c.want {
			t.Errorf("%s starts: %s", c.starts, text)
		}
	}
}
