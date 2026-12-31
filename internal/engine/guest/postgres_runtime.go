//go:build linux || darwin

package guest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

const postgresBin = "usr/lib/postgresql/17/bin/"

type postgresFileProfile uint8

const (
	postgresDataOnly postgresFileProfile = iota + 1
	postgresSetupFiles
	postgresSessionFiles
)

// The inventory pin verifies content. This smaller list makes every file
// on an executable mount an explicit choice when updating that pin.
// A zero mode means the input must exist but the guest does not keep it.
func postgresRuntimeFiles() map[string]fs.FileMode {
	files := map[string]fs.FileMode{
		"lib/aarch64-linux-gnu/libreadline.so.8":     0,
		"lib/aarch64-linux-gnu/libtinfo.so.6":        0,
		"bin/sh":                                     0555,
		"lib/ld-linux-aarch64.so.1":                  0555,
		postgresBin + "initdb":                       0555,
		postgresBin + "postgres":                     0555,
		postgresBin + "psql":                         0,
		"usr/lib/postgresql/17/lib/dict_snowball.so": 0444,
		"usr/lib/postgresql/17/lib/plpgsql.so":       0444,
	}
	for _, name := range []string{
		"libaudit.so.1", "libc.so.6", "libcap-ng.so.0", "libcap.so.2",
		"libcom_err.so.2", "libcrypto.so.3", "libgcc_s.so.1", "libgssapi_krb5.so.2",
		"libicudata.so.76", "libicui18n.so.76", "libicuuc.so.76", "libk5crypto.so.3",
		"libkeyutils.so.1", "libkrb5.so.3", "libkrb5support.so.0", "liblber.so.2",
		"libldap.so.2", "liblz4.so.1", "liblzma.so.5", "libm.so.6", "libpam.so.0",
		"libpq.so.5", "libresolv.so.2", "libsasl2.so.2",
		"libssl.so.3", "libstdc++.so.6", "libsystemd.so.0",
		"libxml2.so.2", "libxxhash.so.0", "libz.so.1", "libzstd.so.1",
	} {
		files["lib/aarch64-linux-gnu/"+name] = 0444
	}
	return files
}

// Only for a fresh, private, verified copy on the noexec staging mount.
// No other process has access. Discard the whole mount on any error.
func preparePostgresRuntime(dir string, profile postgresFileProfile) error {
	files := postgresRuntimeFiles()
	switch profile {
	case postgresDataOnly:
		return nil
	case postgresSetupFiles:
		// The version and initialization jobs keep the original file set.
	case postgresSessionFiles:
		// Require the same pinned inputs, including the files we remove.
		files["bin/sh"] = 0
		files[postgresBin+"initdb"] = 0
		files[postgresBin+"psql"] = 0555
		files["lib/aarch64-linux-gnu/libreadline.so.8"] = 0444
		files["lib/aarch64-linux-gnu/libtinfo.so.6"] = 0444
	default:
		return errors.New("unknown PostgreSQL file profile")
	}
	seen := 0
	tree := os.DirFS(dir)
	for _, subtree := range postgresCodeDirs {
		err := fs.WalkDir(tree, subtree, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if _, ok := files[name]; !ok || info.Mode() != 0444 {
				return errors.New("unexpected PostgreSQL runtime file")
			}
			seen++
			return nil
		})
		if err != nil {
			return err
		}
	}
	if seen != len(files) {
		return errors.New("incomplete PostgreSQL runtime")
	}
	for name, mode := range files {
		path := filepath.Join(dir, name)
		switch mode {
		case 0:
			if err := os.Remove(path); err != nil {
				return err
			}
		case 0555:
			if err := os.Chmod(path, mode); err != nil {
				return err
			}
		}
	}
	return nil
}

var postgresCodeDirs = [...]string{"bin", "lib", "usr/lib"}
