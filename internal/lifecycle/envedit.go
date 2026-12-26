package lifecycle

import (
	"bufio"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// EnvChange is what to set and what to remove in one service.
type EnvChange struct {
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
}

// SecretNameError refuses a variable whose name looks like a secret.
type SecretNameError struct{ Name string }

func (e SecretNameError) Error() string {
	return e.Name + " looks like a secret; store it with stackfork secret and let the service read the reference"
}

// SetEnvOverrides is ChangeEnvOverrides for one service.
func SetEnvOverrides(instanceDir, service string, set map[string]string, unset []string, allowSecret bool) error {
	return ChangeEnvOverrides(instanceDir, map[string]EnvChange{service: {Set: set, Unset: unset}}, allowSecret)
}

// ChangeEnvOverrides stores and removes overrides, by service, in one write under
// the instance lock (add-env-overrides D1, D5, D9). A service must be a Compose
// service of the snapshot or a host app of the instance; one that is gone can only
// lose its overrides. A secret-like name is refused unless allowSecret (people
// only). Nothing is written when any part is refused. It applies nothing: see
// ApplyEnv.
func ChangeEnvOverrides(instanceDir string, changes map[string]EnvChange, allowSecret bool) error {
	lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	m, err := state.ReadManifest(filepath.Join(instanceDir, "manifest.json"))
	if err != nil {
		return err
	}
	containers, hosts := EnvTargets(instanceDir, m)
	valid := slices.Sorted(slices.Values(slices.Concat(containers, hosts)))
	unknown := func(service string) error {
		return fmt.Errorf("unknown service %q; valid names: %s", service, strings.Join(valid, ", "))
	}
	services := slices.Sorted(maps.Keys(changes))
	names := func(service string) []string { return slices.Sorted(maps.Keys(changes[service].Set)) }
	for _, service := range services {
		if len(changes[service].Set) == 0 {
			continue
		}
		if !slices.Contains(valid, service) {
			return unknown(service)
		}
		vault := vaultInterpolated(instanceDir, m, service)
		for _, n := range names(service) {
			if err := state.ValidEnvName(n); err != nil {
				return err
			}
			if !allowSecret && SecretLikeEnvName(m, n) {
				return SecretNameError{n}
			}
			if vault[n] {
				return fmt.Errorf("%s gets its value from a secret of this instance; change that secret under Settings → Secrets (stackfork secret map)", n)
			}
		}
	}
	o, err := state.ReadEnvOverrides(instanceDir)
	if err != nil {
		return err
	}
	for _, service := range services {
		if _, has := o.Services[service]; !has && !slices.Contains(valid, service) {
			return unknown(service)
		}
		for _, n := range changes[service].Unset {
			if err := state.ValidEnvName(n); err != nil {
				return err
			}
			if !o.Unset(service, n) {
				return fmt.Errorf("no override %s on %s", n, service)
			}
		}
		for _, n := range names(service) {
			if err := o.Set(service, n, changes[service].Set[n]); err != nil {
				return err
			}
		}
	}
	return writeEnvOverrides(instanceDir, m, o)
}

// writeEnvOverrides stores a change of the overrides. A secret-like value that it
// takes from a local app stays in the app and in its log until it starts again, and
// afterwards nobody knows it: the name says that the log cannot be masked
// (ReplacedSecrets). A container says itself what it has (ContainerSecrets).
func writeEnvOverrides(instanceDir string, m *state.Manifest, o *state.EnvOverrides) error {
	was, err := state.ReadEnvOverrides(instanceDir)
	if err != nil {
		return err
	}
	if m != nil {
		for app := range m.HostProcs {
			for n, v := range was.Services[app] {
				if v == "" || o.Services[app][n] == v || !SecretLikeEnvName(m, n) || slices.Contains(o.Replaced[app], n) {
					continue
				}
				if o.Replaced == nil {
					o.Replaced = map[string][]string{}
				}
				o.Replaced[app] = append(o.Replaced[app], n)
				slices.Sort(o.Replaced[app])
			}
		}
	}
	return o.Write(instanceDir)
}

// ReplacedSecrets are the variables of a local app whose old value the app and its
// log can still have.
func ReplacedSecrets(instanceDir, app string) ([]string, error) {
	o, err := state.ReadEnvOverrides(instanceDir)
	if err != nil {
		return nil, err
	}
	return o.Replaced[app], nil
}

// HostLogStarts forgets them: the app starts, and its log with it.
func HostLogStarts(instanceDir, app string) error {
	lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	o, err := state.ReadEnvOverrides(instanceDir)
	if err != nil || len(o.Replaced[app]) == 0 {
		return err
	}
	delete(o.Replaced, app)
	return o.Write(instanceDir)
}

// vaultInterpolated are the names of a container service whose snapshot value
// interpolates a secret of the instance (`${NPM_TOKEN}`): an override would
// hide the reference, so they are not overridable.
func vaultInterpolated(instanceDir string, m *state.Manifest, service string) map[string]bool {
	b, err := os.ReadFile(filepath.Join(instanceDir, "compose.json"))
	if err != nil || m == nil {
		return nil
	}
	parsed, err := compose.DecodeJSON(b)
	if err != nil {
		return nil
	}
	top, _ := parsed.(map[string]any)
	svcs, _ := top["services"].(map[string]any)
	cfg, ok := svcs[service].(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]bool{}
	for k, v := range projectEnv(cfg, m.Root, vaultNames(m)) {
		if v.vault && v.origin == "project" {
			out[k] = true
		}
	}
	return out
}

// vaultNames are the names that the secrets of an instance are set under.
func vaultNames(m *state.Manifest) map[string]bool {
	out := map[string]bool{}
	if m != nil {
		for n := range m.ResolvedSecrets() {
			for _, a := range compose.SecretEnvAliases(n) {
				out[a] = true
			}
		}
	}
	return out
}

// ClearEnvOverrides removes the overrides of one service, or of every service
// when service is empty. It returns the services it touched and how many
// variables it removed.
func ClearEnvOverrides(instanceDir, service string) (touched []string, removed int, err error) {
	lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		return nil, 0, err
	}
	defer lock.Release()
	m, err := state.ReadManifest(filepath.Join(instanceDir, "manifest.json"))
	if err != nil {
		return nil, 0, err
	}
	o, err := state.ReadEnvOverrides(instanceDir)
	if err != nil {
		return nil, 0, err
	}
	for svc, vars := range o.Services {
		if service != "" && svc != service {
			continue
		}
		touched, removed = append(touched, svc), removed+len(vars)
		o.ClearService(svc)
	}
	sort.Strings(touched)
	return touched, removed, writeEnvOverrides(instanceDir, m, o)
}

// EnvVar is one variable a service receives, as the dashboard and `env
// overrides --json` show it. A secret-like name, a vault reference and a
// value of a masked override carry no value: Masked is true and Value null.
type EnvVar struct {
	Name   string  `json:"name"`
	Value  *string `json:"value"`  // the effective value; null when Masked
	Masked bool    `json:"masked"` // secret-like name or vault reference
	// Origin is where the effective value comes from: "override", "project"
	// (the snapshot's environment), "env_file" or "vault" (a secret reference).
	Origin string `json:"origin"`
	// HasDefault: the project defines this name, so removing the override
	// restores a value. Default is that value (null when masked or absent), and
	// Source is where the project has it: its Compose file, an env file, or the
	// reference of a secret.
	HasDefault bool    `json:"has_default"`
	Default    *string `json:"default"`
	Source     string  `json:"source,omitempty"`
}

// EnvService is the environment of one service for the tab Variables.
// Kind is "container" (a Compose service of the snapshot), "host" (a host app;
// only its overrides are listed) or "unknown" (overrides of a service the
// snapshot and the host apps no longer have).
type EnvService struct {
	Name string   `json:"name"`
	Kind string   `json:"kind"`
	Vars []EnvVar `json:"vars"`
	// Build: the service has a build key, so a VITE_* value applies at the next build.
	Build bool `json:"build,omitempty"`
}

var (
	urlPassword = regexp.MustCompile(`(://[^:/@\s]*:)\S*@`)
	varRef      = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)[^}]*\}`)
)

// maskURLPassword hides the password of every user:password@host in s. The
// password runs to the last @ of its word, so a password that holds a / or an
// @ is hidden whole.
func maskURLPassword(s string) string { return urlPassword.ReplaceAllString(s, "${1}****@") }

// EnvView reads the environment every service of the instance receives
// (add-env-overrides D6): the snapshot's environment, the names of its
// env_file entries and the overrides. It never reads the vault and shows no
// value of a secret-like name or a vault reference; a password inside a URL
// is replaced by ****. A service with no variables is listed with none.
func EnvView(instanceDir string) ([]EnvService, error) {
	m, err := state.ReadManifest(filepath.Join(instanceDir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	o, err := state.ReadEnvOverrides(instanceDir)
	if err != nil {
		return nil, err
	}
	containers, hosts := EnvTargets(instanceDir, m)
	var snapServices map[string]any
	if b, err := os.ReadFile(filepath.Join(instanceDir, "compose.json")); err == nil {
		if parsed, err := compose.DecodeJSON(b); err == nil {
			top, _ := parsed.(map[string]any)
			snapServices, _ = top["services"].(map[string]any)
		}
	}
	vault := vaultNames(m)
	root, file, refs := "", "Compose file", map[string]string{}
	if m != nil {
		root = m.Root
		if len(m.Files) == 1 {
			file = filepath.Base(m.Files[0])
		}
		mapped, _ := MappedSecrets(root) //nolint:errcheck // the names say enough without the references
		of, _, _ := InstanceSecrets(m, mapped)
		for name, ref := range of {
			for _, a := range compose.SecretEnvAliases(name) {
				refs[a] = ref
			}
		}
	}
	source := func(name string, p projectVar) string {
		switch {
		case p.vault:
			said := []string{"secret"}
			for _, n := range append(templateOf(p.value, vault).names, name) {
				if ref := refs[n]; ref != "" && !slices.Contains(said, ref) {
					said = append(said, ref)
				}
			}
			return strings.Join(said, ", ")
		case p.origin == "env_file":
			return filepath.Base(p.file)
		}
		return file
	}

	build := func(name, kind string, project map[string]projectVar) EnvService {
		svc := EnvService{Name: name, Kind: kind, Vars: []EnvVar{}}
		ov := o.Services[name]
		names := map[string]bool{}
		for n := range project {
			names[n] = true
		}
		for n := range ov {
			names[n] = true
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		for _, n := range sorted {
			p, hasP := project[n]
			v := EnvVar{Name: n, HasDefault: hasP}
			secretName := SecretLikeEnvName(m, n)
			pMasked := hasP && (secretName || p.vault)
			if hasP {
				v.Source = source(n, p)
			}
			if hasP && !pMasked {
				s := maskURLPassword(p.value)
				v.Default = &s
			}
			if val, ok := ov[n]; ok {
				v.Origin = "override"
				if secretName {
					v.Masked = true
				} else {
					s := maskURLPassword(val)
					v.Value = &s
				}
			} else {
				v.Origin = p.origin
				if p.vault {
					v.Origin = "vault"
				}
				v.Masked = pMasked
				if !pMasked {
					v.Value = v.Default
				}
			}
			svc.Vars = append(svc.Vars, v)
		}
		return svc
	}

	var out []EnvService
	for _, name := range containers {
		cfg, _ := snapServices[name].(map[string]any)
		svc := build(name, "container", projectEnv(cfg, root, vault))
		_, svc.Build = cfg["build"]
		out = append(out, svc)
	}
	for _, name := range hosts {
		out = append(out, build(name, "host", nil))
	}
	known := map[string]bool{}
	for _, s := range out {
		known[s.Name] = true
	}
	var unknown []string
	for svc := range o.Services {
		if !known[svc] {
			unknown = append(unknown, svc)
		}
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		out = append(out, build(name, "unknown", nil))
	}
	return out, nil
}

// projectVar is one variable the project gives a service.
type projectVar struct {
	value  string
	origin string // "project" or "env_file"
	file   string // the env file
	vault  bool   // the value is a reference to a secret of the instance
}

// projectEnv is what the snapshot gives a service: the names of its env_file
// entries, then its environment on top (Compose ranks environment higher).
func projectEnv(cfg map[string]any, root string, vault map[string]bool) map[string]projectVar {
	out := map[string]projectVar{}
	for _, f := range envFilePaths(cfg["env_file"]) {
		if !filepath.IsAbs(f) {
			f = filepath.Join(root, f)
		}
		for k, v := range readDotenv(f) {
			out[k] = projectVar{value: v, origin: "env_file", file: f}
		}
	}
	switch env := cfg["environment"].(type) {
	case map[string]any:
		for k, raw := range env {
			v, _ := raw.(string)
			out[k] = projectVar{value: v, origin: "project", vault: isVaultRef(k, v, vault)}
		}
	case []any: // KEY=VALUE list, in case a snapshot keeps the list form
		for _, raw := range env {
			if s, ok := raw.(string); ok {
				k, v, _ := strings.Cut(s, "=")
				out[k] = projectVar{value: v, origin: "project", vault: isVaultRef(k, v, vault)}
			}
		}
	}
	return out
}

// isVaultRef: the name is one a secret of the instance is set under, or the
// value interpolates one (`${NPM_TOKEN}` survives in the snapshot).
func isVaultRef(name, value string, vault map[string]bool) bool {
	if vault[name] {
		return true
	}
	for _, m := range varRef.FindAllStringSubmatch(value, -1) {
		if vault[m[1]] {
			return true
		}
	}
	return false
}

func envFilePaths(raw any) []string {
	var out []string
	switch v := raw.(type) {
	case string:
		out = append(out, v)
	case []any:
		for _, e := range v {
			switch x := e.(type) {
			case string:
				out = append(out, x)
			case map[string]any:
				if p, ok := x["path"].(string); ok {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// readDotenv reads KEY=VALUE lines of an env file the project supplied, for
// display only. A file that cannot be read gives nothing.
func readDotenv(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || state.ValidEnvName(k) != nil {
			continue
		}
		v = strings.TrimSpace(v)
		if n := len(v); n >= 2 && (v[0] == '"' || v[0] == '\'') && v[n-1] == v[0] {
			v = v[1 : n-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[k] = v
	}
	return out
}
