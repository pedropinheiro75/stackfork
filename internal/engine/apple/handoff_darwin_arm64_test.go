//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// This test is the only checkout case that needs a real local daemon.
// Keep Docker access out of both existing engine test modes.
func TestTrustedHandoff(t *testing.T) {
	socket := os.Getenv("STACKFORK_HANDOFF_SOCKET")
	st, err := os.Stat(socket)
	if os.Getenv("STACKFORK_LIVE") != "1" || !filepath.IsAbs(socket) || err != nil || st.Mode()&os.ModeSocket == 0 {
		t.Fatal("set STACKFORK_LIVE=1 and STACKFORK_HANDOFF_SOCKET to an absolute local Docker socket path")
	}
	if !filepath.IsAbs(os.Getenv("STACKFORK_VM_MKE2FS")) || os.Getenv("STACKFORK_VM_INPUTS") == "" {
		t.Fatal("set the guest kernel and disk test inputs")
	}
	// Verify the pinned guest program before creating any Docker resources.
	packApplication(t, t.TempDir())
	program := dockerProgram(t)
	for _, name := range []string{"recover", "wrong-owner", "foreground", "foreground-refusal", "foreground-changed", "foreground-recover", "foreground-manual", "foreground-reads", "foreground-session", "foreground-renew", "foreground-checkpoint", "foreground-cancel", "foreground-cancel-recovery", "foreground-status", "foreground-shared-status"} {
		t.Run(name, func(t *testing.T) {
			f := newCheckout(t)
			project, err := identity.ProjectName(f.root, "main")
			if err != nil {
				t.Fatal(err)
			}
			c := liveCheckout{checkoutFixture: f, endpoint: "unix://" + socket, project: project}
			c.handoff(t, program, name)
		})
	}
}

const dockerService = `services:
  api:
    image: %s
    pull_policy: never
    user: "1001:1001"
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    cpus: 0.5
    mem_limit: 64m
    pids_limit: 32
    labels:
      io.stackfork.handoff: "%s"
    ports: ["127.0.0.1::18080"]
    volumes: ["data:/data"]
volumes:
  data:
    labels:
      io.stackfork.handoff: "%s"
`

func (c liveCheckout) handoff(t *testing.T, program []byte, mode string) {
	refuse := mode == "wrong-owner" || mode == "foreground-refusal"
	var status *statusHandoff
	shared := mode == "foreground-shared-status"
	if shared {
		program = compileStatus(t, "apple/testdata/dockerstatus", "main.go")
	}
	if shared || mode == "foreground-status" {
		// Docker reads only docker.yaml. The guest source must be in place
		// before the first launch and stay the same until the end.
		status = c.newStatusHandoff(t)
	}
	owner := rand.Text()
	path := "/" + rand.Text()
	image := "local.invalid/" + c.project + ":handoff"
	volume := c.project + "_data"
	network := c.project + "_default"
	label := "label=io.stackfork.handoff=" + owner
	project := "label=com.docker.compose.project=" + c.project
	switch c.docker(t, "info", "--format", "{{.OSType}}/{{.Architecture}}") {
	case "linux/aarch64", "linux/arm64":
	default:
		t.Fatal("expected a local Linux arm64 daemon")
	}
	if c.docker(t, "ps", "-aq", "--filter", project) != "" || c.docker(t, "image", "ls", "-q", image) != "" ||
		c.docker(t, "volume", "ls", "-q", "--filter", "name="+volume) != "" || c.docker(t, "network", "ls", "-q", "--filter", "name="+network) != "" {
		t.Fatal("disposable project already in use")
	}
	t.Log("new disposable project", c.project)
	imageID := c.run(t, dockerRoot(t, program, path), "docker", "image", "import", "--change", "USER 1001:1001", "--change", `ENTRYPOINT ["/api"]`, "-", image)
	checkImage := func() {
		if !strings.HasPrefix(imageID, "sha256:") || c.docker(t, "image", "inspect", "--format", "{{.Id}}", image) != imageID {
			t.Fatal("unexpected test image")
		}
	}
	checkImage()
	t.Log("Docker image", imageID)
	t.Cleanup(func() {
		checkImage()
		c.docker(t, "image", "rm", image)
		if c.docker(t, "image", "ls", "-q", image) != "" {
			t.Error("test image still present")
		}
	})
	// Independent cleanups also cover a failing CLI, partial launch or VM.
	t.Cleanup(func() {
		if c.docker(t, "volume", "ls", "-q", "--filter", label) == volume {
			c.docker(t, "volume", "rm", volume)
		}
	})
	t.Cleanup(func() {
		for _, id := range strings.Fields(c.docker(t, "network", "ls", "-q", "--no-trunc", "--filter", label)) {
			c.docker(t, "network", "rm", id)
		}
	})
	containers := func() string { return c.docker(t, "ps", "-aq", "--no-trunc", "--filter", label, "--filter", project) }
	t.Cleanup(func() {
		for _, id := range strings.Fields(containers()) {
			c.docker(t, "rm", "-f", id)
		}
	})
	source := fmt.Sprintf(dockerService, image, owner, owner)
	compose := filepath.Join(c.root, "docker.yaml")
	writeTrialFile(t, compose, []byte(source))
	base := filepath.Join(c.dir, "stable")
	prepare := func() state.PortAlloc {
		checkImage()
		return c.prepareDocker(t, base, source)
	}
	port := prepare()
	addr := proxy.HostTarget("host", port.Host)
	up := func() string {
		var b [2]byte
		rand.Read(b[:])
		c.docker(t, "network", "create", "--label", strings.TrimPrefix(label, "label="), "--label", strings.TrimPrefix(project, "label="),
			"--label", "com.docker.compose.network=default", "--subnet", fmt.Sprintf("10.%d.%d.0/29", b[0], b[1]), network)
		checkImage()
		c.sf(t, "up", "--wait-timeout", "35")
		id := containers()
		if len(id) != 64 || c.docker(t, "inspect", "-f", "{{.Image}} {{.State.Running}}", id) != imageID+" true" ||
			c.docker(t, "port", id, "18080/tcp") != addr || c.docker(t, "volume", "ls", "-q", "--filter", label) != volume {
			t.Fatal("unexpected running application")
		}
		return id
	}
	volumeID := func() string {
		return c.docker(t, "volume", "inspect", "-f", `{{index .Labels "io.stackfork.handoff"}} {{.CreatedAt}}`, volume)
	}
	first := up()
	original := volumeID()
	startedAt := func(id string) string { return c.docker(t, "inspect", "-f", "{{.State.StartedAt}}", id) }
	before := startedAt(first)
	url := "http://" + addr + path
	var token [16]byte
	rand.Read(token[:])
	value := hex.EncodeToString(token[:])
	request := valueRequest
	conflict := strings.Repeat("f", 32)
	if shared {
		request = statusRequest
		value = status.encode(t)
		// A valid claim for the same build with a different result.
		conflict = "0102" + value[4:]
		t.Log("the CLI encoded the fixture build for Docker")
	}
	request(t, url, "GET", "", http.StatusNotFound, "")
	request(t, url, "PUT", "short", http.StatusBadRequest, "")
	request(t, url, "PUT", value, http.StatusOK, value)
	request(t, url, "PUT", conflict, http.StatusConflict, "")
	c.sf(t, "restart", "api")
	if containers() != first || before == "" || startedAt(first) == before {
		t.Fatal("expected the original service to restart")
	}
	acknowledged := request(t, url, "GET", "", http.StatusOK, value)
	t.Log("confirmed Docker value after restart on", addr)
	c.sf(t, "down")
	if containers() != "" || volumeID() != original {
		t.Fatal("expected detached Docker volume")
	}
	transfer := valueTransfer{project: c.project, port: port, value: acknowledged}
	if refuse {
		transfer.project += "-other"
	}
	// Finish all guest cleanups before attempting the explicit Docker return.
	t.Run("guest", func(t *testing.T) {
		switch mode {
		case "foreground", "foreground-refusal", "foreground-changed", "foreground-recover", "foreground-manual", "foreground-reads", "foreground-session", "foreground-renew", "foreground-checkpoint", "foreground-cancel", "foreground-cancel-recovery":
			runForegroundCycle(t, c.checkoutFixture, buildCycleBundle(t), mode, &transfer)
			return
		case "foreground-status":
			// This guest gets nothing from Docker, not even the value.
			entry := status.encode(t)
			t.Log("the CLI encoded the fixture build")
			status.trial(t, port.Host, entry)
			return
		case "foreground-shared-status":
			t.Log("using the build record read from Docker after restart")
			status.trial(t, port.Host, acknowledged)
			return
		case "recover", "wrong-owner":
			// These two cases use the test harness and host proxy.
		default:
			t.Fatal("unknown handoff trial", mode)
		}
		err := checkStable(t, c.root, base, c.stableCommand, &transfer)
		if refuse {
			if !errors.Is(err, composeplan.ErrIdentity) {
				t.Fatal("expected a refused handoff", err)
			}
			t.Log("refused foreign project before launch")
		} else if err != nil {
			t.Fatal(err)
		}
	})
	if status != nil || mode == "foreground-cancel-recovery" {
		// The guest must not have started, attached or created anything here.
		if c.docker(t, "ps", "-aq", "--filter", project) != "" || c.docker(t, "ps", "-aq", "--filter", "volume="+volume) != "" ||
			c.docker(t, "network", "ls", "-q", "--filter", project) != "" || volumeID() != original {
			t.Fatal("Docker resources changed during the guest trial")
		}
		t.Log("Docker stayed down and its volume detached during the guest trial")
	}
	if prepare() != port || volumeID() != original {
		t.Fatal("rollback changed volume or allocation")
	}
	second := up()
	if second == first || volumeID() != original {
		t.Fatal("expected fresh service on original Docker volume")
	}
	request(t, url, "GET", "", http.StatusOK, value)
	t.Log("fresh Docker service returned the original value on", addr)
	if status != nil {
		before := startedAt(second)
		t.Run("guest-again", status.again)
		if containers() != second || startedAt(second) != before || volumeID() != original {
			t.Fatal("the last guest verification changed the Docker service")
		}
		request(t, url, "GET", "", http.StatusOK, value)
		t.Log("Docker service kept running with the original value")
	}
	c.sf(t, "down", "--volumes")
	if containers() != "" || c.docker(t, "volume", "ls", "-q", "--filter", label) != "" || c.docker(t, "network", "ls", "-q", "--filter", label) != "" {
		t.Fatal("Docker resources still present")
	}
}

func (c liveCheckout) prepareDocker(t *testing.T, base, source string) state.PortAlloc {
	t.Helper()
	dir := filepath.Join(base, c.project)
	compose := filepath.Join(c.root, "docker.yaml")
	data, err := os.ReadFile(compose)
	if err != nil || string(data) != source {
		t.Fatal("changed Docker source")
	}
	c.sf(t, "prepare", "--hostname", stableHost, "-f", "docker.yaml")
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil || m == nil || m.Root != c.root || m.Branch != "main" || m.Project != c.project || m.Hostname != stableHost || m.EnvFile != nil ||
		len(m.ResolvedSecrets())+len(m.HostProcs)+len(m.Routes)+len(m.HostPorts) != 0 || len(m.Files) != 1 || m.Files[0] != compose || len(m.Inputs) != 1 || m.Inputs[compose] != digest(data) || len(m.Ports) != 1 {
		t.Fatal("unexpected Docker checkout")
	}
	snapshot, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	p := m.Ports[0]
	if err != nil || digest(snapshot) != m.ConfigSHA256 || p.Service != "api" || p.Target != 18080 || p.Host < ports.DefaultStart || p.Host > stablePortEnd {
		t.Fatal("unexpected prepared Docker service")
	}
	return p
}

func valueRequest(t *testing.T, target, method, body string, status int, want string) string {
	t.Helper()
	got := dockerRequest(t, target, method, body, "", status, 32)
	if string(got) != want {
		t.Fatal("unexpected value response length or content", len(got))
	}
	return string(got)
}

func dockerRequest(t *testing.T, target, method, body, challenge string, status int, limit int64) []byte {
	t.Helper()
	client := http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal("invalid value request")
	}
	if challenge != "" {
		req.Header.Set("X-Challenge", challenge)
	}
	response, err := client.Do(req)
	if err != nil {
		// A client error can include the private URL.
		t.Fatal("value request failed")
	}
	defer response.Body.Close()
	got, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || response.StatusCode != status || int64(len(got)) > limit {
		t.Fatal("unexpected value response", response.StatusCode, len(got))
	}
	return got
}
