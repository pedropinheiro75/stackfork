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
