package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

const (
	guestStatusPrepare = "--guest-status-prepare"
	guestStatusCheck   = "--guest-status-check"
	guestStatusCreate  = "--guest-status-create"
	guestStatusRead    = "--guest-status-read"
	guestStatusServe   = "--guest-status-serve"

	guestStatusCannotPrepare = "stackfork: cannot prepare the guest status trial\n"
	guestStatusMismatch      = "stackfork: checkout does not match the prepared guest status trial\n"
	guestAPIMismatch         = "stackfork: checkout does not match the prepared guest API trial\n"

	guestStatusRecord     = "01020f1e2d3c4b5a0001117100000000" // synthetic
	guestStatusStored     = "status record stored and read back\n"
	guestStatusRefused    = "stackfork: guest status create refused, this call started no attempt\n"
	guestStatusUnknown    = "stackfork: guest status create has an unknown outcome. Do not repeat --guest-status-create on this preparation. Check the original record with --guest-status-read\n"
	guestStatusVerified   = "status record verified\n"
	guestStatusUnverified = "stackfork: guest status record not verified\n"
	guestStatusServed     = "status record verified on two visits\n"
	guestStatusUnserved   = "stackfork: guest status record not served\n"
	guestStatusPortBusy   = "stackfork: guest status port is busy. Wait for the port or use --guest-status-read\n"
	guestStatusUnprinted  = "stackfork: guest status record verified on two visits, but the result was not printed\n"

	// The stand-in uses this path when nothing listens behind its URL.
	guestStatusPath = "/0123456789abcdef0123456789abcdef"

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

func TestGuestStatusCreateArguments(t *testing.T) {
	checkGuestStatusArguments(t, guestStatusCreate, guestStatusRefused)
}

func TestGuestStatusReadArguments(t *testing.T) {
	checkGuestStatusArguments(t, guestStatusRead, guestStatusUnverified)

	// Create keeps its own usage error beside a read, in either order.
	const usage = "stackfork: usage: stackfork doctor --guest-status-create ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n"
	dir := t.TempDir()
	for _, args := range [][]string{
		{"doctor", guestStatusCreate, dir, dir, dir, strings.Repeat("a", 64), dir, guestStatusRead},
		{"doctor", guestStatusRead, dir, dir, dir, strings.Repeat("a", 64), dir, guestStatusCreate},
		{"doctor", guestStatusRead, guestStatusCreate + "=" + dir},
	} {
		if out, stderr, code := runCLI(t, args...); code != 1 || out != "" || stderr != usage {
			t.Errorf("combined options %v: %d %q %q", args, code, out, stderr)
		}
	}
}

func TestGuestStatusServeArguments(t *testing.T) {
	checkGuestStatusArguments(t, guestStatusServe, guestStatusUnserved)

	// No other command takes the options of a serve.
	dir := t.TempDir()
	for _, args := range [][]string{
		{"doctor", "--visits", "3"},
		{"doctor", "--visits", "3", "--free-space"},
		{"doctor", guestStatusPrepare, "--visits", "3", dir},
		{"doctor", guestStatusCheck, "--visits", "3", dir, dir},
		{"doctor", "--guest-handoff", "--visits", "3", dir, dir, dir, strings.Repeat("a", 64), dir},
		{"list", "--visits", "3"},
		{"--visits", "3", "doctor", guestStatusServe, dir, dir, dir, strings.Repeat("a", 64), dir},
		{"doctor", "--wait-port"},
		{"doctor", "--wait-port", "--free-space"},
		{"doctor", guestStatusPrepare, "--wait-port", dir},
		{"doctor", guestStatusCheck, "--wait-port", dir, dir},
		{"doctor", "--guest-handoff", "--wait-port", dir, dir, dir, strings.Repeat("a", 64), dir},
		{"list", "--wait-port"},
		{"--wait-port", "doctor", guestStatusServe, dir, dir, dir, strings.Repeat("a", 64), dir},
		{"doctor", "--warm"},
		{"doctor", "--warm", "--free-space"},
		{"doctor", guestStatusPrepare, "--warm", dir},
		{"doctor", guestStatusCheck, "--warm", dir, dir},
		{"doctor", "--guest-idle", "--warm", dir, dir, dir, strings.Repeat("a", 64), dir},
		{"doctor", "--guest-handoff", "--warm", dir, dir, dir, strings.Repeat("a", 64), dir},
		{"list", "--warm"},
		{"--warm", "doctor", guestStatusServe, dir, dir, dir, strings.Repeat("a", 64), dir},
	} {
		_, stderr, code := runCLI(t, args...)
		refused := slices.ContainsFunc([]string{"usage: ", "not defined: -visits", "not defined: -wait-port", "not defined: -warm", "unknown action"}, func(reason string) bool {
			return strings.Contains(stderr, reason)
		})
		if code != 1 || !refused {
			t.Errorf("accepted %v: %d %q", args, code, stderr)
		}
	}

	// The other two options keep their own usage error beside a serve.
	for _, other := range []string{guestStatusCreate, guestStatusRead} {
		usage := "stackfork: usage: stackfork doctor " + other + " ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n"
		for _, args := range [][]string{
			{"doctor", other, dir, dir, dir, strings.Repeat("a", 64), dir, guestStatusServe},
			{"doctor", guestStatusServe, dir, dir, dir, strings.Repeat("a", 64), dir, other},
			{"doctor", guestStatusServe, other + "=" + dir},
		} {
			if out, stderr, code := runCLI(t, args...); code != 1 || out != "" || stderr != usage {
				t.Errorf("combined options %v: %d %q %q", args, code, out, stderr)
			}
		}
	}
}

// A malformed call must not read the record or reach the ordinary doctor.
// A valid call without a preparation must end with the given refusal.
func checkGuestStatusArguments(t *testing.T, option, refusal string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = stdin
		r.Close()
	})
	_, err = w.WriteString(guestStatusRecord)
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}

	valid := []string{"doctor", option, dir, dir, dir, strings.Repeat("a", 64), dir}
	with := func(i int, value string) []string {
		args := slices.Clone(valid)
		args[i] = value
		return args
	}
	extra := func(args ...string) []string { return append(slices.Clone(valid), args...) }
	refuse := func(want string, args ...string) {
		t.Helper()
		out, stderr, code := runCLI(t, args...)
		if code != 1 || out != "" || stderr != want {
			t.Errorf("unexpected result for %v: %d %q %q", args, code, out, stderr)
		}
	}
	form := option
	if option == guestStatusServe {
		form += " [--visits 1-8] [--wait-port] [--warm]"
	}
	usage := "stackfork: usage: stackfork doctor " + form + " ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n"
	// visits puts words at the only place where a serve takes its options.
	visits := func(words ...string) []string { return slices.Insert(slices.Clone(valid), 2, words...) }
	for _, args := range [][]string{
		visits("--visits"), visits("--visits", ""), visits("--visits", "0"), visits("--visits", "9"),
		visits("--visits", "10"), visits("--visits", "03"), visits("--visits", "-1"), visits("--visits", "+3"),
		visits("--visits", " 3"), visits("--visits", "3\n"), visits("--visits", "3.0"), visits("--visits", "two"),
		visits("--visits", "³"), visits("--visits", "３"), visits("--visits", "\xb3"), visits("--visits", "--visits"),
		visits("--visits=3"), visits("-visits", "3"), visits("--visit", "3"), visits("--Visits", "3"), visits("3"),
		visits("--visits", "3", "--visits", "3"), visits("--visits", "3", "4"), visits("--visits", "3", "--visits=3"),
		visits("--visits", "3", "--verbose"), visits("--visits", "3", "--secret", guestStatusRecord),
		visits("--visits", "--root", dir), visits("--visits", "--root="+dir, "3"),
		extra("--visits", "3"), extra("--visits=3"),
		slices.Insert(slices.Clone(valid), 1, "--visits", "3"),
		slices.Insert(slices.Clone(valid), 3, "--visits", "3"),
		slices.Insert(slices.Clone(valid), 6, "--visits", "3"),
		append([]string{"--root", dir}, visits("--visits", "3")...),
		append(visits("--visits", "3"), "--state-dir", dir),
		append(visits("--visits", "3"), dir),
		visits("--visits", "3")[:8],

		visits("--wait-port", "--wait-port"), visits("--wait-port", "--visits", "3"), visits("--wait-port", "3"),
		visits("--visits", "--wait-port"), visits("--visits", "--wait-port", "3"),
		visits("--visits", "3", "--wait-port", "--wait-port"), visits("--wait-port", "--visits", "3", "--wait-port"),
		visits("--visits", "3", "--wait-port", "--visits", "3"),
		visits("--wait-port="), visits("--wait-port=true"), visits("--wait-port=false"), visits("--wait-port", "true"),
		visits("-wait-port"), visits("--wait"), visits("--Wait-Port"), visits("--wait-port", "--verbose"),
		visits("--wait-port", "--secret", guestStatusRecord), visits("--wait-port", "--root", dir),
		extra("--wait-port"), visits("--visits", "3", dir, "--wait-port"),
		slices.Insert(slices.Clone(valid), 1, "--wait-port"),
		slices.Insert(slices.Clone(valid), 3, "--wait-port"),
		slices.Insert(slices.Clone(valid), 6, "--wait-port"),
		append([]string{"--root", dir}, visits("--wait-port")...),
		append(visits("--wait-port"), "--state-dir", dir),
		append(visits("--wait-port"), dir),
		visits("--wait-port")[:7],

		visits("--warm", "--warm"), visits("--warm", "--wait-port"), visits("--warm", "--visits", "3"), visits("--warm", "3"),
		visits("--visits", "--warm"), visits("--visits", "--warm", "3"), visits("--visits", "3", "--warm", "--wait-port"),
		visits("--visits", "3", "--wait-port", "--warm", "--warm"), visits("--wait-port", "--warm", "--visits", "3"),
		visits("--warm="), visits("--warm=true"), visits("--warm=false"), visits("--warm", "true"),
		visits("-warm"), visits("--war"), visits("--Warm"), visits("--warm", "--verbose"),
		visits("--warm", "--secret", guestStatusRecord), visits("--warm", "--root", dir),
		extra("--warm"), visits("--visits", "3", dir, "--warm"),
		slices.Insert(slices.Clone(valid), 1, "--warm"),
		slices.Insert(slices.Clone(valid), 3, "--warm"),
		slices.Insert(slices.Clone(valid), 6, "--warm"),
		append([]string{"--root", dir}, visits("--warm")...),
		append(visits("--warm"), "--state-dir", dir),
		append(visits("--warm"), dir),
		visits("--warm")[:7],
	} {
		refuse(usage, args...)
	}
	if option != guestStatusServe {
		refuse(usage, visits("--visits", "2")...)
		refuse(usage, visits("--visits", "3")...)
		refuse(usage, visits("--wait-port")...)
		refuse(usage, visits("--visits", "3", "--wait-port")...)
		refuse(usage, visits("--warm")...)
		refuse(usage, visits("--visits", "3", "--wait-port", "--warm")...)
	}
	for _, args := range [][]string{
		valid[:2], valid[:6],
		extra(dir), extra("--free-space"), extra("--verbose"), extra(option),
		extra("--secret", guestStatusRecord),
		append([]string{"--root", dir}, valid...),
		append([]string{"--state-dir", dir}, valid...),
		slices.Insert(slices.Clone(valid), 1, "--free-space"),
		{"doctor", dir, dir, dir, valid[5], dir, option},
		with(1, option+"="+dir),
		with(2, "."), with(3, "."), with(4, "."), with(6, "."),
		with(5, "aa"), with(5, valid[5]+"aa"),
	} {
		refuse(usage, args...)
	}
	refuse("stackfork: invalid guest trial SHA-256\n", with(5, strings.Repeat("g", 64))...)

	// Every other guest option keeps its own usage error.
	for _, other := range []string{
		"--guest-prepare", "--guest-check", "--guest-probe", "--guest-idle",
		"--guest-recoverable", "--guest-recover", "--guest-handoff", "--guest-checkpoint",
		guestStatusPrepare, guestStatusCheck,
	} {
		for _, args := range [][]string{extra(other), {"doctor", other, dir, option}} {
			out, stderr, code := runCLI(t, args...)
			if code != 1 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor "+other+" ") {
				t.Errorf("combined options %v: %d %q %q", args, code, out, stderr)
			}
		}
	}

	supported := runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"
	if !supported {
		refuse("stackfork: the guest status trial requires an Apple silicon Mac\n", valid...)
		if option == guestStatusServe {
			refuse("stackfork: the guest status trial requires an Apple silicon Mac\n", visits("--wait-port")...)
			refuse("stackfork: the guest status trial requires an Apple silicon Mac\n", visits("--warm")...)
			refuse("stackfork: the guest status trial requires an Apple silicon Mac\n", visits("--visits", "3", "--wait-port", "--warm")...)
			for n := '1'; n <= '8'; n++ {
				refuse("stackfork: the guest status trial requires an Apple silicon Mac\n", visits("--visits", string(n))...)
				refuse("stackfork: the guest status trial requires an Apple silicon Mac\n", visits("--visits", string(n), "--wait-port")...)
			}
		}
	}
	if left, err := io.ReadAll(r); err != nil || string(left) != guestStatusRecord {
		t.Errorf("a refusal read the record: %q %v", left, err)
	}
	if supported {
		refuse(refusal, valid...)
		if option == guestStatusServe {
			refuse(refusal, visits("--wait-port")...)
			refuse(refusal, visits("--warm")...)
			refuse(refusal, visits("--wait-port", "--warm")...)
			refuse(refusal, visits("--visits", "3", "--warm")...)
			refuse(refusal, visits("--visits", "3", "--wait-port", "--warm")...)
			for n := '1'; n <= '8'; n++ {
				refuse(refusal, visits("--visits", string(n))...)
				refuse(refusal, visits("--visits", string(n), "--wait-port")...)
			}
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("refusal wrote files: %v %v", entries, err)
	}
}

// guestStatusHelperSource stands in for the pinned helper. It starts no VM.
// The status file beside it selects the outcome.
const guestStatusHelperSource = `//go:build enginevm

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"
)

// asked is the number of visits, waits says that the call has -wait-port,
// warm that it has -warm, and operands starts at -boot-inputs.
var asked, waits, warm, operands = 2, false, false, os.Args[2:]

// servedLine is the result for a number of visits.
func servedLine(visits int) string {
	words := fmt.Sprintf("%d visits", visits)
	switch visits {
	case 1:
		words = "one visit"
	case 2:
		words = "two visits"
	}
	return "status record verified on " + words + "\n"
}

// address returns the saved port, moved by offset.
func address(offset int) string {
	var saved struct{ Ports []struct{ Host int } }
	files, _ := filepath.Glob(filepath.Join(operands[3], "*", "manifest.json"))
	data, _ := os.ReadFile(files[0])
	json.Unmarshal(data, &saved)
	return fmt.Sprintf("127.0.0.1:%d", saved.Ports[0].Host+offset)
}

func printURL(offset int) {
	os.Stdout.WriteString("http://" + address(offset) + "/0123456789abcdef0123456789abcdef\n")
}

// serve prints its result only after all real visits to a new URL.
func serve(stop <-chan os.Signal) bool {
	ln, err := net.Listen("tcp4", address(0))
	if err != nil {
		return false
	}
	token := make([]byte, 16)
	rand.Read(token)
	path := "/" + hex.EncodeToString(token)
	visits := make(chan struct{}, asked)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, "status record verified\n")
		visits <- struct{}{}
	})}
	go server.Serve(ln)
	os.Stdout.WriteString("http://" + ln.Addr().String() + path + "\n")
	limit := time.After(30 * time.Second)
	for range asked {
		select {
		case <-visits:
		case <-stop:
			return false
		case <-limit:
			return false
		}
	}
	if server.Shutdown(context.Background()) != nil {
		return false
	}
	os.Stdout.WriteString(servedLine(asked))
	return true
}

func main() {
	if operands[0] == "-visits" {
		asked, _ = strconv.Atoi(operands[1])
		operands = operands[2:]
	}
	if operands[0] == "-wait-port" {
		waits = true
		operands = operands[1:]
	}
	if operands[0] == "-warm" {
		warm = true
		operands = operands[1:]
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	if os.Args[1] == "serve-status-owned" {
		go func() {
			os.NewFile(3, "owner").Read(make([]byte, 1))
			stop <- os.Interrupt
		}()
	}
	exe, _ := os.Executable()
	dir := filepath.Dir(exe)
	outcome, _ := os.ReadFile(filepath.Join(dir, "status"))
	input, _ := io.ReadAll(os.Stdin)
	info, _ := os.Stat(dir)
	call, _ := json.Marshal(map[string]any{
		"Args": os.Args[1:], "Env": os.Environ(), "Input": string(input), "Dir": dir, "Mode": info.Mode().String(), "Pid": os.Getpid(),
	})
	seen := filepath.Join(operands[1], "seen")
	os.WriteFile(seen+".new", call, 0600)
	os.Rename(seen+".new", seen)
	switch string(outcome) {
	case "stored":
		os.Stdout.WriteString("status record stored and read back\n")
		return
	case "stored then failed":
		os.Stdout.WriteString("status record stored and read back\n")
	case "padded":
		os.Stdout.WriteString("status record stored and read back\n" + string(input))
		return
	case "verified":
		os.Stdout.WriteString("status record verified\n")
		return
	case "padded read":
		os.Stdout.WriteString("status record verified\n" + string(input))
		return
	case "kept copy":
		os.Chmod(dir, 0500)
		os.Stdout.WriteString("status record verified\n")
		return
	case "served":
		if serve(stop) {
			return
		}
		os.Stderr.WriteString("status record not served\n")
	case "unvisited":
		printURL(0)
		os.Stdout.WriteString(servedLine(asked))
		return
	case "one more":
		printURL(0)
		os.Stdout.WriteString(servedLine(asked + 1))
		return
	case "one less":
		printURL(0)
		os.Stdout.WriteString(servedLine(asked - 1))
		return
	case "always two":
		printURL(0)
		os.Stdout.WriteString(servedLine(2))
		return
	case "only URL":
		printURL(0)
		return
	case "padded serve":
		printURL(0)
		os.Stdout.WriteString(servedLine(asked) + string(input))
		return
	case "noisy serve":
		printURL(0)
		os.Stdout.WriteString(servedLine(asked))
		os.Stderr.WriteString(string(input))
		return
	case "failed serve":
		printURL(0)
		os.Stdout.WriteString(servedLine(asked))
	case "kept serve":
		os.Chmod(dir, 0500)
		printURL(0)
		os.Stdout.WriteString(servedLine(asked))
		return
	case "kept failed serve":
		os.Chmod(dir, 0500)
		printURL(0)
		os.Stderr.WriteString("status record not served\n")
	case "wrong port":
		printURL(1)
		select {
		case <-stop:
		case <-time.After(30 * time.Second):
		}
	case "busy port":
		os.Stderr.WriteString("status port is busy\n")
	case "busy port after URL":
		printURL(0)
		os.Stderr.WriteString("status port is busy\n")
	case "kept busy port":
		os.Chmod(dir, 0500)
		os.Stderr.WriteString("status port is busy\n")
	case "unserved":
		os.Stderr.WriteString("status record not served\n")
	case "unverified":
		os.Stderr.WriteString("status record not verified\n")
	case "older owned":
		if asked != 2 || waits || warm {
			os.Stderr.WriteString("usage: stackfork-guest serve-status-owned -boot-inputs DIR ROOT STATE_DIR\n")
			os.Exit(2)
		}
		printURL(0)
		os.Stdout.WriteString(servedLine(2))
		return
	case "older visits":
		if waits || warm {
			os.Stderr.WriteString("usage: stackfork-guest serve-status-owned [-visits N] -boot-inputs DIR ROOT STATE_DIR\n")
			os.Exit(2)
		}
		printURL(0)
		os.Stdout.WriteString(servedLine(asked))
		return
	case "older wait":
		if warm {
			os.Stderr.WriteString("usage: stackfork-guest serve-status-owned [-visits N] [-wait-port] -boot-inputs DIR ROOT STATE_DIR\n")
			os.Exit(2)
		}
		printURL(0)
		os.Stdout.WriteString(servedLine(asked))
		return
	case "older":
		os.Stderr.WriteString("usage: stackfork-guest check-status-inputs [-boot-inputs DIR]\n")
		os.Exit(2)
	case "refused":
		os.Stderr.WriteString("guest status create refused\n")
	case "interrupted":
		select {
		case <-stop:
		case <-time.After(30 * time.Second):
		}
		os.Stderr.WriteString("guest status create failed, do not retry this preparation\n")
	default:
		os.Stderr.WriteString(string(input))
	}
	os.Exit(1)
}
`

// guestStatusBundle builds the stand-in under the real import path, so that
// the CLI accepts its build information. Call it before PATH is cleared.
func guestStatusBundle(t *testing.T) (bundle, pin string) {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("guest status trial needs an Apple silicon Mac")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	module, bundle := filepath.Join(tmp, "module"), filepath.Join(tmp, "bundle")
	source := filepath.Join(module, "cmd", "stackfork-guest")
	for _, dir := range []string{source, bundle} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeGuestFile(t, filepath.Join(module, "go.mod"), []byte("module github.com/pedropinheiro75/stackfork\n\ngo 1.26\n"))
	writeGuestFile(t, filepath.Join(source, "main.go"), []byte(guestStatusHelperSource))
	helper := filepath.Join(bundle, "stackfork-guest")
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-tags", "enginevm", "-o", helper, "./cmd/stackfork-guest")
	build.Dir = module
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, name := range []string{"init", "launcher", "status", "blank.img"} {
		writeGuestFile(t, filepath.Join(bundle, name), []byte("placeholder"))
	}
	if err := os.Truncate(filepath.Join(bundle, "blank.img"), 32<<20); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stackfork-guest", "init", "launcher", "status"} {
		if err := os.Chmod(filepath.Join(bundle, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	return bundle, fmt.Sprintf("%x", sha256.Sum256(data))
}

// guestStatusTrial runs one option of the CLI as a process, with its real
// standard streams and signals. The stand-in replaces the pinned helper.
type guestStatusTrial struct {
	option, helper     string // the CLI option and the helper command behind it
	root, home, base   string
	bundle, pin        string
	inputs, seen, tree string
	pid                int // of the last helper that checkStarted saw

	visits   string // the value of --visits, if set
	waitPort bool   // adds --wait-port
	warm     bool   // adds --warm
}

func newGuestStatusTrial(t *testing.T, option, helper string) *guestStatusTrial {
	t.Helper()
	s := &guestStatusTrial{option: option, helper: helper}
	s.bundle, s.pin = guestStatusBundle(t)
	s.root, s.home = guestStatusCheckout(t)
	s.base = prepareGuestState(t, guestStatusPrepare, s.root)
	var err error
	if s.inputs, err = filepath.EvalSymlinks(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	s.seen = filepath.Join(s.inputs, "seen")
	s.tree = guestTree(t, s.root, s.base, s.home)
	return s
}

// answer selects what the stand-in does.
func (s *guestStatusTrial) answer(t *testing.T, outcome string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.bundle, "status"), []byte(outcome), 0700); err != nil {
		t.Fatal(err)
	}
}

func (s *guestStatusTrial) command(pin, input string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	args := []string{"doctor", s.option}
	if s.visits != "" {
		args = append(args, "--visits", s.visits)
	}
	if s.waitPort {
		args = append(args, "--wait-port")
	}
	if s.warm {
		args = append(args, "--warm")
	}
	cmd = exec.Command(os.Args[0], append(args, s.root, s.base, s.bundle, pin, s.inputs)...)
	cmd.Env = append(os.Environ(), guestStatusProcess+"=1", "STACKFORK_TEST_CANARY=private")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), stdout, stderr
	return cmd, stdout, stderr
}

// run requires the exact output of one call. An error text means exit 1.
func (s *guestStatusTrial) run(t *testing.T, pin, input, wantOut, wantErr string) {
	t.Helper()
	cmd, stdout, stderr := s.command(pin, input)
	err := cmd.Run()
	code := 1
	if wantErr == "" {
		code = 0
	}
	if cmd.ProcessState.ExitCode() != code || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Errorf("unexpected result: %v %q %q", err, stdout, stderr)
	}
}

// checkCall reads what the helper saw, if it started at all.
func (s *guestStatusTrial) checkCall(t *testing.T, started bool) {
	t.Helper()
	if !started {
		s.checkTree(t)
		if _, err := os.Lstat(s.seen); !os.IsNotExist(err) {
			t.Error("started the helper", err)
		}
		return
	}
	if dir := s.checkStarted(t); dir != "" {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Error("kept the private copy", err)
		}
	}
}

func (s *guestStatusTrial) checkTree(t *testing.T) {
	t.Helper()
	if guestTree(t, s.root, s.base, s.home) != s.tree {
		t.Error("the CLI changed the checkout, state or home")
	}
}

// checkStarted requires one call of the helper and returns the private
// directory that it ran in.
func (s *guestStatusTrial) checkStarted(t *testing.T) string {
	t.Helper()
	s.checkTree(t)
	var call struct {
		Args, Env        []string
		Input, Dir, Mode string
		Pid              int
	}
	data, err := os.ReadFile(s.seen)
	if err != nil || json.Unmarshal(data, &call) != nil {
		t.Fatal("the helper did not start", err)
	}
	if err := os.Remove(s.seen); err != nil {
		t.Fatal(err)
	}
	s.pid = call.Pid
	want := []string{s.helper, "-boot-inputs", s.inputs, s.root, s.base}
	if s.warm {
		want = slices.Insert(want, 1, "-warm")
	}
	if s.waitPort {
		want = slices.Insert(want, 1, "-wait-port")
	}
	// Two is the default, so an older helper still gets a call that it knows.
	if s.visits != "" && s.visits != "2" {
		want = slices.Insert(want, 1, "-visits", s.visits)
	}
	if !slices.Equal(call.Args, want) || call.Input != guestStatusRecord {
		t.Errorf("helper input: %q %q", call.Args, call.Input)
	}
	if len(call.Env) != 0 {
		t.Errorf("helper inherited %d variables", len(call.Env))
	}
	if filepath.Dir(call.Dir) != "/private/tmp" || !strings.HasPrefix(filepath.Base(call.Dir), "sf-status-") || call.Mode != "drwx------" {
		t.Errorf("helper ran in %s with mode %s", call.Dir, call.Mode)
		return ""
	}
	return call.Dir
}

// closedOutput runs a successful helper without a reader for the result.
func (s *guestStatusTrial) closedOutput(t *testing.T, outcome, want string) {
	t.Helper()
	s.answer(t, outcome)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close() // no reader is left before the process starts
	cmd, _, stderr := s.command(s.pin, guestStatusRecord)
	cmd.Stdout = w
	err = cmd.Run()
	w.Close()
	if cmd.ProcessState.ExitCode() != 1 || stderr.String() != want {
		t.Errorf("unexpected result: %v %q", err, stderr)
	}
	s.checkCall(t, true)
}

// terminated stops the CLI while its helper works.
func (s *guestStatusTrial) terminated(t *testing.T, want string) {
	t.Helper()
	s.answer(t, "interrupted")
	cmd, stdout, stderr := s.command(s.pin, guestStatusRecord)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for {
		if _, err := os.Lstat(s.seen); err == nil {
			break
		}
		if time.Since(start) > 20*time.Second {
			cmd.Process.Kill()
			t.Fatalf("the helper did not start: %v %q", cmd.Wait(), stderr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	start = time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Error(err)
	}
	err := cmd.Wait()
	if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != want {
		t.Errorf("unexpected result: %v %q %q", err, stdout, stderr)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Error("the helper never got the interrupt", elapsed)
	}
	s.checkCall(t, true)
}

// refuseAPIBundle ends a trial. An API build has another program beside
// its helper.
func (s *guestStatusTrial) refuseAPIBundle(t *testing.T, want string) {
	t.Helper()
	if err := os.Rename(filepath.Join(s.bundle, "status"), filepath.Join(s.bundle, "api")); err != nil {
		t.Fatal(err)
	}
	s.run(t, s.pin, guestStatusRecord, "", want)
	s.checkCall(t, false)
	acceptGuestStatus(t, s.root, s.base, readGuestPort(t, s.root, s.base))
}

func TestGuestStatusCreate(t *testing.T) {
	s := newGuestStatusTrial(t, guestStatusCreate, "create-status")
	for _, tc := range []struct {
		name, outcome, pin, input string
		out, stderr               string
		started                   bool
	}{
		{"stored", "stored", s.pin, guestStatusRecord, guestStatusStored, "", true},
		{"stored then failed", "stored then failed", s.pin, guestStatusRecord, "", guestStatusUnknown, true},
		{"padded", "padded", s.pin, guestStatusRecord, "", guestStatusUnknown, true},
		{"refused", "refused", s.pin, guestStatusRecord, "", guestStatusRefused, true},
		{"other error", "other", s.pin, guestStatusRecord, "", guestStatusUnknown, true},
		{"read answer", "verified", s.pin, guestStatusRecord, "", guestStatusUnknown, true},
		{"read refusal", "unverified", s.pin, guestStatusRecord, "", guestStatusUnknown, true},
		{"empty input", "stored", s.pin, "", "", guestStatusRefused, false},
		{"extra newline", "stored", s.pin, guestStatusRecord + "\n", "", guestStatusRefused, false},
		{"wrong digest", "stored", strings.Repeat("0", 64), guestStatusRecord, "", guestStatusRefused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.answer(t, tc.outcome)
			s.run(t, tc.pin, tc.input, tc.out, tc.stderr)
			s.checkCall(t, tc.started)
		})
	}
	t.Run("closed output", func(t *testing.T) {
		s.closedOutput(t, "stored", "stackfork: guest status record stored, but the result was not printed\n")
	})
	t.Run("terminated", func(t *testing.T) { s.terminated(t, guestStatusUnknown) })
	s.refuseAPIBundle(t, guestStatusRefused)
}

// Every failed read has the same message. It repeats nothing from the
// helper and gives no advice about the preparation.
func TestGuestStatusRead(t *testing.T) {
	s := newGuestStatusTrial(t, guestStatusRead, "read-status")

	// A read does not need the saved port, so keep it busy throughout.
	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", readGuestPort(t, s.root, s.base)))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	for _, tc := range []struct {
		name, outcome, pin, input string
		out, stderr               string
		started                   bool
	}{
		{"verified", "verified", s.pin, guestStatusRecord, guestStatusVerified, "", true},
		{"repeated", "verified", s.pin, guestStatusRecord, guestStatusVerified, "", true},
		{"padded", "padded read", s.pin, guestStatusRecord, "", guestStatusUnverified, true},
		{"not verified", "unverified", s.pin, guestStatusRecord, "", guestStatusUnverified, true},
		{"other error", "other", s.pin, guestStatusRecord, "", guestStatusUnverified, true},
		{"older helper", "older", s.pin, guestStatusRecord, "", guestStatusUnverified, true},
		{"create answer", "stored", s.pin, guestStatusRecord, "", guestStatusUnverified, true},
		{"create refusal", "refused", s.pin, guestStatusRecord, "", guestStatusUnverified, true},
		{"empty input", "verified", s.pin, "", "", guestStatusUnverified, false},
		{"extra newline", "verified", s.pin, guestStatusRecord + "\n", "", guestStatusUnverified, false},
		{"wrong digest", "verified", strings.Repeat("0", 64), guestStatusRecord, "", guestStatusUnverified, false},
		{"after a refusal", "verified", s.pin, guestStatusRecord, guestStatusVerified, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.answer(t, tc.outcome)
			s.run(t, tc.pin, tc.input, tc.out, tc.stderr)
			s.checkCall(t, tc.started)
		})
	}

	// Correct the file and the same preparation can be read again.
	project, err := identity.ProjectName(s.root, "main")
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"changed checkout": filepath.Join(s.root, "compose.yaml"),
		"damaged manifest": filepath.Join(s.base, project, "manifest.json"),
	} {
		t.Run(name, func(t *testing.T) {
			s.answer(t, "verified")
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeGuestFile(t, path, append(bytes.Clone(original), '\n'))
			s.tree = guestTree(t, s.root, s.base, s.home)
			s.run(t, s.pin, guestStatusRecord, "", guestStatusUnverified)
			s.checkCall(t, false)

			writeGuestFile(t, path, original)
			s.tree = guestTree(t, s.root, s.base, s.home)
			s.run(t, s.pin, guestStatusRecord, guestStatusVerified, "")
			s.checkCall(t, true)
		})
	}

	t.Run("closed output", func(t *testing.T) {
		s.closedOutput(t, "verified", "stackfork: guest status record verified, but the result was not printed\n")
	})

	t.Run("kept copy", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory permissions")
		}
		s.answer(t, "kept copy")
		s.run(t, s.pin, guestStatusRecord, "", "stackfork: guest status record verified, but the private helper copy was not removed\n")
		dir := s.checkStarted(t)
		if dir == "" {
			return
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal("the message needs a copy that is still there", err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("terminated", func(t *testing.T) { s.terminated(t, guestStatusUnverified) })

	t.Run("interrupted input", func(t *testing.T) {
		s.answer(t, "verified")
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close() // the record never gets its EOF
		if _, err := w.WriteString(guestStatusRecord); err != nil {
			t.Fatal(err)
		}
		cmd, stdout, stderr := s.command(s.pin, "")
		cmd.Stdin = r
		// The CLI inherits an ignored interrupt from this shell until it
		// starts to catch it, so an early one cannot end it. Repeat the
		// interrupt until the CLI exits.
		ready := filepath.Join(s.inputs, "ready")
		cmd.Args = append([]string{"/bin/sh", "-c", `trap '' INT; : >"$0"; exec "$@"`, ready, cmd.Path}, cmd.Args[1:]...)
		cmd.Path = "/bin/sh"
		start := time.Now()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exit := make(chan error, 1)
		go func() { exit <- cmd.Wait() }()
		for running := true; running; {
			select {
			case err = <-exit:
				running = false
			case <-time.After(10 * time.Millisecond):
				if _, err := os.Lstat(ready); err == nil {
					cmd.Process.Signal(os.Interrupt)
				}
			}
		}
		if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != guestStatusUnverified {
			t.Errorf("unexpected result: %v %q %q", err, stdout, stderr)
		}
		// Without the interrupt the input limit takes five seconds.
		if elapsed := time.Since(start); elapsed >= 5*time.Second {
			t.Error("the interrupt did not end the input", elapsed)
		}
		s.checkCall(t, false)
	})

	s.refuseAPIBundle(t, guestStatusUnverified)
}

// guestSession is one CLI process that serves. Its stdout is private, so no
// failure prints what came out of it.
type guestSession struct {
	cmd    *exec.Cmd
	out    *os.File // the only reader of stdout
	stderr *bytes.Buffer
}

// open starts the CLI with w as its stdout and closes this copy of w.
func (s *guestStatusTrial) open(t *testing.T, r, w *os.File) *guestSession {
	t.Helper()
	cmd, _, stderr := s.command(s.pin, guestStatusRecord)
	cmd.Stdout = w
	if err := errors.Join(cmd.Start(), w.Close()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return &guestSession{cmd: cmd, out: r, stderr: stderr}
}

// published reads the URL line while the CLI runs.
func (p *guestSession) published(t *testing.T, port int) string {
	t.Helper()
	if err := p.out.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 0, 128)
	for len(line) < cap(line) && !bytes.HasSuffix(line, []byte("\n")) {
		n, err := p.out.Read(line[len(line):cap(line)])
		line = line[:len(line)+n]
		if err != nil {
			t.Fatal("no publication", len(line), err)
		}
	}
	if !regexp.MustCompile(fmt.Sprintf(`^http://127\.0\.0\.1:%d/[0-9a-f]{32}\n$`, port)).Match(line) {
		t.Fatal("unexpected publication", len(line))
	}
	return strings.TrimSuffix(string(line), "\n")
}

// visitGuest hides the error of a failed request, which has the URL.
func visitGuest(t *testing.T, url string) {
	t.Helper()
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal("the visit failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != guestStatusVerified {
		t.Fatal("unexpected reply", resp.StatusCode, len(body), err)
	}
}

// finish waits for the CLI and requires its error text. An empty one means
// success. It returns how long the CLI still ran.
func (p *guestSession) finish(t *testing.T, want string) time.Duration {
	t.Helper()
	start := time.Now()
	p.cmd.Wait()
	code := 1
	if want == "" {
		code = 0
	}
	if p.cmd.ProcessState.ExitCode() != code || p.stderr.String() != want {
		t.Errorf("unexpected result: %v, %d bytes of diagnostics", p.cmd.ProcessState, p.stderr.Len())
	}
	return time.Since(start)
}

// rest requires exactly this output up to the end of the pipe.
func (p *guestSession) rest(t *testing.T, want string) {
	t.Helper()
	if err := p.out.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(p.out); err != nil || string(data) != want {
		t.Errorf("unexpected output: %d bytes, want %d, %v", len(data), len(want), err)
	}
}

func guestPipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		w.Close()
	})
	return r, w
}

// fullGuestPipe has room for exactly gap more bytes. It returns the number
// of zeros in the pipe.
func fullGuestPipe(t *testing.T, gap int) (r, w *os.File, zeros int) {
	t.Helper()
	r, w = guestPipe(t)
	if err := w.SetWriteDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	zeros, err := w.Write(make([]byte, 1<<20))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the pipe did not fill", zeros, err)
	}
	if err := w.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, make([]byte, gap)); err != nil {
		t.Fatal(err)
	}
	return r, w, zeros - gap
}

func TestGuestStatusServe(t *testing.T) {
	s := newGuestStatusTrial(t, guestStatusServe, "serve-status-owned")
	port := readGuestPort(t, s.root, s.base)
	url := fmt.Sprintf("http://127.0.0.1:%d%s\n", port, guestStatusPath)

	// The helper reports success only after two replies, so this passes only
	// if the URL leaves the CLI while the helper runs.
	served := func(t *testing.T) {
		t.Helper()
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		target := p.published(t, port)
		visitGuest(t, target)
		visitGuest(t, target)
		p.rest(t, guestStatusServed)
		p.finish(t, "")
		s.checkCall(t, true)
	}
	t.Run("served", served)

	for _, tc := range []struct {
		name, outcome, pin, input string
		out, stderr               string
		started                   bool
	}{
		{"complete", "unvisited", s.pin, guestStatusRecord, url + guestStatusServed, "", true},
		{"only the URL", "only URL", s.pin, guestStatusRecord, url, guestStatusUnserved, true},
		{"padded", "padded serve", s.pin, guestStatusRecord, url, guestStatusUnserved, true},
		{"diagnostics", "noisy serve", s.pin, guestStatusRecord, url, guestStatusUnserved, true},
		{"failed exit", "failed serve", s.pin, guestStatusRecord, url, guestStatusUnserved, true},
		{"not served", "unserved", s.pin, guestStatusRecord, "", guestStatusUnserved, true},
		{"busy port", "busy port", s.pin, guestStatusRecord, "", guestStatusPortBusy, true},
		{"busy port after the URL", "busy port after URL", s.pin, guestStatusRecord, url, guestStatusUnserved, true},
		{"other error", "other", s.pin, guestStatusRecord, "", guestStatusUnserved, true},
		{"older helper", "older", s.pin, guestStatusRecord, "", guestStatusUnserved, true},
		{"read answer", "verified", s.pin, guestStatusRecord, "", guestStatusUnserved, true},
		{"empty input", "unvisited", s.pin, "", "", guestStatusUnserved, false},
		{"extra newline", "unvisited", s.pin, guestStatusRecord + "\n", "", guestStatusUnserved, false},
		{"wrong digest", "unvisited", strings.Repeat("0", 64), guestStatusRecord, "", guestStatusUnserved, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.answer(t, tc.outcome)
			s.serveOnce(t, tc.pin, tc.input, tc.out, tc.stderr)
			s.checkCall(t, tc.started)
		})
	}

	// This helper would wait for 30 seconds.
	t.Run("wrong port", func(t *testing.T) {
		s.answer(t, "wrong port")
		start := time.Now()
		s.serveOnce(t, s.pin, guestStatusRecord, "", guestStatusUnserved)
		if elapsed := time.Since(start); elapsed > 20*time.Second {
			t.Error("the wrong URL did not end the helper", elapsed)
		}
		s.checkCall(t, true)
	})

	// Only the first helper confirms the visits. The last one prints no URL.
	for _, tc := range []struct{ name, outcome, out, stderr string }{
		{"kept copy", "kept serve", url, "stackfork: guest status record verified on two visits, but the private helper copy was not removed\n"},
		{"kept copy after a failure", "kept failed serve", url, "stackfork: guest status record not served, and the private helper copy was not removed\n"},
		{"kept copy after a busy port", "kept busy port", "", "stackfork: guest status record not served, and the private helper copy was not removed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores directory permissions")
			}
			s.answer(t, tc.outcome)
			s.serveOnce(t, s.pin, guestStatusRecord, tc.out, tc.stderr)
			dir := s.checkStarted(t)
			if dir == "" {
				return
			}
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal("the message needs a copy that is still there", err)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("terminated before the URL", func(t *testing.T) { s.terminated(t, guestStatusUnserved) })

	// In the next three cases the helper waits for visits until the CLI stops
	// it. A helper that stays would keep the port from the next session.
	t.Run("terminated between visits", func(t *testing.T) {
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		visitGuest(t, p.published(t, port))
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if elapsed := p.finish(t, guestStatusUnserved); elapsed > 5*time.Second {
			t.Error("the helper never got the interrupt", elapsed)
		}
		p.rest(t, "")
		s.checkCall(t, true)
	})

	t.Run("closed output", func(t *testing.T) {
		s.answer(t, "served")
		r, w := guestPipe(t)
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		if elapsed := s.open(t, r, w).finish(t, guestStatusUnserved); elapsed > 20*time.Second {
			t.Error("the failed write did not end the helper", elapsed)
		}
		s.checkCall(t, true)
	})

	t.Run("blocked output", func(t *testing.T) {
		s.answer(t, "served")
		r, w, zeros := fullGuestPipe(t, 0)
		p := s.open(t, r, w)
		if elapsed := p.finish(t, guestStatusUnserved); elapsed > 20*time.Second {
			t.Error("the blocked write kept the helper", elapsed)
		}
		s.checkCall(t, true)
		p.rest(t, strings.Repeat("\x00", zeros))
	})

	t.Run("reader closed after the URL", func(t *testing.T) {
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		target := p.published(t, port)
		if err := p.out.Close(); err != nil {
			t.Fatal(err)
		}
		visitGuest(t, target)
		visitGuest(t, target)
		p.finish(t, guestStatusUnprinted)
		s.checkCall(t, true)
	})

	t.Run("blocked result", func(t *testing.T) {
		s.answer(t, "unvisited")
		r, w, zeros := fullGuestPipe(t, len(url))
		p := s.open(t, r, w)
		if elapsed := p.finish(t, guestStatusUnprinted); elapsed > 20*time.Second {
			t.Error("the blocked write kept the CLI", elapsed)
		}
		s.checkCall(t, true)
		p.rest(t, strings.Repeat("\x00", zeros)+url)
	})

	// A killed CLI cannot interrupt its helper or remove the private copy.
	t.Run("killed between visits", func(t *testing.T) {
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		visitGuest(t, p.published(t, port))
		dir := s.checkStarted(t)
		if dir == "" {
			t.Fatal("the helper ran outside a private copy")
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		helper, err := os.FindProcess(s.pid)
		if err != nil {
			t.Fatal(err)
		}
		defer helper.Release()
		if err := helper.Signal(syscall.Signal(0)); err != nil {
			t.Fatal("the helper did not wait for the second visit", err)
		}
		if err := p.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		p.cmd.Wait()
		// On its own this helper would wait for 30 seconds.
		for start := time.Now(); !errors.Is(helper.Signal(syscall.Signal(0)), os.ErrProcessDone); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatal("the helper outlived the CLI")
			}
		}
		p.rest(t, "")
		ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal("the port is still taken", err)
		}
		ln.Close()
		if _, err := os.Lstat(dir); err != nil {
			t.Error("something removed the copy of a killed CLI", err)
		}
	})

	t.Run("served again", served)

	s.answer(t, "unvisited")
	s.refuseAPIBundle(t, guestStatusUnserved)
}

// The CLI asks its helper for the chosen number of visits and accepts no
// other result.
func TestGuestStatusServeVisits(t *testing.T) {
	s := newGuestStatusTrial(t, guestStatusServe, "serve-status-owned")
	port := readGuestPort(t, s.root, s.base)
	url := fmt.Sprintf("http://127.0.0.1:%d%s\n", port, guestStatusPath)

	for _, tc := range []struct{ visits, words string }{
		{"1", "one visit"}, {"2", "two visits"}, {"3", "3 visits"}, {"8", "8 visits"},
	} {
		served := "status record verified on " + tc.words + "\n"
		t.Run("served "+tc.visits, func(t *testing.T) {
			s.visits = tc.visits
			s.answer(t, "served")
			r, w := guestPipe(t)
			p := s.open(t, r, w)
			target := p.published(t, port)
			for range tc.visits[0] - '0' {
				visitGuest(t, target)
			}
			p.rest(t, served)
			p.finish(t, "")
			s.checkCall(t, true)
		})
		// An older helper knows only the default.
		older := [2]string{"", guestStatusUnserved}
		if tc.visits == "2" {
			older = [2]string{url + served, ""}
		}
		for _, call := range []struct{ outcome, out, stderr string }{
			{"unvisited", url + served, ""},
			{"one more", url, guestStatusUnserved},
			{"one less", url, guestStatusUnserved},
			{"failed serve", url, guestStatusUnserved},
			{"busy port", "", guestStatusPortBusy},
			{"older owned", older[0], older[1]},
		} {
			t.Run(call.outcome+" "+tc.visits, func(t *testing.T) {
				s.visits = tc.visits
				s.answer(t, call.outcome)
				s.serveOnce(t, s.pin, guestStatusRecord, call.out, call.stderr)
				s.checkCall(t, true)
			})
		}

		t.Run("blocked result "+tc.visits, func(t *testing.T) {
			s.visits = tc.visits
			s.answer(t, "unvisited")
			r, w, zeros := fullGuestPipe(t, len(url))
			p := s.open(t, r, w)
			p.finish(t, "stackfork: guest status record verified on "+tc.words+", but the result was not printed\n")
			s.checkCall(t, true)
			p.rest(t, strings.Repeat("\x00", zeros)+url)
		})

		t.Run("kept copy "+tc.visits, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores directory permissions")
			}
			s.visits = tc.visits
			s.answer(t, "kept serve")
			s.serveOnce(t, s.pin, guestStatusRecord, url, "stackfork: guest status record verified on "+tc.words+", but the private helper copy was not removed\n")
			dir := s.checkStarted(t)
			if dir == "" {
				return
			}
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal("the message needs a copy that is still there", err)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		})
	}

	// A helper that ignores the number confirms only its own two visits.
	t.Run("always two", func(t *testing.T) {
		s.visits = "3"
		s.answer(t, "always two")
		s.serveOnce(t, s.pin, guestStatusRecord, url, guestStatusUnserved)
		s.checkCall(t, true)
	})

	// Two good visits of three confirm nothing.
	t.Run("terminated before the last visit", func(t *testing.T) {
		s.visits = "3"
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		target := p.published(t, port)
		visitGuest(t, target)
		visitGuest(t, target)
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if elapsed := p.finish(t, guestStatusUnserved); elapsed > 5*time.Second {
			t.Error("the helper never got the interrupt", elapsed)
		}
		p.rest(t, "")
		s.checkCall(t, true)
	})
}

// A wait adds one flag to the call of the helper. An older helper refuses it,
// and the CLI must not start that helper again without the flag.
func TestGuestStatusServeWaitPort(t *testing.T) {
	s := newGuestStatusTrial(t, guestStatusServe, "serve-status-owned")
	port := readGuestPort(t, s.root, s.base)
	url := fmt.Sprintf("http://127.0.0.1:%d%s\n", port, guestStatusPath)

	for _, tc := range []struct{ name, visits, served string }{
		{"default", "", guestStatusServed},
		{"two visits", "2", guestStatusServed},
		{"three visits", "3", "status record verified on 3 visits\n"},
	} {
		s.visits = tc.visits
		for _, call := range []struct {
			name, outcome string
			waitPort      bool
			out, stderr   string
		}{
			{"served", "unvisited", true, url + tc.served, ""},
			{"busy port", "busy port", true, "", guestStatusPortBusy},
			{"not served", "unserved", true, "", guestStatusUnserved},
			{"older helper", "older visits", true, "", guestStatusUnserved},
			{"older helper without a wait", "older visits", false, url + tc.served, ""},
			{"oldest helper", "older owned", true, "", guestStatusUnserved},
		} {
			t.Run(tc.name+"/"+call.name, func(t *testing.T) {
				s.waitPort = call.waitPort
				s.answer(t, call.outcome)
				s.serveOnce(t, s.pin, guestStatusRecord, call.out, call.stderr)
				s.checkCall(t, true)
			})
		}
	}

	s.visits, s.waitPort = "1", true
	t.Run("visited", func(t *testing.T) {
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		visitGuest(t, p.published(t, port))
		p.rest(t, "status record verified on one visit\n")
		p.finish(t, "")
		s.checkCall(t, true)
	})
	t.Run("terminated before the URL", func(t *testing.T) { s.terminated(t, guestStatusUnserved) })
}

// A warm session has its own flag and no other result. The CLI never starts an
// older helper again without the flag. A failed end of a guest fails the
// session, although the client has its replies by then.
func TestGuestStatusServeWarm(t *testing.T) {
	s := newGuestStatusTrial(t, guestStatusServe, "serve-status-owned")
	port := readGuestPort(t, s.root, s.base)
	url := fmt.Sprintf("http://127.0.0.1:%d%s\n", port, guestStatusPath)

	for _, tc := range []struct {
		name, visits, served string
		waitPort             bool
	}{
		{"default", "", guestStatusServed, false},
		{"three visits", "3", "status record verified on 3 visits\n", false},
		{"three visits with a wait", "3", "status record verified on 3 visits\n", true},
	} {
		s.visits, s.waitPort = tc.visits, tc.waitPort
		for _, call := range []struct {
			name, outcome string
			warm          bool
			out, stderr   string
		}{
			{"served", "unvisited", true, url + tc.served, ""},
			{"busy port", "busy port", true, "", guestStatusPortBusy},
			{"not served", "unserved", true, "", guestStatusUnserved},
			{"failed end", "failed serve", true, url, guestStatusUnserved},
			{"older helper", "older wait", true, "", guestStatusUnserved},
			{"older helper without the option", "older wait", false, url + tc.served, ""},
			{"oldest helper", "older owned", true, "", guestStatusUnserved},
		} {
			t.Run(tc.name+"/"+call.name, func(t *testing.T) {
				s.warm = call.warm
				s.answer(t, call.outcome)
				s.serveOnce(t, s.pin, guestStatusRecord, call.out, call.stderr)
				s.checkCall(t, true)
			})
		}
	}

	s.visits, s.waitPort, s.warm = "3", false, true
	t.Run("visited", func(t *testing.T) {
		s.answer(t, "served")
		r, w := guestPipe(t)
		p := s.open(t, r, w)
		target := p.published(t, port)
		for range 3 {
			visitGuest(t, target)
		}
		p.rest(t, "status record verified on 3 visits\n")
		p.finish(t, "")
		s.checkCall(t, true)
	})
	t.Run("terminated before the URL", func(t *testing.T) { s.terminated(t, guestStatusUnserved) })
}

// serveOnce runs a call whose helper needs no visit. Unlike run, it reports
// only sizes.
func (s *guestStatusTrial) serveOnce(t *testing.T, pin, input, wantOut, wantErr string) {
	t.Helper()
	cmd, stdout, stderr := s.command(pin, input)
	cmd.Run()
	code := 1
	if wantErr == "" {
		code = 0
	}
	if cmd.ProcessState.ExitCode() != code || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Errorf("unexpected result: %v, %d bytes of output, %d of diagnostics", cmd.ProcessState, stdout.Len(), stderr.Len())
	}
}

func readGuestPort(t *testing.T, root, base string) int {
	t.Helper()
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := readGuestState(t, filepath.Join(base, project))
	return m.Ports[0].Host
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
