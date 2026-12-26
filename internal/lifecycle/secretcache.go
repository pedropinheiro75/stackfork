package lifecycle

import (
	"cmp"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/redact"
	"github.com/pedropinheiro75/stackfork/internal/secretstore"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// SecretCacheTTL is how long the dashboard keeps the values of its last run
// or check, for redaction only (design D11).
const SecretCacheTTL = 8 * time.Hour

// ErrCheckSecrets is what the log view says when it cannot redact without a
// prompt: the person starts a check and the prompt comes on their click.
var ErrCheckSecrets = errors.New("Check secrets to view logs")

var secretCache = struct {
	sync.Mutex
	m   map[string]*cachedValues
	now func() time.Time
}{m: map[string]*cachedValues{}, now: time.Now}

// cachedValues are the values of one instance.
type cachedValues struct {
	now map[string]cachedValue
	// old are the ones that another value took the place of. What started before that
	// can still have them, and so can its log.
	old []cachedValue
}

type cachedValue struct {
	SecretValue
	name  string
	at    time.Time // when it was read, and for an old one when the other came
	given string    // the start before it was read, see SecretsGiven
}

// put remembers one value.
func (c *cachedValues) put(name string, v SecretValue, at time.Time, given string) {
	c.drop(name, at)
	c.now[name] = cachedValue{v, name, at, given}
	c.old = slices.DeleteFunc(c.old, func(o cachedValue) bool { return o.name == name && o.Value == v.Value })
}

// drop makes the value of a name an old one.
func (c *cachedValues) drop(name string, at time.Time) {
	if was, ok := c.now[name]; ok && was.Value != "" {
		delete(c.now, name)
		was.at = at
		c.old = append(c.old, was)
	}
}

// withCache gives fn what is remembered of an instance and is younger than
// SecretCacheTTL.
func withCache(instanceDir string, fn func(c *cachedValues, now time.Time)) {
	secretCache.Lock()
	defer secretCache.Unlock()
	key, now := cacheKey(instanceDir), secretCache.now()
	c := secretCache.m[key]
	if c == nil {
		c = &cachedValues{now: map[string]cachedValue{}}
		secretCache.m[key] = c
	}
	gone := func(v cachedValue) bool { return now.Sub(v.at) > SecretCacheTTL }
	maps.DeleteFunc(c.now, func(_ string, v cachedValue) bool { return gone(v) })
	c.old = slices.DeleteFunc(c.old, gone)
	fn(c, now)
}

// CacheSecrets remembers the values of an instance, in memory only. given is what
// SecretsGiven said before somebody read them.
func CacheSecrets(instanceDir string, v SecretValues, given string) {
	withCache(instanceDir, func(c *cachedValues, now time.Time) {
		for _, name := range slices.Collect(maps.Keys(c.now)) {
			c.drop(name, now)
		}
		for name, value := range v {
			c.put(name, value, now, given)
		}
	})
}

// CachedSecrets returns the remembered values of an instance, if they are
// younger than SecretCacheTTL.
func CachedSecrets(instanceDir string) (SecretValues, bool) {
	out := SecretValues{}
	withCache(instanceDir, func(c *cachedValues, _ time.Time) {
		for name, v := range c.now {
			out[name] = v.SecretValue
		}
	})
	return out, len(out) > 0
}

// SecretsGivenFile says which start gave the containers of an instance values of
// secrets last, by its time. This process can have started it, or another one. It says
// nothing of the values: stackfork stores no copy and no hash of one (SECURITY.md).
const SecretsGivenFile = "secrets-given.json"

// noteSecretsGiven comes before the containers get the values, so nobody reads a log
// that has them without knowing that they can be new. The caller holds the instance
// lock.
func noteSecretsGiven(instanceDir string, v SecretValues) error {
	if err := state.WritePrivate(filepath.Join(instanceDir, SecretsGivenFile), time.Now().UTC()); err != nil {
		return err
	}
	CacheSecrets(instanceDir, v, SecretsGiven(instanceDir))
	return nil
}

// SecretsGiven names that start, and is empty before the first one. A value counts for
// what runs now when this is still the same as before it was read: a start in between
// can have found another one. No clock decides that. Each answer is another one while
// nobody can read the file.
func SecretsGiven(instanceDir string) string {
	b, err := os.ReadFile(filepath.Join(instanceDir, SecretsGivenFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ""
	case err != nil || len(b) == 0:
		return "unknown at " + time.Now().String()
	}
	return string(b)
}

// CheckSecrets resolves every effective reference of an instance (this may
// prompt, e.g. 1Password) and remembers the values for redaction. The values
// are returned only so a caller can redact with them.
func CheckSecrets(instanceDir string, info *state.Manifest) (SecretValues, error) {
	values, _, err := CheckSecretsStatus(instanceDir, info)
	return values, err
}

// CheckSecretsStatus is CheckSecrets that also returns the status of each
// reference it read, keyed by reference, so a page can show the outcome
// without resolving anything twice.
func CheckSecretsStatus(instanceDir string, info *state.Manifest) (SecretValues, map[string]RefStatus, error) {
	mapped, err := MappedSecrets(info.Root)
	if err != nil {
		return nil, nil, err
	}
	given := SecretsGiven(instanceDir)
	refs, _, _ := InstanceSecrets(info, mapped)
	values := SecretValues{}
	status := map[string]RefStatus{}
	for name, ref := range refs {
		v, st, serr := compose.CheckSecret(ref)
		if v != "" {
			values[name] = SecretValue{Ref: ref, Value: v}
		}
		rs := RefStatus{Status: st}
		if serr != nil && st != secretstore.Resolves {
			rs.Detail = firstLineOf(serr.Error())
		}
		status[ref] = rs
	}
	CacheSecrets(instanceDir, values, given)
	return values, status, nil
}

// gateError is ErrCheckSecrets with a sentence per reason, for the page.
type gateError struct{ detail []string }

func (e gateError) Error() string {
	return strings.Join(append([]string{ErrCheckSecrets.Error()}, e.detail...), "\n")
}

func (e gateError) Is(target error) bool { return target == ErrCheckSecrets }

// LogSecrets are the values the dashboard redacts a log with, obtained
// without a prompt: the remembered values of the same reference, plus
// references that resolve without one. Any reference that yields no value
// and has none remembered (an op:// that needs a prompt, an env: or npmrc:
// ${VAR} the dashboard cannot see, a locked or missing keychain item)
// returns ErrCheckSecrets: showing the log unredacted could show the value
// (design D11, review I4).
//
// A value that was read before the last start counts for what ran then only: the
// start can have found another one. The values that were remembered before are in the
// answer too, for what still has them.
func LogSecrets(instanceDir string, info *state.Manifest) ([]redact.Secret, error) {
	mapped, err := MappedSecrets(info.Root)
	if err != nil {
		return nil, err
	}
	if _, err := state.ReadEnvOverrides(instanceDir); err != nil {
		return nil, err // EnvOverrideSecrets would say that there are none
	}
	refs, _, _ := InstanceSecrets(info, mapped)
	for range 3 {
		given := SecretsGiven(instanceDir)
		if err := readSecrets(instanceDir, refs, given); err != nil {
			return nil, err
		}
		if SecretsGiven(instanceDir) == given { // no start came in between
			return append(rememberedSecrets(instanceDir), EnvOverrideSecrets(instanceDir)...), nil
		}
	}
	return nil, gateError{[]string{"The environment starts just now. Check again in a moment."}}
}

// readSecrets reads the references that have no value since the start given, as far as
// that asks nobody, and remembers what it finds.
func readSecrets(instanceDir string, refs map[string]string, given string) error {
	known := map[string]cachedValue{}
	withCache(instanceDir, func(c *cachedValues, _ time.Time) { maps.Copy(known, c.now) })
	var env, keychain, started bool
	gated := false
	for name, ref := range refs {
		c, ok := known[name]
		ok = ok && c.Ref == ref // a value of another reference is not this one's
		if ok && c.given == given {
			continue
		}
		if !strings.HasPrefix(ref, "op://") {
			if v, _, _ := compose.CheckSecret(ref); v != "" {
				withCache(instanceDir, func(c *cachedValues, now time.Time) { c.put(name, SecretValue{Ref: ref, Value: v}, now, given) })
				continue
			}
		}
		gated = true
		switch {
		case strings.HasPrefix(ref, "env:"), strings.HasPrefix(ref, "npmrc:"):
			env = true
		case strings.HasPrefix(ref, "keychain:"):
			keychain = true
		case ok:
			started = true
		}
	}
	if !gated {
		return nil
	}
	var e gateError
	if started {
		e.detail = append(e.detail, "The environment started from a terminal after the last check, and a value can be a new one.")
	}
	if env {
		e.detail = append(e.detail, "Some secrets come from your shell environment, which the dashboard does not see. Start the environment from this page, or move each value to the keychain (stackfork secret set ITEM, then stackfork secret map REPO NAME=keychain:ITEM).")
	}
	if keychain {
		e.detail = append(e.detail, "Unlock the keychain, or store the missing item, then check again.")
	}
	return e
}

// rememberedSecrets are the values of now and the old ones, in a fixed order.
func rememberedSecrets(instanceDir string) (out []redact.Secret) {
	withCache(instanceDir, func(c *cachedValues, _ time.Time) {
		for _, v := range slices.AppendSeq(slices.Clone(c.old), maps.Values(c.now)) {
			out = append(out, redact.Secret{Name: v.name, Value: v.Value})
		}
	})
	slices.SortFunc(out, func(a, b redact.Secret) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Value, b.Value))
	})
	return out
}

// OutputSecrets are the values `run` and `exec` redact their output with,
// best effort (review I2): what the caller resolved, else what the dashboard
// remembered for the same reference, else what resolves without a prompt
// (env:, npmrc:, keychain:). An op:// value nobody resolved is not known and
// not redacted: SECURITY.md states it.
func OutputSecrets(instanceDir string, info *state.Manifest, resolved SecretValues) []redact.Secret {
	mapped, _ := MappedSecrets(info.Root)
	refs, _, _ := InstanceSecrets(info, mapped)
	cached, _ := CachedSecrets(instanceDir)
	values := SecretValues{}
	for name, ref := range refs {
		switch {
		case resolved[name].Ref == ref && resolved[name].Value != "":
			values[name] = resolved[name]
		case cached[name].Ref == ref && cached[name].Value != "":
			values[name] = cached[name]
		case !strings.HasPrefix(ref, "op://"):
			if v, _, _ := compose.CheckSecret(ref); v != "" {
				values[name] = SecretValue{Ref: ref, Value: v}
			}
		}
	}
	return append(values.Redactions(), EnvOverrideSecrets(instanceDir)...)
}

// cacheKey names an instance directory however the state dir was spelled.
func cacheKey(dir string) string {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return filepath.Clean(dir)
}
