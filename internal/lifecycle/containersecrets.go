package lifecycle

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/redact"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// ContainerValues are what the containers of an instance were made with.
type ContainerValues struct {
	// Secrets are the values of secrets in their environment that nobody remembers.
	Secrets []redact.Secret
	// Unknown are the services with a variable that has a secret in it, where nobody can
	// say any more what is the secret and what is around it, and the names of the secrets.
	Unknown map[string][]string
}

// ContainerSecrets are the values of secrets in the environment that the containers of
// an instance were made with. A container keeps them, and its log can have them, also
// after a reference or an override has another value: a restart does not change them. It
// asks Docker each time and stores nothing. known are the values that somebody
// remembers. A value that the project itself writes in its Compose file is no secret
// here, as everywhere else.
func ContainerSecrets(ctx context.Context, project, instanceDir string, info *state.Manifest, known []redact.Secret) (ContainerValues, error) {
	out := ContainerValues{Unknown: map[string][]string{}}
	ids, err := askDocker(ctx, "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project="+project)
	if err != nil || len(ids) == 0 {
		return out, err
	}
	answer, err := askDocker(ctx, append([]string{"container", "inspect", "--format",
		`{"service":{{json (index .Config.Labels "com.docker.compose.service")}},"env":{{json .Config.Env}}}`}, ids...)...)
	if err != nil {
		return out, err
	}
	var services map[string]any
	if b, err := os.ReadFile(filepath.Join(instanceDir, "compose.json")); err == nil {
		if parsed, err := compose.DecodeJSON(b); err == nil {
			top, _ := parsed.(map[string]any)
			services, _ = top["services"].(map[string]any)
		}
	}
	vault, values := vaultNames(info), map[string][]string{}
	for _, s := range known {
		for _, name := range compose.SecretEnvAliases(s.Name) {
			values[name] = append(values[name], s.Value)
		}
	}
	for _, line := range answer {
		var c struct {
			Service string
			Env     []string
		}
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			return out, err
		}
		cfg, _ := services[c.Service].(map[string]any)
		of := projectEnv(cfg, info.Root, vault)
		for _, pair := range c.Env {
			name, value, _ := strings.Cut(pair, "=")
			t := templateOf(of[name].value, vault)
			switch {
			case value == "":
			case len(t.names) > 0:
				if t.has(value, values) {
					continue
				}
				found, ok := t.secrets(value)
				out.Secrets = append(out.Secrets, found...)
				if !ok {
					out.Unknown[c.Service] = slices.Compact(slices.Sorted(slices.Values(append(out.Unknown[c.Service], t.names...))))
				}
			case of[name].vault, SecretLikeEnvName(info, name) && value != unescaped(of[name].value):
				out.Secrets = append(out.Secrets, redact.Secret{Name: c.Service + "/" + name, Value: value})
			}
		}
	}
	return out, nil
}

// askDocker gives the lines of an answer. A container that went away since docker named
// it has no log any more, and docker still tells of the others.
func askDocker(ctx context.Context, args ...string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil {
		text := strings.TrimSpace(said.String())
		if text == "" {
			return nil, err
		}
		for line := range strings.Lines(text) {
			if !strings.Contains(line, "No such container") {
				return nil, errors.New(firstLine(text))
			}
		}
	}
	return strings.FieldsFunc(out.String(), func(r rune) bool { return r == '\n' || r == '\r' }), nil
}

// envTemplate is a value of the project with secrets in it, such as
// postgres://app:${DB_PASSWORD}@db: before[i] is the text before the secret names[i].
type envTemplate struct {
	before, names []string
	end           string
}

func templateOf(value string, vault map[string]bool) (t envTemplate) {
	at := 0
	for _, m := range varRef.FindAllStringSubmatchIndex(value, -1) {
		if name := value[m[2]:m[3]]; vault[name] {
			t.before, t.names, at = append(t.before, unescaped(value[at:m[0]])), append(t.names, name), m[1]
		}
	}
	t.end = unescaped(value[at:])
	return t
}

// has says that known values give exactly this value: nothing in it is news.
func (t envTemplate) has(value string, known map[string][]string) bool {
	if len(t.names) == 0 {
		return value == t.end
	}
	rest, ok := strings.CutPrefix(value, t.before[0])
	return ok && slices.ContainsFunc(known[t.names[0]], func(v string) bool {
		rest, ok := strings.CutPrefix(rest, v)
		return ok && envTemplate{t.before[1:], t.names[1:], t.end}.has(rest, known)
	})
}

// maxParts bounds the ways to cut a value that secrets reads.
const maxParts = 200

// secrets are what a value can have in the places of its secrets. A text between two of
// them can be a part of one too, so every way to cut the value counts, the right one
// among them. It is false when there are too many ways, or none: the project changed
// since the container was made.
func (t envTemplate) secrets(value string) ([]redact.Secret, bool) {
	rest, starts := strings.CutPrefix(value, t.before[0])
	rest, ends := strings.CutSuffix(rest, t.end)
	if !starts || !ends {
		return nil, false
	}
	found, tries := map[redact.Secret]bool{}, 0
	var cut func(text string, i int) bool
	cut = func(text string, i int) bool {
		if i == len(t.names)-1 {
			found[redact.Secret{Name: t.names[i], Value: text}] = true
			return true
		}
		between, ok := t.before[i+1], false
		for at := 0; between != "" && tries <= maxParts; at++ {
			next := strings.Index(text[at:], between)
			if next < 0 {
				break
			}
			at += next
			if tries++; cut(text[at+len(between):], i+1) {
				found[redact.Secret{Name: t.names[i], Value: text[:at]}] = true
				ok = true
			}
		}
		return ok
	}
	ok := cut(rest, 0) && tries <= maxParts
	out := slices.Collect(maps.Keys(found))
	slices.SortFunc(out, func(a, b redact.Secret) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Value, b.Value))
	})
	return out, ok
}

// unescaped is a value of the snapshot as a container gets it.
func unescaped(v string) string { return strings.ReplaceAll(v, "$$", "$") }
