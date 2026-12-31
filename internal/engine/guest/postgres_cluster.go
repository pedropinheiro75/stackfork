//go:build linux || darwin

package guest

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"regexp"
	"syscall"
)

// The pinned shell cannot run locale -a in the minimal runtime. Allow
// only this pair of lines, including the server's timestamp and PID.
var localeWarning = regexp.MustCompile("^sh: 1: locale: not found\n" +
	"[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3} (UTC|GMT) " +
	"\\[[1-9][0-9]*\\] WARNING:  no usable system locales were found\n$")

// CheckPostgresInit checks a complete RunPostgresInit result after shutdown.
// The caller must also check the files on the stopped volume.
func CheckPostgresInit(result JobResult) error {
	if result.ExitCode != 0 {
		return errors.New("PostgreSQL initialization failed")
	}
	if len(result.Stderr) != 0 && (len(result.Stderr) > 160 || !localeWarning.Match(result.Stderr)) {
		return errors.New("unexpected PostgreSQL initialization diagnostic")
	}
	// Earlier lines describe the selected settings. With --no-instructions
	// and sync enabled, the last three steps must finish in this order.
	const boot = "running bootstrap script ... ok\n"
	const end = boot + "performing post-bootstrap initialization ... ok\nsyncing data to disk ... ok\n"
	prefix, ok := bytes.CutSuffix(result.Stdout, []byte(end))
	if len(result.Stdout) > OutputLimit || !ok || len(prefix) > 0 && prefix[len(prefix)-1] != '\n' ||
		bytes.Contains(prefix, []byte(boot)) {
		return errors.New("incomplete PostgreSQL initialization")
	}
	return nil
}

// PostgresControlDigest reads two markers on a stopped PostgreSQL 17 volume.
// PID 1 must verify the owner and hold the exclusive lease throughout.
// Compare the digest across a clean remount before starting a server.
// This does not check the database contents or parse the control file.
func PostgresControlDigest(volume *os.Root) ([32]byte, error) {
	var zero [32]byte
	invalid := errors.New("unexpected PostgreSQL cluster metadata")
	base, err := volume.Stat(".")
	if err != nil {
		return zero, err
	}
	owner := base.Sys().(*syscall.Stat_t)
	check := func(info os.FileInfo, mode os.FileMode) error {
		st := info.Sys().(*syscall.Stat_t)
		if info.Mode() != mode || st.Uid != owner.Uid || st.Gid != owner.Gid || st.Dev != owner.Dev ||
			mode.IsRegular() && st.Nlink != 1 {
			return invalid
		}
		return nil
	}
	for _, dir := range []string{".", "cluster", "cluster/global"} {
		info, err := volume.Lstat(dir)
		if err != nil {
			return zero, err
		}
		if err := check(info, os.ModeDir|0700); err != nil {
			return zero, err
		}
	}
	// A stale file also requires recovery. Never trust or signal its PID.
	if _, err := volume.Lstat("cluster/postmaster.pid"); !errors.Is(err, os.ErrNotExist) {
		return zero, errors.Join(invalid, err)
	}
	read := func(name string, size int64) ([]byte, error) {
		before, err := volume.Lstat(name)
		if err != nil {
			return nil, err
		}
		if err := check(before, 0600); err != nil {
			return nil, err
		}
		file, err := volume.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		opened, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if !os.SameFile(before, opened) || check(opened, 0600) != nil {
			return nil, invalid
		}
		data, err := io.ReadAll(io.LimitReader(file, size+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) != size {
			return nil, invalid
		}
		return data, nil
	}
	version, err := read("cluster/PG_VERSION", 3)
	if err != nil {
		return zero, err
	}
	if string(version) != "17\n" {
		return zero, invalid
	}
	control, err := read("cluster/global/pg_control", 8192)
	if err != nil {
		return zero, err
	}
	return sha256.Sum256(control), nil
}
