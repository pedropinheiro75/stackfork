package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

const (
	guestStatusPrepare = "--guest-status-prepare"
	guestStatusCheck   = "--guest-status-check"

	guestStatusCannotPrepare = "stackfork: cannot prepare the guest status trial\n"
	guestStatusMismatch      = "stackfork: checkout does not match the prepared guest status trial\n"
	guestAPIMismatch         = "stackfork: checkout does not match the prepared guest API trial\n"

	guestStatusProcess = "STACKFORK_TEST_GUEST_STATUS"
)

// Only a real process with a real stdout can show what SIGPIPE does. With
// this variable set the test binary runs as the CLI, before any test setup.
func init() {
	if os.Getenv(guestStatusProcess) == "1" {
		os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))
	}
}

func TestGuestStatusArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	refuse := func(want string, args ...string) {
		t.Helper()
		out, stderr, code := runCLI(t, args...)
		if code != 1 || out != "" || stderr != want {
			t.Errorf("unexpected result for %v: %d %q %q", args, code, out, stderr)
		}
	}
	const prepareUsage = "stackfork: usage: stackfork doctor --guest-status-prepare ROOT\n"
	for _, args := range [][]string{
		{"doctor", guestStatusPrepare},
		{"doctor", guestStatusPrepare, "."},
		{"doctor", guestStatusPrepare, dir, dir},
		{"doctor", guestStatusPrepare, dir, guestStatusPrepare},
		{"doctor", guestStatusPrepare, dir, "--free-space"},
		{"doctor", "--free-space", guestStatusPrepare, dir},
		{"doctor", guestStatusPrepare, dir, "--secret", "hidden"},
		{"doctor", guestStatusPrepare, dir, guestStatusCheck},
		{"doctor", guestStatusCheck, dir, dir, guestStatusPrepare},
		{"--root", dir, "doctor", guestStatusPrepare, dir},
		{"--state-dir", dir, "doctor", guestStatusPrepare, dir},
	} {
		refuse(prepareUsage, args...)
	}
	const checkUsage = "stackfork: usage: stackfork doctor --guest-status-check ROOT STATE_DIR\n"
	for _, args := range [][]string{
		{"doctor", guestStatusCheck},
		{"doctor", guestStatusCheck, dir},
		{"doctor", guestStatusCheck, dir, "."},
		{"doctor", guestStatusCheck, ".", dir},
		{"doctor", guestStatusCheck, dir, dir, dir},
		{"doctor", guestStatusCheck, dir, dir, guestStatusCheck},
		{"doctor", guestStatusCheck, dir, dir, "--free-space"},
		{"doctor", guestStatusCheck, dir, dir, "--secret", "hidden"},
		{"--root", dir, "doctor", guestStatusCheck, dir, dir},
		{"--state-dir", dir, "doctor", guestStatusCheck, dir, dir},
	} {
		refuse(checkUsage, args...)
	}

	// An API option keeps its own usage error, wherever it appears.
	for _, api := range []string{
		"--guest-prepare", "--guest-check", "--guest-probe", "--guest-idle",
		"--guest-recoverable", "--guest-recover", "--guest-handoff", "--guest-checkpoint",
	} {
		for _, args := range [][]string{
			{"doctor", api, dir, guestStatusPrepare},
			{"doctor", guestStatusPrepare, dir, api},
			{"doctor", api, dir, dir, guestStatusCheck},
			{"doctor", guestStatusCheck, dir, dir, api},
		} {
			out, stderr, code := runCLI(t, args...)
			if code != 1 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor "+api+" ") {
				t.Errorf("combined options %v: %d %q %q", args, code, out, stderr)
			}
		}
	}

	prepare, check := guestStatusCannotPrepare, guestStatusMismatch
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		prepare = "stackfork: the guest status trial requires an Apple silicon Mac\n"
		check = prepare
	}
	refuse(prepare, "doctor", guestStatusPrepare, dir)
	refuse(check, "doctor", guestStatusCheck, dir, dir)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("refusal wrote files: %v %v", entries, err)
	}
}

// The two samples must stay identical apart from the service, its image and
// its target. This also catches an image pin changed without the fixtures.
func TestGuestStatusSample(t *testing.T) {
	for _, name := range []string{"compose.yaml", "rendered.json"} {
		want := string(guestSample(t, "", name))
		for _, change := range [][2]string{
			{"local.invalid/api@" + guest.ApplicationPin, "local.invalid/status@" + guest.StatusPin},
			{"18080", "18081"},
			{"api", "status"},
		} {
			if strings.Count(want, change[0]) != 1 {
				t.Fatalf("expected one %q in the API %s", change[0], name)
			}
			want = strings.Replace(want, change[0], change[1], 1)
		}
		if got := string(guestSample(t, "status", name)); got != want {
			t.Errorf("unexpected status %s:\n%s", name, got)
		}
	}
}

func TestGuestStatusPrepare(t *testing.T) {
	root, home := guestStatusCheckout(t)
	t.Setenv("STACKFORK_PORT_RANGE_START", "1")
	t.Setenv("STACKFORK_PORT_RANGE_END", "1")
	head := filepath.Join(root, ".git", "HEAD")
	file := filepath.Join(root, "compose.yaml")
	source := guestSample(t, "status", "compose.yaml")
	reject := func(name, path string) {
		t.Helper()
		out, stderr, code := runCLI(t, "doctor", guestStatusPrepare, path)
		if code != 1 || out != "" || stderr != guestStatusCannotPrepare {
			t.Fatalf("%s: %d %q %q", name, code, out, stderr)
		}
	}
	for _, ref := range []string{"ref: refs/heads/topic\n", "ref: refs/heads/main", strings.Repeat("a", 40) + "\n"} {
		writeGuestFile(t, head, []byte(ref))
		reject("branch", root)
	}
	writeGuestFile(t, head, []byte("ref: refs/heads/main\n"))
	writeGuestFile(t, file, append(bytes.Clone(source), "# hidden\n"...))
	reject("changed source", root)
	writeGuestFile(t, file, guestSample(t, "", "compose.yaml"))
	reject("API source", root)

	other := filepath.Join(home, "other.yaml")
	writeGuestFile(t, other, source)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	reject("missing source", root)
	if err := os.Symlink(other, file); err != nil {
		t.Fatal(err)
	}
	reject("linked source", root)
	for _, path := range []string{file, other} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	writeGuestFile(t, file, source)
	link := filepath.Join(filepath.Dir(root), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	reject("linked root", link)
	reject("unclean root", root+"/.")

	// The API command must keep refusing this source.
	out, stderr, code := runCLI(t, "doctor", "--guest-prepare", root)
	if code != 1 || out != "" || stderr != "stackfork: cannot prepare the guest API trial\n" {
		t.Fatalf("API prepare accepted the status source: %d %q %q", code, out, stderr)
	}

	first := prepareGuestState(t, guestStatusPrepare, root)
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(first, project)
	for path, mode := range map[string]os.FileMode{
		first: os.ModeDir | 0700, dir: os.ModeDir | 0700,
		filepath.Join(dir, "manifest.json"): 0600, filepath.Join(dir, "compose.json"): 0600,
	} {
		if st, err := os.Lstat(path); err != nil || st.Mode() != mode {
			t.Fatalf("wrong private mode on %s: %v %v", path, st, err)
		}
	}
	for path, count := range map[string]int{first: 1, dir: 2} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != count {
			t.Fatalf("unexpected state under %s: %v %v", path, entries, err)
		}
	}
	m, model := readGuestState(t, dir)
	port := m.Ports[0].Host
	want := state.Manifest{
		Project: project, Root: root, Branch: "main", Hostname: "status.localhost",
		Files: []string{file}, Inputs: map[string]string{file: fmt.Sprintf("%x", sha256.Sum256(source))},
		ConfigSHA256: m.ConfigSHA256, Ports: []state.PortAlloc{{Service: "status", Target: 18081, Host: port}},
	}
	if !reflect.DeepEqual(m, want) || port < 20000 || port > 25999 {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	services := model["services"].(map[string]any)
	service, _ := services["status"].(map[string]any)
	if len(services) != 1 || service["image"] != "local.invalid/status@"+guest.StatusPin {
		t.Fatalf("unexpected services: %v", services)
	}

	// A busy port needs a new allocation. The check only reads the old one.
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	second := prepareGuestState(t, guestStatusPrepare, root)
	next, _ := readGuestState(t, filepath.Join(second, project))
	if first == second || next.Ports[0].Host == port {
		t.Fatal("reused a busy port or an earlier directory")
	}
	acceptGuestStatus(t, root, first, port)
	acceptGuestStatus(t, root, second, next.Ports[0].Host)
	for path, count := range map[string]int{home: 0, root: 2} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != count {
			t.Fatalf("unexpected writes under %s: %v %v", path, entries, err)
		}
	}
}

func TestGuestStatusPrepareOutput(t *testing.T) {
	root, _ := guestStatusCheckout(t)
	var out refusedOutput
	var stderr bytes.Buffer
	code := Run([]string{"doctor", guestStatusPrepare, root}, &out, &stderr)
	base := strings.TrimSuffix(out.String(), "\n")
	if code != 1 || stderr.String() != "stackfork: cannot print the guest trial directory\n" || !strings.HasPrefix(base, "/private/tmp/sf-guest-state-") {
		t.Fatalf("unexpected result: %d %q %q", code, out.String(), stderr.String())
	}
	if _, err := os.Lstat(base); !os.IsNotExist(err) {
		os.RemoveAll(base)
		t.Fatal("kept a directory the caller cannot find", err)
	}
}

func TestGuestStatusClosedPipe(t *testing.T) {
	root, _ := guestStatusCheckout(t)
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	first := prepareGuestState(t, guestStatusPrepare, root)
	saved, _ := readGuestState(t, filepath.Join(first, project))
	// Remove a leaked directory even when an assertion below stops the test.
	// The project name includes a hash of this test's own temporary root.
	t.Cleanup(func() {
		for _, base := range guestStates(t, project) {
			os.RemoveAll(base)
		}
	})
	before := guestTree(t, root, first)
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"prepare", "stackfork: cannot print the guest trial directory\n", []string{"doctor", guestStatusPrepare, root}},
		{"check", "stackfork: cannot print the guest status check\n", []string{"doctor", guestStatusCheck, root, first}},
	} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Close() // no reader is left before the process starts
		var stderr bytes.Buffer
		cmd := exec.Command(os.Args[0], tc.args...)
		cmd.Env = append(os.Environ(), guestStatusProcess+"=1")
		cmd.Stdout, cmd.Stderr = w, &stderr
		err = cmd.Run()
		w.Close()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || stderr.String() != tc.want {
			t.Errorf("%s with a closed pipe: %v %q", tc.name, err, stderr.String())
		}
		if got := guestStates(t, project); !reflect.DeepEqual(got, []string{first}) {
			t.Errorf("%s: want only the earlier state %s, got %v", tc.name, first, got)
		}
		if guestTree(t, root, first) != before {
			t.Errorf("%s changed the checkout or the earlier state", tc.name)
		}
	}
	acceptGuestStatus(t, root, first, saved.Ports[0].Host)
}

// A case-insensitive volume opens the checkout under another spelling. The
// project name and the snapshot label still resolve to the original one.
func TestGuestStatusWrongCase(t *testing.T) {
	root, _ := guestStatusCheckout(t)
	wrong := filepath.Join(filepath.Dir(root), strings.ToUpper(filepath.Base(root)))
	actual, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := os.Stat(wrong); err != nil || !os.SameFile(actual, other) {
		t.Skip("needs a case-insensitive volume")
	}
	base := prepareGuestState(t, guestStatusPrepare, root)
	project, err := identity.ProjectName(wrong, "main")
	if err != nil {
		t.Fatal(err)
	}
	// This also fails if the other spelling names a different project.
	saved, _ := readGuestState(t, filepath.Join(base, project))
	reject := func(name, want string, args ...string) {
		t.Helper()
		before := guestTree(t, root, base)
		out, stderr, code := runCLI(t, append([]string{"doctor"}, args...)...)
		if code != 1 || out != "" || stderr != want {
			t.Errorf("%s: %d %q %q", name, code, out, stderr)
		}
		if guestTree(t, root, base) != before {
			t.Errorf("%s changed the files", name)
		}
	}
	reject("prepare", guestStatusCannotPrepare, guestStatusPrepare, wrong)
	reject("original manifest", guestStatusMismatch, guestStatusCheck, wrong, base)

	// Change only the root, the file path and the input key.
	manifest := filepath.Join(base, project, "manifest.json")
	original, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	edited, file := saved, filepath.Join(wrong, "compose.yaml")
	edited.Root, edited.Files = wrong, []string{file}
	edited.Inputs = map[string]string{file: saved.Inputs[filepath.Join(root, "compose.yaml")]}
	if err := state.WritePrivate(manifest, edited); err != nil {
		t.Fatal(err)
	}
	reject("edited manifest", guestStatusMismatch, guestStatusCheck, wrong, base)
	reject("edited manifest with the original root", guestStatusMismatch, guestStatusCheck, root, base)

	writeGuestFile(t, manifest, original)
	acceptGuestStatus(t, root, base, saved.Ports[0].Host)
}

func TestGuestStatusCheck(t *testing.T) {
	root, _ := guestStatusCheckout(t)
	base := prepareGuestState(t, guestStatusPrepare, root)
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, project)
	manifest, snapshot := filepath.Join(dir, "manifest.json"), filepath.Join(dir, "compose.json")
	head, file := filepath.Join(root, ".git", "HEAD"), filepath.Join(root, "compose.yaml")
	original := map[string][]byte{}
	for _, path := range []string{manifest, snapshot, head, file} {
		if original[path], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	saved, _ := readGuestState(t, dir)
	port := saved.Ports[0].Host
	restore := func() {
		t.Helper()
		for path, data := range original {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			writeGuestFile(t, path, data)
		}
	}
	reject := func(name, r, b string) {
		t.Helper()
		before := guestTree(t, root, base)
		out, stderr, code := runCLI(t, "doctor", guestStatusCheck, r, b)
		if code != 1 || out != "" || stderr != guestStatusMismatch {
			t.Errorf("%s: %d %q %q", name, code, out, stderr)
		}
		if guestTree(t, root, base) != before {
			t.Errorf("%s: the check changed the files", name)
		}
	}
	before := guestTree(t, root, base)
	acceptGuestStatus(t, root, base, port)
	acceptGuestStatus(t, root, base, port)
	if guestTree(t, root, base) != before {
		t.Fatal("a repeated check changed the files")
	}

	links, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"root": root, "state": base} {
		if err := os.Symlink(target, filepath.Join(links, name)); err != nil {
			t.Fatal(err)
		}
	}
	reject("linked root", filepath.Join(links, "root"), base)
	reject("linked state", root, filepath.Join(links, "state"))
	reject("unclean root", root+"/.", base)
	reject("unclean state", root, base+"/")
	reject("project directory", root, dir)
	reject("same directory", root, root)

	for name, edit := range map[string]struct {
		path string
		data []byte
	}{
		"branch":            {head, []byte("ref: refs/heads/topic\n")},
		"source":            {file, append(bytes.Clone(original[file]), ' ')},
		"API source":        {file, guestSample(t, "", "compose.yaml")},
		"snapshot":          {snapshot, append(bytes.Clone(original[snapshot]), '\n')},
		"manifest":          {manifest, append(bytes.Clone(original[manifest]), '\n')},
		"duplicate field":   {manifest, append([]byte(`{"project":"ignored",`), original[manifest][1:]...)},
		"oversize manifest": {manifest, make([]byte, 1<<20+1)},
	} {
		writeGuestFile(t, edit.path, edit.data)
		reject(name, root, base)
		restore()
	}
	for path, data := range original {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		reject("missing "+filepath.Base(path), root, base)
		same := filepath.Join(links, "same")
		writeGuestFile(t, same, data)
		if err := os.Symlink(same, path); err != nil {
			t.Fatal(err)
		}
		reject("linked "+filepath.Base(path), root, base)
		restore()
	}
	for _, path := range []string{manifest, snapshot} {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		reject("public "+filepath.Base(path), root, base)
		restore()
	}
	acceptGuestStatus(t, root, base, port)

	// Save each altered model with its new digest, in the same encoding
	// prepare uses. Only the workload checks can refuse these.
	rewrite := func(edit func(m *state.Manifest, service map[string]any, services map[string]any)) {
		t.Helper()
		m, model := readGuestState(t, dir)
		services := model["services"].(map[string]any)
		edit(&m, services["status"].(map[string]any), services)
		data, err := json.Marshal(model)
		if err != nil {
			t.Fatal(err)
		}
		m.ConfigSHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		writeGuestFile(t, snapshot, data)
		if err := state.WritePrivate(manifest, m); err != nil {
			t.Fatal(err)
		}
	}
	mapping := func(service map[string]any) map[string]any {
		return service["ports"].([]any)[0].(map[string]any)
	}
	next := 25999
	if port == next {
		next--
	}
	rewrite(func(*state.Manifest, map[string]any, map[string]any) {})
	acceptGuestStatus(t, root, base, port)
	rewrite(func(m *state.Manifest, service, _ map[string]any) {
		m.Ports[0].Host = next
		mapping(service)["published"] = strconv.Itoa(next)
	})
	acceptGuestStatus(t, root, base, next)
	restore()

	for name, edit := range map[string]func(m *state.Manifest, service, services map[string]any){
		"API image": func(_ *state.Manifest, service, _ map[string]any) {
			service["image"] = "local.invalid/api@" + guest.ApplicationPin
		},
		"API digest": func(_ *state.Manifest, service, _ map[string]any) {
			service["image"] = "local.invalid/status@" + guest.ApplicationPin
		},
		"service name": func(m *state.Manifest, service, services map[string]any) {
			delete(services, "status")
			services["api"] = service
			m.Ports[0].Service = "api"
		},
		"second service": func(_ *state.Manifest, service, services map[string]any) {
			services["api"] = service
		},
		"target": func(m *state.Manifest, service, _ map[string]any) {
			mapping(service)["target"] = 18080
			m.Ports[0].Target = 18080
		},
		"address": func(_ *state.Manifest, service, _ map[string]any) {
			mapping(service)["host_ip"] = "0.0.0.0"
		},
		"published port": func(_ *state.Manifest, service, _ map[string]any) {
			mapping(service)["published"] = strconv.Itoa(next)
		},
		"port range": func(m *state.Manifest, service, _ map[string]any) {
			mapping(service)["published"] = "26000"
			m.Ports[0].Host = 26000
		},
		"memory": func(_ *state.Manifest, service, _ map[string]any) { service["mem_limit"] = "32m" },
		"tasks":  func(_ *state.Manifest, service, _ map[string]any) { service["pids_limit"] = 16 },
		"writable": func(_ *state.Manifest, service, _ map[string]any) {
			service["read_only"] = false
		},
		"command": func(_ *state.Manifest, service, _ map[string]any) {
			service["command"] = []string{"/status"}
		},
		"environment": func(_ *state.Manifest, service, _ map[string]any) {
			service["environment"] = map[string]any{"TOKEN": "hidden"}
		},
		"API host":     func(m *state.Manifest, _, _ map[string]any) { m.Hostname = "stable.localhost" },
		"recorded ref": func(m *state.Manifest, _, _ map[string]any) { m.Branch = "topic" },
		"recorded root": func(m *state.Manifest, _, _ map[string]any) {
			m.Root = filepath.Dir(root)
		},
		"recorded project": func(m *state.Manifest, _, _ map[string]any) { m.Project += "x" },
		"recorded source": func(m *state.Manifest, _, _ map[string]any) {
			m.Inputs[file] = fmt.Sprintf("%x", sha256.Sum256(guestSample(t, "", "compose.yaml")))
		},
		"extra source": func(m *state.Manifest, _, _ map[string]any) { m.Files = append(m.Files, "other.yaml") },
		"no port":      func(m *state.Manifest, _, _ map[string]any) { m.Ports = nil },
		"second port":  func(m *state.Manifest, _, _ map[string]any) { m.Ports = append(m.Ports, m.Ports[0]) },
		"secret": func(m *state.Manifest, _, _ map[string]any) {
			m.Secrets = map[string]string{"token": "hidden"}
		},
		"route":  func(m *state.Manifest, _, _ map[string]any) { m.Routes = map[string]int{"web": 23456} },
		"intent": func(m *state.Manifest, _, _ map[string]any) { m.WantRunning = true },
	} {
		rewrite(edit)
		reject(name, root, base)
		restore()
	}
	acceptGuestStatus(t, root, base, port)
}

// Neither sample can use the other's checkout, state or check.
func TestGuestStatusCrossWorkload(t *testing.T) {
	root, _ := guestStatusCheckout(t)
	file := filepath.Join(root, "compose.yaml")
	statusSource, apiSource := guestSample(t, "status", "compose.yaml"), guestSample(t, "", "compose.yaml")
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	statusBase := prepareGuestState(t, guestStatusPrepare, root)
	writeGuestFile(t, file, apiSource)
	apiBase := prepareGuestState(t, "--guest-prepare", root)
	statusManifest, _ := readGuestState(t, filepath.Join(statusBase, project))
	apiManifest, _ := readGuestState(t, filepath.Join(apiBase, project))

	for _, tc := range []struct {
		name         string
		source       []byte
		option, base string
		want         string
		port         int
	}{
		{"status", statusSource, guestStatusCheck, statusBase, "", statusManifest.Ports[0].Host},
		{"status check of API state", statusSource, guestStatusCheck, apiBase, guestStatusMismatch, 0},
		{"status check of API source", apiSource, guestStatusCheck, statusBase, guestStatusMismatch, 0},
		{"status check of API", apiSource, guestStatusCheck, apiBase, guestStatusMismatch, 0},
		{"API", apiSource, "--guest-check", apiBase, "", apiManifest.Ports[0].Host},
		{"API check of status state", apiSource, "--guest-check", statusBase, guestAPIMismatch, 0},
		{"API check of status source", statusSource, "--guest-check", apiBase, guestAPIMismatch, 0},
		{"API check of status", statusSource, "--guest-check", statusBase, guestAPIMismatch, 0},
	} {
		writeGuestFile(t, file, tc.source)
		out, stderr, code := runCLI(t, "doctor", tc.option, root, tc.base)
		wantOut, wantCode := "", 1
		if tc.want == "" {
			name := "status"
			if tc.option == "--guest-check" {
				name = "API"
			}
			wantOut = fmt.Sprintf("Prepared guest %s at 127.0.0.1:%d. Startup was not checked.\n", name, tc.port)
			wantCode = 0
		}
		if code != wantCode || out != wantOut || stderr != tc.want {
			t.Errorf("%s: %d %q %q", tc.name, code, out, stderr)
		}
	}
}

// guestStatusCheckout returns a synthetic checkout on main and an empty
// private home. No client is on PATH. The $ covers Compose escaping.
func guestStatusCheckout(t *testing.T) (root, home string) {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("guest status trial needs an Apple silicon Mac")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, home = filepath.Join(tmp, "sample$1"), filepath.Join(tmp, "home")
	for _, path := range []string{home, filepath.Join(root, ".git")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeGuestFile(t, filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
	writeGuestFile(t, filepath.Join(root, "compose.yaml"), guestSample(t, "status", "compose.yaml"))
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	return root, home
}

func guestSample(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(moduleRoot(t), "internal", "engine", "composeplan", "testdata", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeGuestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func prepareGuestState(t *testing.T, option, root string) string {
	t.Helper()
	out, stderr, code := runCLI(t, "doctor", option, root)
	base := strings.TrimSuffix(out, "\n")
	if code != 0 || stderr != "" || out != base+"\n" || filepath.Dir(base) != "/private/tmp" || !strings.HasPrefix(filepath.Base(base), "sf-guest-state-") {
		t.Fatalf("prepare: %d %q %q", code, out, stderr)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	return base
}

// guestStates finds the state directories for one project. It looks up that
// one name in each and never lists what another directory contains.
func guestStates(t *testing.T, project string) []string {
	t.Helper()
	entries, err := os.ReadDir("/private/tmp")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		base := filepath.Join("/private/tmp", entry.Name())
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "sf-guest-state-") {
			continue
		}
		if _, err := os.Lstat(filepath.Join(base, project)); err == nil {
			found = append(found, base)
		}
	}
	return found
}

func acceptGuestStatus(t *testing.T, root, base string, port int) {
	t.Helper()
	out, stderr, code := runCLI(t, "doctor", guestStatusCheck, root, base)
	want := fmt.Sprintf("Prepared guest status at 127.0.0.1:%d. Startup was not checked.\n", port)
	if code != 0 || stderr != "" || out != want {
		t.Fatalf("valid status state: %d %q %q", code, out, stderr)
	}
}

func readGuestState(t *testing.T, dir string) (state.Manifest, map[string]any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	var m state.Manifest
	if err != nil || json.Unmarshal(data, &m) != nil || len(m.Ports) != 1 {
		t.Fatalf("read manifest: %v", err)
	}
	snapshot, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err != nil || m.ConfigSHA256 != fmt.Sprintf("%x", sha256.Sum256(snapshot)) {
		t.Fatalf("read snapshot: %v", err)
	}
	model, err := compose.DecodeJSON(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return m, model.(map[string]any)
}

// guestTree records names, modes, times and contents to catch any write.
func guestTree(t *testing.T, dirs ...string) string {
	t.Helper()
	var tree strings.Builder
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&tree, "%s %v %v", path, info.Mode(), info.ModTime().UnixNano())
			if info.Mode().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				fmt.Fprintf(&tree, " %x", sha256.Sum256(data))
			}
			tree.WriteByte('\n')
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return tree.String()
}

// refusedOutput records what the command tried to print to a closed reader.
type refusedOutput struct{ bytes.Buffer }

func (r *refusedOutput) Write(data []byte) (int, error) {
	r.Buffer.Write(data)
	return 0, errors.New("closed output")
}
