package inventory

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/redact"
)

// builtFrom is the image that a built service runs on: the FROM of the stage that Compose
// builds, followed through the stages before it. The image itself has a name that stackfork
// gave it (isolate.go), which says nothing to a person and has no logo. It is "" where this
// is not sure, and then the row has the name of the image.
func builtFrom(root string, raw map[string]interface{}) string {
	build, ok := raw["build"].(map[string]interface{})
	if !ok {
		return ""
	}
	text, _ := build["dockerfile_inline"].(string)
	if text == "" {
		text = readDockerfile(root, build)
	}
	args, _ := build["args"].(map[string]interface{})
	target, _ := build["target"].(string)
	return baseImage(text, target, args)
}

// readDockerfile reads nothing outside of the checkout, also through a link: another folder
// is not about this branch. Every look at the environments comes here, so it also reads
// nothing that never ends, such as a pipe.
func readDockerfile(root string, build map[string]interface{}) string {
	context, _ := build["context"].(string)
	file, _ := build["dockerfile"].(string)
	file = cmp.Or(file, "Dockerfile")
	for _, from := range []string{context, root} {
		if !filepath.IsAbs(file) {
			file = filepath.Join(from, file)
		}
	}
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return ""
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer dir.Close()
	if info, err := dir.Stat(rel); err != nil || !info.Mode().IsRegular() || info.Size() > 1<<18 {
		return ""
	}
	data, _ := dir.ReadFile(rel) //nolint:errcheck // a file that nobody can read says nothing
	return string(data)
}

var (
	dockerArg    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	dockerEscape = regexp.MustCompile(`(?mi)^\s*#\s*escape\s*=`)
	dockerWord   = regexp.MustCompile(`(?:\\.|[^\s"'\\]|"(?:[^"\\]|\\.)*"|'[^']*')+`)
	dockerText   = regexp.MustCompile(`^\d*<<(-?)([^<]+)$`) // a word that opens a text, up to a line with its name
	dockerQuotes = strings.NewReplacer(`"`, "", `'`, "")
	dockerImage  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]*$`)
)

// baseImage follows the FROM lines of a Dockerfile to the image of one stage: target, or the
// last one. A FROM sees only the arguments from before the first FROM. What this does not know
// for sure makes a stage unknown, which is "". So does an argument with the name of a secret.
func baseImage(text, target string, given map[string]interface{}) string {
	if dockerEscape.MatchString(text) {
		return ""
	}
	args, stages := map[string]string{}, map[string]string{}
	expand := func(s string) string { // with a NUL for what this does not know: no image has one
		return os.Expand(s, func(ref string) string {
			name, other, hasOther := strings.Cut(ref, ":-")
			value, known := args[name]
			switch {
			case !dockerArg.MatchString(name), redact.SecretLikeName(name), strings.ContainsAny(other, "${"), !known && !hasOther:
				return "\x00"
			case value == "":
				return other
			}
			return value
		})
	}
	base, begun := "", false
	said := ""          // of an instruction that goes on in the next line
	type under struct { // a text that an instruction has under it (a heredoc)
		tabs bool // before its end
		end  string
	}
	var open []under
	for line := range strings.Lines(strings.TrimPrefix(text, "\ufeff") + "\n\n") {
		line = strings.TrimRight(line, "\r\n")
		if len(open) > 0 {
			if open[0].tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == open[0].end {
				open = open[1:]
			}
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		rest, more := strings.CutSuffix(strings.TrimRight(line, " \t"), `\`)
		if said += rest + " "; more {
			continue
		}
		line, said = said, ""
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch strings.ToUpper(f[0]) {
		case "RUN", "COPY", "ADD", "ONBUILD":
			if strings.Contains(line, "<<") && strings.TrimSpace(dockerWord.ReplaceAllString(line, "")) != "" {
				return "" // a quote without its other one
			}
			for _, word := range dockerWord.FindAllString(line, -1) {
				if m := dockerText.FindStringSubmatch(word); m != nil {
					open = append(open, under{m[1] != "", dockerQuotes.Replace(m[2])})
				}
			}
		case "ARG":
			if begun {
				continue
			}
			for _, word := range f[1:] {
				name, value, has := strings.Cut(word, "=")
				if v, ok := given[name].(string); ok {
					args[name] = v
				} else if has {
					args[name] = expand(strings.Trim(value, `"'`))
				}
			}
		case "FROM":
			begun, base = true, ""
			f = slices.DeleteFunc(f[1:], func(w string) bool { return strings.HasPrefix(w, "--") }) // --platform
			if len(f) == 0 {
				continue
			}
			base = expand(f[0])
			if from, ok := stages[strings.ToLower(base)]; ok {
				base = from
			}
			if len(f) > 2 && strings.EqualFold(f[1], "AS") {
				stages[strings.ToLower(f[2])] = base
				if strings.EqualFold(f[2], target) {
					return bareImage(base)
				}
			}
		}
	}
	if target != "" || len(open) > 0 {
		return ""
	}
	return bareImage(base)
}

// bareImage is the reference of an image without its digest, or "" for any other text.
func bareImage(ref string) string {
	if ref, _, _ = strings.Cut(ref, "@sha256:"); !dockerImage.MatchString(ref) {
		return ""
	}
	return ref
}
