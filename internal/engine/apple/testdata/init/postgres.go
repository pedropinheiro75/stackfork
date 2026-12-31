package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"syscall"
)

// Check the files as the job's unprivileged user before reporting readiness.
func checkPostgresFiles() {
	for _, dir := range []string{"/", "/usr", "/lib", "/bin", "/etc"} {
		var st syscall.Statfs_t
		check(syscall.Statfs(dir, &st))
		required := int64(syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV)
		if dir != "/" {
			required |= syscall.MS_NOEXEC
		}
		if st.Flags&required != required {
			panic("unexpected PostgreSQL mount flags")
		}
	}
	for name, want := range map[string]string{
		"/etc/passwd": "postgres:x:1001:1001:PostgreSQL:/data:/bin/false\n",
		"/etc/group":  "postgres:x:1001:\n",
	} {
		data, err := os.ReadFile(name)
		check(err)
		if string(data) != want {
			panic("unexpected PostgreSQL account")
		}
	}
	data, err := os.ReadFile("/usr/share/postgresql/17/postgres.bki")
	check(err)
	if fmt.Sprintf("%x", sha256.Sum256(data)) != "cca00d600b22f06bf190b8b7e060da4937bde84c909904b9a8c38206203117eb" {
		panic("unexpected PostgreSQL bootstrap catalog")
	}
}

// Only the version job runs the server binary. It accepts no caller input.
func runPostgresVersion() {
	assertBootstrap("postgres:version")
	assertFixturePolicy()
	groups, err := os.Getgroups()
	check(err)
	if len(groups) != 0 {
		panic("unexpected PostgreSQL groups")
	}
	for _, name := range []string{"/data", "/proc", "/sys", "/dev", "/source", "/postgres-base"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			panic("unexpected guest path")
		}
	}
	// Test the inherited mounts without calling any code in the mappings.
	checkPostgresMapping("/usr/share/postgresql/17/postgres.bki", false)
	checkPostgresMapping("/etc/passwd", false)
	checkPostgresMapping("/lib/ld-linux-aarch64.so.1", true)
	const server = "/usr/lib/postgresql/17/bin/postgres"
	checkPostgresMapping(server, true)
	check(syscall.Exec(server, []string{server, "--version"}, []string{"LC_ALL=C"}))
}

func checkPostgresMapping(path string, executable bool) {
	f, err := os.Open(path)
	check(err)
	data, err := syscall.Mmap(int(f.Fd()), 0, os.Getpagesize(), syscall.PROT_READ|syscall.PROT_EXEC, syscall.MAP_PRIVATE)
	check(f.Close())
	if err == nil {
		check(syscall.Munmap(data))
	}
	if executable && err != nil || !executable && err != syscall.EPERM {
		panic("unexpected PostgreSQL mapping permission")
	}
}
