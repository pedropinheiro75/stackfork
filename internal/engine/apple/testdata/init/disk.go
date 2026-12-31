package main

import (
	"encoding/binary"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// Refuse any device without the expected test serial and size.
func mountDisk() {
	mountTestDisk("sf-test-volume", "65536")
}

func mountTestDisk(serialID, sectors string) {
	deadline := time.Now().Add(time.Second)
	for {
		serial, err := os.ReadFile("/sys/block/vda/serial")
		if err == nil && strings.TrimSpace(string(serial)) == serialID {
			break
		}
		if time.Now().After(deadline) {
			panic("test device absent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	size, err := os.ReadFile("/sys/block/vda/size")
	check(err)
	if strings.TrimSpace(string(size)) != sectors {
		panic("unexpected disk size")
	}
	check(os.Mkdir("/volumes", 0700))
	check(syscall.Mount("/dev/vda", "/volumes", "ext4", syscall.MS_NOEXEC|syscall.MS_NODEV|syscall.MS_NOSUID, "usrquota"))
}

func exerciseDisk(phase string) {
	mountDisk()
	if phase == "interrupt" {
		check(guest.VolumeA.Create())
		check(guest.VolumeB.Create())
		syncDir("/volumes")
	}
	volumeLimits(phase == "interrupt", "/volumes/a", "/volumes/b")
}

// Only unprivileged children read or write the application data.
func exerciseData(mode, phase string) {
	const dir = "/data"
	if phase == "" {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			panic("unexpected data mount")
		}
		return
	}
	var fs syscall.Statfs_t
	check(syscall.Statfs(dir, &fs))
	const required = syscall.MS_NOEXEC | syscall.MS_NODEV | syscall.MS_NOSUID
	if fs.Flags&required != required {
		panic("unsafe data mount")
	}
	if phase == "recover" && mode == "graceful" {
		// The other job has already written under its own limits while
		// this owner still has no room for another block.
		checkRetainedLimit()
	}
	if phase != "interrupt" || mode != "graceful" {
		exerciseLimits(false)
	}
	if mode == "forced" {
		if phase == "interrupt" {
			stage(dir, "other")
			commit(dir)
		}
		expect(dir+"/value", "other")
	} else if mode == "graceful" {
		switch phase {
		case "interrupt":
			stage(dir, "first")
			commit(dir)
			// The launcher will force-stop this VM before the rename.
			stage(dir, "partial")
			exerciseLimits(true)
			return
		case "recover":
			expect(dir+"/value", "first")
			expect(dir+"/pending", "partial")
			check(os.Remove(dir + "/pending"))
			syncDir(dir)
			stage(dir, "second")
			commit(dir)
		case "verify", "restore":
			expect(dir+"/value", "second")
		default:
			panic("unknown volume phase")
		}
	} else {
		panic("unexpected volume owner")
	}
	if _, err := os.Lstat(dir + "/pending"); !os.IsNotExist(err) {
		panic("pending write remains")
	}
}

func expect(path, want string) {
	b, err := os.ReadFile(path)
	check(err)
	if string(b) != want {
		panic("volume mismatch")
	}
}

func syncDir(dir string) {
	f, err := os.Open(dir)
	check(err)
	check(f.Sync())
	check(f.Close())
}

func stage(dir, value string) {
	f, err := os.OpenFile(dir+"/pending", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	check(err)
	_, err = f.WriteString(value)
	check(err)
	check(f.Sync())
	check(f.Close())
	syncDir(dir)
}

func commit(dir string) {
	check(os.Rename(dir+"/pending", dir+"/value"))
	syncDir(dir)
}

// Keep a branch marker and the last launch generation on the test disk.
// The supervisor checks them before opening a service or requesting a file.
func checkoutDisk(phase string, generation uint64) func() {
	marker, err := os.ReadFile("/checkout")
	check(err)
	check(os.Remove("/checkout"))
	if len(marker) != 32 {
		panic("bad checkout marker")
	}
	mountDisk()
	const dir = "/volumes/checkout"
	record := func(n uint64) string { return string(binary.BigEndian.AppendUint64(marker, n)) }
	// Only the standalone cycle boots directly from the initial stop.
	switch phase {
	case probe.CycleCreate, "checkout-interrupt", "checkout-shared", "checkout-fail", probe.RetryPhase:
		first := uint64(3)
		if phase == probe.CycleCreate {
			first = 2
		}
		if generation != first {
			panic("wrong initial generation")
		}
		check(guest.VolumeA.Create())
		check(os.Mkdir(dir, 0700))
		syncDir("/volumes")
	case probe.CycleRead, probe.CycleWarm:
		if generation != 3 {
			panic("wrong cycle wake generation")
		}
		expect(dir+"/value", record(2))
	case probe.CycleContinue:
		if generation < 4 {
			panic("wrong continuation generation")
		}
		expect(dir+"/value", record(generation-1))
	case probe.CycleAgain, "checkout-recover":
		if generation != 4 {
			panic("wrong recovery generation")
		}
		expect(dir+"/value", record(3))
	case "checkout-restore", "checkout-retry":
		if generation != 5 {
			panic("wrong restore generation")
		}
		expect(dir+"/value", record(4))
	case "checkout-wake":
		if generation != 6 {
			panic("wrong wake generation")
		}
		expect(dir+"/value", record(5))
	default:
		panic("unexpected checkout phase")
	}
	shared := phase == "checkout-shared" || phase == "checkout-fail" || phase == probe.RetryPhase
	volumeLimits(phase == probe.CycleCreate || phase == "checkout-interrupt" || shared, "/volumes/a")
	stage(dir, record(generation))
	commit(dir)
	if !shared {
		return nil
	}
	// Advance the on-disk generation once per replacement without a reboot.
	return func() {
		expect(dir+"/value", record(generation))
		volumeLimits(false, "/volumes/a")
		generation++
		stage(dir, record(generation))
		commit(dir)
		expect(dir+"/value", record(generation))
	}
}
