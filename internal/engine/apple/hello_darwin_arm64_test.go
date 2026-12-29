//go:build enginevm

package apple

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// These tests never have the official image. Each one packs a small program of
// its own the way the official one is packed, and links a guest that approves
// it. The program knows nothing about the guest, and ends within microseconds.

const guestPackage = "github.com/pedropinheiro75/stackfork/internal/engine/guest"

// helloWords returns a static Linux arm64 program with these instructions, which
// can refer to the text that follows them.
func helloWords(code []uint32, text string) []byte {
	const base, headers = 0x400000, 64 + 56
	size := uint64(headers + 4*len(code) + len(text))
	var b bytes.Buffer
	b.WriteString("\x7fELF\x02\x01\x01" + string(make([]byte, 9)))
	for _, field := range []any{
		uint16(2), uint16(183), uint32(1), uint64(base + headers), uint64(64), uint64(0), uint32(0), // executable, AArch64, entry, program header
		uint16(64), uint16(56), uint16(1), uint16(0), uint16(0), uint16(0),
		uint32(1), uint32(5), uint64(0), uint64(base), uint64(base), size, size, uint64(0x10000), // one readable and executable segment
		code,
	} {
		binary.Write(&b, binary.LittleEndian, field)
	}
	b.WriteString(text)
	return b.Bytes()
}

// helloText returns a program file that isn't a program.
func helloText(text string) []byte { return []byte(text) }

// helloWrites returns a program that writes both streams and exits with code. It
// first tries to write to descriptor 3, and exits with another code unless that
// fails with EBADF.
func helloWrites(stdout, stderr string, code uint32) []byte {
	const words = 5*3 + 3
	var out []uint32
	write := func(fd uint32, offset, size int) {
		distance := uint32(4*(words-len(out)-1) + offset)
		out = append(out,
			0xd2800000|fd<<5,                         // mov x0, fd
			0x10000001|distance&3<<29|distance>>2<<5, // adr x1, text
			0xd2800002|uint32(size)<<5,               // mov x2, size
			0xd2800008|64<<5,                         // mov x8, write
			0xd4000001)                               // svc 0
	}
	write(1, 0, len(stdout))
	write(2, len(stdout), len(stderr))
	write(3, 0, 1)
	out = append(out, 0x91000000|(uint32(syscall.EBADF)+code)<<10, 0xd2800008|93<<5, 0xd4000001) // add x0, x0, EBADF+code; exit
	return helloWords(out, stdout+stderr)
}

// helloImage is one image in the form of the official one.
type helloImage struct {
	dir   string
	names [3]string
	sum   string // of the program
}

func writeHelloImage(t *testing.T, dir string, program []byte) helloImage {
	t.Helper()
	var layer, packed bytes.Buffer
	w := tar.NewWriter(&layer)
	header := &tar.Header{Name: "hello", Typeflag: tar.TypeReg, Mode: 0755, Size: int64(len(program)), Format: tar.FormatUSTAR}
	if w.WriteHeader(header) != nil {
		t.Fatal("cannot pack the test program")
	}
	z := gzip.NewWriter(&packed)
	_, err := w.Write(program)
	if err = errors.Join(err, w.Close()); err == nil {
		_, err = z.Write(layer.Bytes())
	}
	if errors.Join(err, z.Close()) != nil {
		t.Fatal("cannot pack the test program")
	}
	config := fmt.Appendf(nil, `{"architecture":"arm64","config":{"Env":["PATH=/bin"],"Cmd":["/hello"],"WorkingDir":"/"},"os":"linux","rootfs":{"type":"layers","diff_ids":["sha256:%s"]},"variant":"v8"}`, digest(layer.Bytes()))
	manifest := fmt.Appendf(nil, `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%d},`+
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:%s","size":%d}],"annotations":{"test":"hello"}}`,
		digest(config), len(config), digest(packed.Bytes()), packed.Len())
	image := helloImage{dir: dir, sum: digest(program)}
	for i, data := range [][]byte{manifest, config, packed.Bytes()} {
		image.names[i] = digest(data)
		writeTrialFile(t, filepath.Join(dir, image.names[i]), data)
	}
	return image
}

// linkFlags approves this image in a guest or a helper.
func (i helloImage) linkFlags() string {
	flags := ""
	for name, value := range map[string]string{"helloPin": "sha256:" + i.names[0], "helloConfig": i.names[1], "helloLayer": i.names[2], "helloSHA256": i.sum} {
		flags += " -X " + guestPackage + "." + name + "=" + value
	}
	return flags
}

// buildHelloInit replaces the guest init of a bundle.
func buildHelloInit(t *testing.T, bundle, flags string) {
	t.Helper()
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-buildvcs=false", "-ldflags="+flags, "-o", filepath.Join(bundle, "init"), "./testdata/init")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if err := build.Run(); err != nil {
		t.Fatal("cannot build the test guest", err)
	}
}

func TestHelloFiles(t *testing.T) {
	program := helloWrites("out\n", "", 0)
	fresh := func(t *testing.T) helloImage { return writeHelloImage(t, physicalTemp(t), program) }
	t.Run("valid", func(t *testing.T) {
		image := fresh(t)
		// Another file in the directory doesn't matter, and never gets in.
		writeTrialFile(t, filepath.Join(image.dir, "other"), []byte("other"))
		entries, err := readHello(t.Context(), image.dir, image.names)
		if err != nil || len(entries) != 4 || entries[0].name != "application/" {
			t.Fatal("refused the files", len(entries), err)
		}
		for i, entry := range entries[1:] {
			if entry.name != "application/"+image.names[i] || digest(entry.body) != image.names[i] {
				t.Error("unexpected guest file", i)
			}
		}
	})
	for name, change := range map[string]func(t *testing.T, image *helloImage, path string) error{
		"missing": func(_ *testing.T, _ *helloImage, path string) error { return os.Remove(path) },
		"changed": func(t *testing.T, _ *helloImage, path string) error { damage(t, path); return nil },
		"longer": func(t *testing.T, _ *helloImage, path string) error {
			data, err := os.ReadFile(path)
			return errors.Join(err, os.WriteFile(path, append(data, '\n'), 0600))
		},
		"empty": func(_ *testing.T, _ *helloImage, path string) error { return os.Truncate(path, 0) },
		"large": func(_ *testing.T, _ *helloImage, path string) error { return os.Truncate(path, helloFileLimit+1) },
		"link": func(t *testing.T, _ *helloImage, path string) error {
			return errors.Join(os.Rename(path, path+"-moved"), os.Symlink(path+"-moved", path))
		},
		"pipe": func(_ *testing.T, _ *helloImage, path string) error {
			return errors.Join(os.Remove(path), syscall.Mkfifo(path, 0600))
		},
		"directory": func(_ *testing.T, _ *helloImage, path string) error {
			return errors.Join(os.Remove(path), os.Mkdir(path, 0700))
		},
		"linked_parent": func(t *testing.T, image *helloImage, _ string) error {
			link := filepath.Join(physicalTemp(t), "link")
			err := os.Symlink(image.dir, link)
			image.dir = link
			return err
		},
		"relative": func(t *testing.T, image *helloImage, _ string) error {
			t.Chdir(filepath.Dir(image.dir))
			image.dir = filepath.Base(image.dir)
			return nil
		},
		"unclean": func(_ *testing.T, image *helloImage, _ string) error { image.dir += "/"; return nil },
	} {
		t.Run(name, func(t *testing.T) {
			for i := range 3 {
				image := fresh(t)
				if err := change(t, &image, filepath.Join(image.dir, image.names[i])); err != nil {
					t.Fatal("cannot change the files", err)
				}
				began := time.Now()
				if entries, err := readHello(t.Context(), image.dir, image.names); err == nil || entries != nil {
					t.Error("accepted the changed file", i)
				}
				if took := time.Since(began); took > 5*time.Second {
					t.Error("a file blocked the check for", took)
				}
			}
		})
	}
	// The file passes every check while it opens and then grows in place. The
	// digest refuses it in any case, so count what the copy reads.
	const grown = 8 << 20
	for _, tc := range []struct {
		name string
		late bool // It grows only after the copy has its size.
	}{{"grown", false}, {"grown_late", true}} {
		t.Run(tc.name, func(t *testing.T) {
			image := fresh(t)
			for i, name := range image.names {
				path := filepath.Join(image.dir, name)
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal("missing an image file", i)
				}
				var file *os.File
				source := boundedSource(helloFileLimit, func() (*os.File, error) {
					var err error
					if file, err = openBounded(path, false, helloFileLimit); err == nil && !tc.late {
						err = os.Truncate(path, grown)
					}
					return file, err
				})
				open, most, reason := source, int64(0), errBootFile
				if tc.late {
					most, reason = info.Size()+1, errJobSource
					open = func() (*os.File, int64, error) {
						file, size, err := source()
						return file, size, errors.Join(err, os.Truncate(path, grown))
					}
				}
				var got bytes.Buffer
				if err := copySource(t.Context(), open, &got); !errors.Is(err, reason) {
					t.Error("unexpected result for a grown file", i, err)
				}
				if int64(got.Len()) > most {
					t.Error("read", got.Len(), "bytes of a grown file", i)
				}
				if after, err := os.Lstat(path); err != nil || !os.SameFile(info, after) || after.Size() != grown {
					t.Fatal("the file didn't grow in place", i)
				}
				if file == nil {
					t.Fatal("never opened the file", i)
				}
				if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
					t.Error("left the file open", i)
				}
			}
		})
	}
	// A file of exactly the limit is still complete.
	t.Run("limit", func(t *testing.T) {
		dir, data := physicalTemp(t), bytes.Repeat([]byte("x"), helloFileLimit)
		name := digest(data)
		writeTrialFile(t, filepath.Join(dir, name), data)
		if got, err := readPinned(t.Context(), dir, name, name, helloFileLimit); err != nil || !bytes.Equal(got, data) {
			t.Error("refused a file of the largest size", len(got), err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		image := fresh(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := readHello(ctx, image.dir, image.names); !errors.Is(err, context.Canceled) {
			t.Error("read files for a canceled call", err)
		}
	})
}

// TestHelloImage gives other images to the loader of the real build. The only
// image that it accepts isn't in this repository.
func TestHelloImage(t *testing.T) {
	refused := func(t *testing.T, dir string) {
		t.Helper()
		_, err := guest.LoadHelloImage(t.Context(), os.DirFS(dir), physicalTemp(t))
		if err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatal("expected content rejection", err)
		}
	}
	image := writeHelloImage(t, physicalTemp(t), helloWrites("out\n", "", 0))
	approved := guest.HelloBlobs()
	// A missing file can't explain the refusal.
	if os.Rename(filepath.Join(image.dir, image.names[0]), filepath.Join(image.dir, approved[0])) != nil {
		t.Fatal("cannot rename the manifest")
	}
	t.Run("manifest", func(t *testing.T) { refused(t, image.dir) })
	t.Run("job", func(t *testing.T) {
		dir := physicalTemp(t)
		entries, _ := applicationImage(t, dir, []appFile{{"job", buildJob(t)}}, "/job")
		if os.Rename(filepath.Join(dir, entries[3]), filepath.Join(dir, "application", approved[0])) != nil {
			t.Fatal("cannot rename the manifest")
		}
		refused(t, filepath.Join(dir, "application"))
	})
}

// TestGuestHello boots a guest for each program.
func TestGuestHello(t *testing.T) {
	kernel, launcher := bootInputs(t), physicalTemp(t)
	buildGuest(t, launcher)
	pins := [...]string{initPin, launcherPin}
	defer func() { initPin, launcherPin = pins[0], pins[1] }()
	pack := func(t *testing.T, program []byte, approved bool) *jobBoot {
		t.Helper()
		image := writeHelloImage(t, physicalTemp(t), program)
		bundle := copyJobFiles(t, launcher, "launcher")
		flags := ""
		if approved {
			flags = image.linkFlags()
		}
		buildHelloInit(t, bundle, flags)
		for name, pin := range map[string]*string{"init": &initPin, "launcher": &launcherPin} {
			data, err := os.ReadFile(filepath.Join(bundle, name))
			if err != nil {
				t.Fatal("missing a guest file")
			}
			*pin = digest(data)
		}
		files, err := openJobDir(bundle)
		if err != nil {
			t.Fatal("cannot open the bundle")
		}
		defer files.close()
		b, err := packHello(t.Context(), files, kernel, image.dir, image.names)
		if err != nil {
			t.Fatal("cannot prepare the boot", err)
		}
		return b
	}
	for _, tc := range []struct {
		name, stdout, stderr string
		code                 uint8
	}{
		{"exit", "Hello from the test\n", "", 0},
		{"nonzero", "out\x00\n", "diagnostic\n", 43},
		// The same status as a Go program that panics, such as the bootstrap.
		{"two", "", "panic: from the program\n", 2},
		{"silent", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := pack(t, helloWrites(tc.stdout, tc.stderr, uint32(tc.code)), true)
			got, err := b.run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got.ExitCode != tc.code || string(got.Stdout) != tc.stdout || string(got.Stderr) != tc.stderr {
				t.Fatalf("exit %d with %d and %d bytes", got.ExitCode, len(got.Stdout), len(got.Stderr))
			}
			b.retired(t)
			if result, err := b.run(t.Context()); !errors.Is(err, errJobUsed) || result.Stdout != nil {
				t.Fatal("ran the same boot again")
			}
		})
	}
	// The digests of all of these are approved. Only the kernel refuses them.
	for name, program := range map[string][]byte{
		"text":           helloText("not a program\n"),
		"no_interpreter": helloText("#!/missing\n"),
		"other_arch":     bytes.Replace(helloWrites("out\n", "", 0), []byte{183, 0, 1, 0}, []byte{62, 0, 1, 0}, 1),
		"crash":          helloWords([]uint32{0}, ""),
	} {
		t.Run(name, func(t *testing.T) {
			b := pack(t, program, true)
			result, err := b.run(t.Context())
			checkNoJobResult(t, result, err)
			b.retired(t)
			if code := b.cmd.ProcessState.ExitCode(); code != 4 {
				t.Fatal("the guest did not report the failure", code)
			}
		})
	}
	t.Run("other_image", func(t *testing.T) {
		b := pack(t, helloWrites("out\n", "", 0), false)
		result, err := b.run(t.Context())
		checkNoJobResult(t, result, err)
		b.retired(t)
		if code := b.cmd.ProcessState.ExitCode(); code != 4 {
			t.Fatal("the guest did not refuse the image", code)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		b := pack(t, helloWords([]uint32{0x14000000}, ""), true) // b .
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			select {
			case <-b.launched:
				time.Sleep(2 * time.Second) // The program runs by then.
			case <-ctx.Done():
			}
			cancel()
		}()
		result, err := b.run(ctx)
		checkNoJobResult(t, result, err)
		if !errors.Is(err, context.Canceled) {
			t.Fatal("unexpected reason", err)
		}
		b.retired(t)
	})
	t.Run("endless", func(t *testing.T) {
		b := pack(t, helloWords([]uint32{0x14000000}, ""), true)
		result, err := b.run(t.Context())
		checkNoJobResult(t, result, err)
		b.retired(t)
		if code := b.cmd.ProcessState.ExitCode(); code != 4 {
			t.Fatal("the guest did not end the program", code)
		}
	})
}
