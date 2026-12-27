package testsupport

import (
	"os"
	"testing"
)

// Main is every test package's TestMain body: it points the config and state
// dirs at a throwaway directory (never the developer's ~/.config/stackfork, whose scan
// roots can hold hundreds of repos) and the shared proxy at a container name
// that cannot exist (never the real stackfork-proxy), then runs the tests.
// Without STACKFORK_LIVE=1 no test reaches a Docker daemon: a dashboard makes a
// container there to measure the disk.
// A test that wants one of them sets its own with t.Setenv.
//
//	func TestMain(m *testing.M) { os.Exit(testsupport.Main(m)) }
func Main(m *testing.M) int {
	dir, err := os.MkdirTemp("", "stackfork-test-config-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	os.Setenv("STACKFORK_CONFIG_DIR", dir)
	os.Setenv("STACKFORK_STATE_HOME", dir) // never the real ~/.local/state
	os.Setenv("STACKFORK_PROXY_NAME", "sf-proxy-test-isolated")
	if !live() {
		os.Setenv("DOCKER_HOST", noDaemon)
		os.Unsetenv("DOCKER_CONTEXT") // it goes before the host
	}
	return m.Run()
}

const noDaemon = "unix:///stackfork-tests-have-no-docker.sock"

func live() bool { return os.Getenv("STACKFORK_LIVE") == "1" }

// Isolated reports whether Main's isolation is active, for a guard test.
func Isolated() bool {
	return os.Getenv("STACKFORK_CONFIG_DIR") != "" && os.Getenv("STACKFORK_STATE_HOME") != "" && os.Getenv("STACKFORK_PROXY_NAME") != "" && os.Getenv("STACKFORK_PROXY_NAME") != "stackfork-proxy" &&
		(live() || os.Getenv("DOCKER_HOST") == noDaemon && os.Getenv("DOCKER_CONTEXT") == "")
}
