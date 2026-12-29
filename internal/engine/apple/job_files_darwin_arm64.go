package apple

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

var (
	errJobDir      = errors.New("invalid private job directory")
	errJobReplaced = errors.New("private job files were replaced")
	errJobSource   = errors.New("invalid job source file")
)

// fileID tells a file from any other file that takes its name.
type fileID struct {
	dev int32
	ino uint64
}

func idOf(info os.FileInfo) fileID {
	stat := info.Sys().(*syscall.Stat_t)
	return fileID{stat.Dev, stat.Ino}
}

func owned(info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// jobFile is one entry that belongs to a jobDir.
type jobFile struct {
	name   string
	id     fileID
	file   *os.File // read-only, nil for a socket or an incomplete file
	sum    string   // the SHA-256 of what this process wrote, if it did
	socket bool     // It can't be opened, so a missing one counts as removed.
}

// gone reports whether a file without its name no longer exists. Without a
// descriptor nobody can tell. A directory can go once its files are gone.
func (f jobFile) gone() bool {
	if f.file == nil {
		return f.socket
	}
	info, err := f.file.Stat()
	return err == nil && (info.IsDir() || info.Sys().(*syscall.Stat_t).Nlink == 0)
}

// jobDir is one private directory, held open. Every operation goes to that
// directory, also after another one took its path. It knows its own files by
// identity, and never deletes anything else.
type jobDir struct {
	dir   string
	up    *os.Root // the directory above, which has the name of this one
	root  *os.Root
	id    fileID
	files []jobFile // parents first
}

// makeJobDir creates an empty private directory. Its short path leaves room
// for the name of a Unix socket.
func makeJobDir(prefix string) (*jobDir, error) {
	dir, err := os.MkdirTemp("/private/tmp", prefix)
	if err != nil {
		return nil, err
	}
	d, err := openJobDir(dir)
	if err != nil {
		return nil, errors.Join(err, syscall.Rmdir(dir))
	}
	return d, nil
}

// openJobDir holds a directory that nobody else can enter.
func openJobDir(dir string) (*jobDir, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errJobDir
	}
	up, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return nil, errJobDir
	}
	return holdJobDir(up, dir)
}

// child holds a directory inside this one.
func (d *jobDir) child(name string) (*jobDir, error) {
	up, err := d.root.OpenRoot(".")
	if err != nil {
		return nil, errJobDir
	}
	return holdJobDir(up, filepath.Join(d.dir, name))
}

// holdJobDir takes over up.
func holdJobDir(up *os.Root, dir string) (*jobDir, error) {
	d := &jobDir{dir: dir, up: up}
	info, err := up.Lstat(filepath.Base(dir))
	if err != nil || info.Mode() != os.ModeDir|0700 || !owned(info) {
		d.close()
		return nil, errJobDir
	}
	d.id = idOf(info)
	if d.root, err = up.OpenRoot(filepath.Base(dir)); err == nil {
		info, err = d.root.Stat(".")
	}
	if err != nil || idOf(info) != d.id {
		d.close()
		return nil, errJobDir
	}
	return d, nil
}

func (d *jobDir) close() {
	for _, f := range d.files {
		if f.file != nil {
			f.file.Close()
		}
	}
	if d.root != nil {
		d.root.Close()
	}
	d.up.Close()
}

// write creates a file from what fill writes and remembers its digest. A file
// that fill didn't complete still belongs to the directory.
func (d *jobDir) write(name string, mode os.FileMode, fill func(io.Writer) error) error {
	out, err := d.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	info, err := out.Stat()
	if err != nil {
		return errors.Join(err, out.Close())
	}
	f := jobFile{name: name, id: idOf(info)}
	hash := sha256.New()
	err = fill(io.MultiWriter(out, hash))
	if err = errors.Join(err, out.Chmod(mode), out.Close()); err == nil {
		f.sum = hex.EncodeToString(hash.Sum(nil))
		f.file, err = d.hold(f)
	}
	d.files = append(d.files, f)
	return err
}

// keep adds an existing entry to the files of the directory.
func (d *jobDir) keep(name string) (*os.File, error) {
	info, err := d.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	f := jobFile{name: name, id: idOf(info)}
	f.file, err = d.hold(f)
	d.files = append(d.files, f)
	return f.file, err
}

func (d *jobDir) hold(f jobFile) (*os.File, error) {
	if !d.has(f) {
		return nil, errJobReplaced
	}
	// A pipe in place of the file must not block.
	file, err := d.root.OpenFile(f.name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errJobReplaced
	}
	if info, err := file.Stat(); err != nil || idOf(info) != f.id {
		file.Close()
		return nil, errJobReplaced
	}
	return file, nil
}

func (d *jobDir) has(f jobFile) bool {
	info, err := d.root.Lstat(f.name)
	return err == nil && idOf(info) == f.id
}

// intact requires that the path still leads to this directory, and each name
// in it to its own file. Other files don't matter.
func (d *jobDir) intact() error {
	info, err := os.Lstat(d.dir)
	if err != nil || idOf(info) != d.id {
		return errJobReplaced
	}
	for _, f := range d.files {
		if !d.has(f) {
			return errJobReplaced
		}
	}
	return nil
}

// verify is intact, and also reads every file that this process wrote again.
func (d *jobDir) verify() error {
	if err := d.intact(); err != nil {
		return err
	}
	for _, f := range d.files {
		if f.sum == "" {
			continue
		}
		hash := sha256.New()
		if _, err := io.Copy(hash, io.NewSectionReader(f.file, 0, math.MaxInt64)); err != nil || hex.EncodeToString(hash.Sum(nil)) != f.sum {
			return errJobReplaced
		}
	}
	return nil
}

// jobWorkDir guards the working directory of the process.
var jobWorkDir sync.Mutex

// within runs a function in the held directory, whatever its path is now. The
// working directory belongs to the whole process, so nothing else may use a
// relative path meanwhile. The caller's own directory can be unreadable or
// gone. The process then continues in the root directory.
func (d *jobDir) within(run func() error) error {
	self, err := d.root.Open(".")
	if err != nil {
		return err
	}
	defer self.Close()
	jobWorkDir.Lock()
	defer jobWorkDir.Unlock()
	back := func() error { return os.Chdir("/") }
	if own, err := os.Open("."); err == nil {
		defer own.Close()
		back = own.Chdir
	}
	if err := self.Chdir(); err != nil {
		return err
	}
	return errors.Join(run(), back())
}

// start starts a program of the held directory, which is also its working
// directory. The command needs a relative path and no Dir. A changed file stops
// it before the start. The system looks up the program's name once more, so
// check the names again after that and end a program that could be another one.
func (d *jobDir) start(cmd *exec.Cmd) error {
	if err := d.verify(); err != nil {
		return err
	}
	if err := d.within(cmd.Start); err != nil {
		if cmd.Process != nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
		return err
	}
	if err := d.intact(); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return err
	}
	return nil
}

// remove deletes the known files and then the empty directory, and closes it.
// It leaves a replacement or an unknown file where it is and reports it, but
// still deletes its own other files. If the directory has moved, it stays there
// without them. Another process of the same user could still replace a file
// between its check and its deletion.
func (d *jobDir) remove() error {
	defer d.close()
	var failure error
	for _, f := range slices.Backward(d.files) {
		_, err := d.root.Lstat(f.name)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if !f.gone() {
				failure = errors.Join(failure, errJobReplaced)
			}
		case !d.has(f):
			failure = errors.Join(failure, errJobReplaced)
		default:
			if err := d.root.Remove(f.name); err != nil {
				failure = errors.Join(failure, errJobReplaced, err)
			}
		}
	}
	name := filepath.Base(d.dir)
	info, err := d.up.Lstat(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Only a directory that still exists somewhere accepts a new entry.
		const probe = ".moved"
		if err := d.root.Mkdir(probe, 0700); !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				err = d.root.Remove(probe)
			}
			failure = errors.Join(failure, errJobReplaced, err)
		}
	case err != nil || idOf(info) != d.id:
		failure = errors.Join(failure, errJobReplaced)
	default:
		// This fails if the directory has any other file.
		if err := d.up.Remove(name); err != nil {
			failure = errors.Join(failure, errJobReplaced, err)
		}
	}
	return failure
}

// copyOpener opens a file of the caller and returns its expected size.
type copyOpener func() (*os.File, int64, error)

// copySource copies one complete source file. No signal or deadline can end a
// system call on a stalled volume, so a goroutine makes all of those calls. When
// ctx ends, copySource returns at once and leaves that goroutine behind. It only
// reads: every write to dst happens here, so none can come after the return.
func copySource(ctx context.Context, open copyOpener, dst io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r, w := io.Pipe()
	go func() {
		w.CloseWithError(func() error {
			file, size, err := open()
			if err != nil {
				return err
			}
			defer file.Close()
			n, err := io.Copy(w, io.LimitReader(file, size+1))
			if err == nil && (n != size || n == 0) {
				err = errJobSource
			}
			return err
		}())
	}()
	defer context.AfterFunc(ctx, func() { r.Close() })()
	defer r.Close()
	_, err := io.Copy(dst, r)
	return errors.Join(err, ctx.Err())
}
