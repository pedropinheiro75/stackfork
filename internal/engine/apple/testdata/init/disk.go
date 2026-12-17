package main

import (
	"os"
	"strings"
	"syscall"
	"time"
)

// Only the volume test attaches a device. Refuse a different device,
// including a system disk on a machine with an unexpected configuration.
func exerciseDisk(phase string) {
	deadline := time.Now().Add(time.Second)
	for {
		serial, err := os.ReadFile("/sys/block/vda/serial")
		if err == nil && strings.TrimSpace(string(serial)) == "sf-test-volume" {
			break
		}
		if time.Now().After(deadline) {
			panic("test device absent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	size, err := os.ReadFile("/sys/block/vda/size")
	check(err)
	if strings.TrimSpace(string(size)) != "65536" {
		panic("unexpected disk size")
	}
	check(os.Mkdir("/volumes", 0700))
	check(syscall.Mount("/dev/vda", "/volumes", "ext4", syscall.MS_NOEXEC|syscall.MS_NODEV|syscall.MS_NOSUID, ""))
	const a = "/volumes/a"
	const b = "/volumes/b"
	switch phase {
	case "interrupt":
		check(os.Mkdir(a, 0700))
		check(os.Mkdir(b, 0700))
		syncDir("/volumes")
		stage(a, "first")
		commit(a)
		stage(b, "other")
		commit(b)
		// The new file is durable but is not committed. The launcher will
		// force-stop this VM without shutting down the guest or unmounting.
		stage(a, "partial")
	case "recover":
		expect(a+"/value", "first")
		expect(b+"/value", "other")
		expect(a+"/pending", "partial")
		check(os.Remove(a + "/pending"))
		syncDir(a)
		stage(a, "second")
		commit(a)
	case "verify":
		expect(a+"/value", "second")
		expect(b+"/value", "other")
		for _, dir := range []string{a, b} {
			if _, err := os.Lstat(dir + "/pending"); !os.IsNotExist(err) {
				panic("pending write remains")
			}
		}
	default:
		panic("unknown volume phase")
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
