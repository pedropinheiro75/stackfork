//go:build enginevm

package apple

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// savedFiles describes every path under dir. The times also reveal a file
// that was rewritten with the same bytes or created and removed again.
func savedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var hash string
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			hash = digest(data)
		}
		st := info.Sys().(*syscall.Stat_t)
		files[path] = fmt.Sprint(st.Dev, st.Ino, st.Mode, st.Nlink, st.Size, st.Mtimespec, st.Ctimespec, hash)
		return nil
	})
	if err != nil {
		t.Fatal("cannot read the saved trial")
	}
	return files
}
