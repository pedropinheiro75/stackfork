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

const postgresBin = "/usr/lib/postgresql/17/bin/"

func checkPostgresRuntime(mode string) {
	assertBootstrap(mode)
	assertPolicy(mode)
	groups, err := os.Getgroups()
	check(err)
	if len(groups) != 0 {
		panic("unexpected PostgreSQL groups")
	}
	absent := []string{"/proc", "/sys", "/source", "/postgres-base", "/postgres-scratch", "/visitapp"}
	if mode == "postgres:version" {
		absent = append(absent, "/data", "/dev")
	} else if mode == counterDB {
		absent = append(absent, "/bin/sh", postgresBin+"initdb")
	}
	for _, name := range absent {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			panic("unexpected guest path")
		}
	}
	// Test the inherited mounts without calling any code in the mappings.
	checkPostgresMapping("/usr/share/postgresql/17/postgres.bki", false)
	checkPostgresMapping("/etc/passwd", false)
	checkPostgresMapping("/lib/ld-linux-aarch64.so.1", true)
	checkPostgresMapping(postgresBin+"postgres", true)
}

// The two stock programs accept no caller arguments or environment.
func runPostgres(mode string) {
	checkPostgresRuntime(mode)
	const server = postgresBin + "postgres"
	switch mode {
	case "postgres:initdb":
		runInitDB()
		panic("initdb exec returned")
	case "postgres:version":
		check(syscall.Exec(server, []string{server, "--version"}, []string{"LC_ALL=C"}))
	default:
		panic("unexpected PostgreSQL mode")
	}
}

// The supervisor holds the exclusive lease through process cleanup.
// Refuse even a partial cluster. Only PID 1 can provision a new disk.
func runInitDB() {
	checkPrivateNull(true)
	devices, err := os.ReadDir("/dev")
	check(err)
	if len(devices) != 1 || devices[0].Name() != "null" {
		panic("unexpected initdb devices")
	}
	const bin = "/usr/lib/postgresql/17/bin"
	const initdb = bin + "/initdb"
	checkPostgresMapping(initdb, true)
	checkPostgresVolume()
	entries, err := os.ReadDir("/data")
	check(err)
	if len(entries) != 0 {
		panic("expected an unused initdb volume")
	}
	args := []string{initdb, "-D", "/data/cluster", "--locale=C", "--encoding=UTF8", "-U", "postgres",
		"--auth-local=peer", "--auth-host=scram-sha-256", "--no-instructions",
		"-c", "shared_buffers=8MB", "-c", "max_connections=10", "-c", "dynamic_shared_memory_type=mmap"}
	check(syscall.Exec(initdb, args, []string{"LC_ALL=C", "TZ=Etc/UTC", "PATH=" + bin + ":/bin"}))
}

func checkPostgresVolume() {
	var st syscall.Stat_t
	check(syscall.Lstat("/data", &st))
	var fs syscall.Statfs_t
	check(syscall.Statfs("/data", &fs))
	const flags = syscall.MS_NODEV | syscall.MS_NOSUID | syscall.MS_NOEXEC
	if st.Mode != syscall.S_IFDIR|0700 || st.Uid != 1001 || st.Gid != 1001 ||
		fs.Type != 0xef53 || fs.Flags&flags != flags || fs.Flags&syscall.MS_RDONLY != 0 {
		panic("unexpected PostgreSQL volume")
	}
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
