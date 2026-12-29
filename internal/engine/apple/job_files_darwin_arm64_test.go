package apple

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// newJobFiles makes a private directory with one file and one folder in it.
func newJobFiles(t *testing.T) *jobDir {
	t.Helper()
	top := physicalJobDir(t)
	dir := filepath.Join(top, "files")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal("cannot create the test directory")
	}
	d, err := openJobDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d.write("own", 0600, func(w io.Writer) error { _, err := io.WriteString(w, "own"); return err }) != nil {
		t.Fatal("cannot write a private file")
	}
	if os.Mkdir(filepath.Join(dir, "folder"), 0700) != nil || os.WriteFile(filepath.Join(dir, "folder/part"), []byte("part"), 0600) != nil {
		t.Fatal("cannot create the test files")
	}
	for _, name := range []string{"folder", "folder/part"} {
		if _, err := d.keep(name); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// Only the known files and the empty directory may go away. Each case names the
// files that must stay. A case without any must report no error.
func TestJobFilesRemove(t *testing.T) {
	kept := []byte("kept")
	for _, tc := range []struct {
		name   string
		change func(dir, other string) error
		stay   []string
		fails  bool
	}{
		{"unchanged", func(string, string) error { return nil }, nil, false},
		{"directory_removed", func(dir, _ string) error { return os.RemoveAll(dir) }, nil, false},
		{"file_removed", func(dir, _ string) error { return os.Remove(filepath.Join(dir, "own")) }, nil, false},
		{"folder_removed", func(dir, _ string) error { return os.RemoveAll(filepath.Join(dir, "folder")) }, nil, false},
		{"other_file", func(dir, _ string) error {
			return errors.Join(os.Remove(filepath.Join(dir, "own")), os.WriteFile(filepath.Join(dir, "own"), kept, 0600))
		}, []string{"files/own"}, true},
		{"other_part", func(dir, _ string) error {
			return errors.Join(os.Remove(filepath.Join(dir, "folder/part")), os.WriteFile(filepath.Join(dir, "folder/part"), kept, 0600))
		}, []string{"files/folder/part"}, true},
		{"other_folder", func(dir, other string) error {
			return errors.Join(os.Rename(filepath.Join(dir, "folder"), other), os.Mkdir(filepath.Join(dir, "folder"), 0700), os.WriteFile(filepath.Join(dir, "folder/part"), kept, 0600))
		}, []string{"files/folder/part"}, true},
		{"linked_folder", func(dir, other string) error {
			return errors.Join(os.Rename(filepath.Join(dir, "folder"), other), os.WriteFile(filepath.Join(other, "more"), kept, 0600), os.Symlink(other, filepath.Join(dir, "folder")))
		}, []string{"other/more"}, true},
		{"extra_file", func(dir, _ string) error { return os.WriteFile(filepath.Join(dir, "extra"), kept, 0600) }, []string{"files/extra"}, true},
		{"moved_file", func(dir, other string) error { return os.Rename(filepath.Join(dir, "own"), other) }, []string{"other"}, true},
		{"moved_directory", func(dir, other string) error { return os.Rename(dir, other) }, []string{"other"}, true},
		{"other_directory", func(dir, other string) error {
			return errors.Join(os.Rename(dir, other), os.Mkdir(dir, 0700), os.WriteFile(filepath.Join(dir, "own"), kept, 0600))
		}, []string{"files/own", "other"}, true},
		{"file_for_directory", func(dir, other string) error {
			return errors.Join(os.Rename(dir, other), os.WriteFile(dir, kept, 0600))
		}, []string{"files"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newJobFiles(t)
			top := filepath.Dir(d.dir)
			if tc.change(d.dir, filepath.Join(top, "other")) != nil {
				t.Fatal("cannot change the files")
			}
			if tc.name != "unchanged" && tc.name != "extra_file" && d.intact() != errJobReplaced {
				t.Error("missed the change")
			}
			if err := d.remove(); errors.Is(err, errJobReplaced) != tc.fails || !tc.fails && err != nil {
				t.Error("unexpected report of the removal")
			}
			for _, name := range tc.stay {
				if _, err := os.Lstat(filepath.Join(top, name)); err != nil {
					t.Error("deleted a file that is not its own", name)
				}
			}
			if entries, err := os.ReadDir(top); err != nil || !tc.fails && len(entries) != 0 {
				t.Error("left its own directory")
			}
			// Its own files go away, also in a directory with another name.
			for _, dir := range []string{"files", "other"} {
				if data, err := os.ReadFile(filepath.Join(top, dir, "own")); err == nil && !bytes.Equal(data, kept) {
					t.Error("left a private file")
				}
			}
		})
	}
}

func TestJobFilesStart(t *testing.T) {
	const script = "#!/bin/sh\nprintf x >>started\n"
	for _, tc := range []struct {
		name   string
		change func(d *jobDir) error
		starts bool
	}{
		{"unchanged", func(*jobDir) error { return nil }, true},
		{"program", func(d *jobDir) error {
			path := filepath.Join(d.dir, "program")
			return errors.Join(os.Remove(path), os.WriteFile(path, []byte(script), 0700))
		}, false},
		{"program_content", func(d *jobDir) error {
			return os.WriteFile(filepath.Join(d.dir, "program"), []byte(script+"\n"), 0700)
		}, false},
		{"other_content", func(d *jobDir) error { return os.WriteFile(filepath.Join(d.dir, "own"), []byte("new"), 0600) }, false},
		{"directory", func(d *jobDir) error {
			return errors.Join(os.Rename(d.dir, d.dir+"-moved"), os.Mkdir(d.dir, 0700), os.WriteFile(filepath.Join(d.dir, "program"), []byte(script), 0700))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newJobFiles(t)
			defer d.close()
			before, err := os.Getwd()
			if err != nil {
				t.Fatal("cannot read the working directory")
			}
			if d.write("program", 0700, func(w io.Writer) error { _, err := io.WriteString(w, script); return err }) != nil || tc.change(d) != nil {
				t.Fatal("cannot prepare the program")
			}
			cmd := exec.Command("./program")
			err = d.start(cmd)
			if (err == nil) != tc.starts {
				t.Error("unexpected result of the start")
			}
			if err == nil && cmd.Wait() != nil {
				t.Error("the program failed")
			}
			if cmd.Process != nil && !tc.starts {
				t.Error("started a changed program")
			}
			for _, dir := range []string{d.dir, d.dir + "-moved"} {
				if _, err := os.Lstat(filepath.Join(dir, "started")); err == nil && !tc.starts {
					t.Error("started a changed program")
				}
			}
			if _, err := os.Lstat(filepath.Join(d.dir, "started")); tc.starts && err != nil {
				t.Error("started in another directory")
			}
			if after, err := os.Getwd(); err != nil || after != before {
				t.Error("did not return to the working directory")
			}
		})
	}
	// The names can change after the check. The checked program may have begun
	// then, but it doesn't stay. A program in another directory never begins.
	for name, change := range map[string]func(d *jobDir, trace string) error{
		"late_change": func(d *jobDir, _ string) error {
			return os.Rename(filepath.Join(d.dir, "own"), filepath.Join(d.dir, "moved"))
		},
		"late_directory": func(d *jobDir, trace string) error {
			return errors.Join(os.Rename(d.dir, d.dir+"-moved"), os.Mkdir(d.dir, 0700),
				os.WriteFile(filepath.Join(d.dir, "program"), []byte("#!/bin/sh\nprintf x >'"+trace+"'\nexec /bin/sleep 60\n"), 0700))
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newJobFiles(t)
			defer d.close()
			if d.write("program", 0700, func(w io.Writer) error { _, err := io.WriteString(w, "#!/bin/sh\nexec /bin/sleep 60\n"); return err }) != nil {
				t.Fatal("cannot prepare the program")
			}
			trace := filepath.Join(physicalJobDir(t), "started")
			ctx := &lateContext{Context: t.Context(), change: func() {
				if change(d, trace) != nil {
					t.Error("cannot change the files")
				}
			}}
			cmd := exec.CommandContext(ctx, "./program")
			if d.start(cmd) != errJobReplaced {
				t.Error("missed a change during the start")
			}
			if cmd.ProcessState == nil {
				t.Error("left the program running")
			}
			if _, err := os.Lstat(trace); !os.IsNotExist(err) {
				t.Error("started a program from another directory")
			}
		})
	}
}

// lateContext makes one change when the command looks at it, right before the
// system call that starts the program.
type lateContext struct {
	context.Context
	once   sync.Once
	change func()
}

func (c *lateContext) Done() <-chan struct{} {
	c.once.Do(c.change)
	return c.Context.Done()
}

func TestJobFilesOpen(t *testing.T) {
	top := physicalJobDir(t)
	dir := filepath.Join(top, "files")
	if os.Mkdir(dir, 0700) != nil || os.Symlink(dir, filepath.Join(top, "link")) != nil || os.WriteFile(filepath.Join(top, "file"), nil, 0700) != nil {
		t.Fatal("cannot create the test files")
	}
	for _, path := range []string{"files", dir + "/", filepath.Join(top, "missing"), filepath.Join(top, "link"), filepath.Join(top, "file"), "/private/tmp"} {
		if _, err := openJobDir(path); err != errJobDir {
			t.Error("accepted another directory")
		}
	}
	if os.Chmod(dir, 0750) != nil {
		t.Fatal("cannot change the mode")
	}
	if _, err := openJobDir(dir); err != errJobDir {
		t.Error("accepted a shared directory")
	}
}

func TestJobCopySource(t *testing.T) {
	path := filepath.Join(physicalJobDir(t), "source")
	data := strings.Repeat("source", 20000)
	if os.WriteFile(path, []byte(data), 0600) != nil {
		t.Fatal("cannot write the source")
	}
	source := func(size int64) copyOpener {
		return func() (*os.File, int64, error) {
			file, err := os.Open(path)
			return file, size, err
		}
	}
	var got bytes.Buffer
	if err := copySource(t.Context(), source(int64(len(data))), &got); err != nil || got.String() != data {
		t.Error("changed the source", err != nil, got.Len())
	}
	for _, size := range []int64{0, 1, int64(len(data)) - 1, int64(len(data)) + 1} {
		if copySource(t.Context(), source(size), io.Discard) == nil {
			t.Error("accepted another size", size)
		}
	}
	failure := errors.New("no source")
	if err := copySource(t.Context(), func() (*os.File, int64, error) { return nil, 0, failure }, io.Discard); !errors.Is(err, failure) {
		t.Error("lost the reason of a failure")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	opened := false
	if err := copySource(canceled, func() (*os.File, int64, error) { opened = true; return nil, 0, failure }, io.Discard); !errors.Is(err, context.Canceled) || opened {
		t.Error("opened a source for a canceled copy")
	}
	// The source stops in the middle. Nothing reaches dst after the return.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal("cannot create a pipe")
	}
	io.WriteString(w, "first")
	limited, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	got.Reset()
	began := time.Now()
	if err := copySource(limited, func() (*os.File, int64, error) { return r, 10, nil }, &got); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("completed a stalled copy")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Error("a stalled source outlived the limit for", took)
	}
	io.WriteString(w, "later")
	w.Close()
	time.Sleep(50 * time.Millisecond)
	if got.String() != "first" {
		t.Error("wrote after the return", got.Len())
	}
}
