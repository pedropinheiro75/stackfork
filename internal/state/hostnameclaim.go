package state

import (
	"os"
	"path/filepath"
	"strings"
)

// hostnameClaim is the file where a prepare says which address it chose, until its manifest
// has it. It counts only while the prepare holds the lock of the environment: a process
// that died claims nothing.
const hostnameClaim = "hostname.claim"

// ClaimHostname runs choose while no other prepare does, and claims what it chose for the
// environment in instanceDir, whose lock the caller holds. Without it two prepares at the
// same time find the same address free. release ends the claim, once the manifest has the
// address.
func ClaimHostname(base, instanceDir string, choose func() (string, error)) (name string, release func(), err error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, err
	}
	lock, err := AcquireLock(filepath.Join(base, "hostnames.lock"))
	if err != nil {
		return "", nil, err
	}
	defer lock.Release()
	if name, err = choose(); err != nil {
		return "", nil, err
	}
	path := filepath.Join(instanceDir, hostnameClaim)
	if err := os.WriteFile(path, []byte(name+"\n"), 0o600); err != nil {
		return "", nil, err
	}
	return name, func() { os.Remove(path) }, nil //nolint:errcheck // a claim without its lock counts for nothing
}

// ClaimedHostname says that a prepare of another project under base has claimed name right
// now. Who also reads the manifests does that after this: a claim ends when the manifest is
// there.
func ClaimedHostname(base, prefix, project, name string) bool {
	claims, _ := filepath.Glob(filepath.Join(base, prefix+"-*", hostnameClaim)) //nolint:errcheck // the pattern is well formed
	for _, c := range claims {
		dir := filepath.Dir(c)
		if filepath.Base(dir) == project || !Held(filepath.Join(dir, ".lock")) {
			continue
		}
		if b, err := os.ReadFile(c); err == nil && strings.TrimSpace(string(b)) == name {
			return true
		}
	}
	return false
}
