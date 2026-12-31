package main

import (
	"errors"
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

// Linux UAPI linux/quota.h, struct if_dqblk. Hard block limits use KiB.
type userQuota struct {
	blockHard, blockSoft, bytes  uint64
	inodeHard, inodeSoft, inodes uint64
	blockTime, inodeTime         uint64
	valid                        uint32
}

const (
	limitKiB    = 128
	limitInodes = 16
	blockProbe  = "/data/blocks"
)

// Only guest PID 1 configures quotas, before jobs start. Each fixture
// has its own stable outer UID and no access to the other data directory.
func volumeLimits(firstBoot bool, dirs ...string) {
	checkVolumeLimits(firstBoot, limitKiB, limitInodes, dirs...)
}

func checkVolumeLimits(firstBoot bool, kib, inodes uint64, dirs ...string) {
	const (
		getUser = 0x800007 << 8 // QCMD(Q_GETQUOTA, USRQUOTA)
		setUser = 0x800008 << 8 // QCMD(Q_SETQUOTA, USRQUOTA)
		limits  = 1 | 4         // QIF_BLIMITS | QIF_ILIMITS
	)
	dev, err := syscall.BytePtrFromString("/dev/vda")
	check(err)
	apply := func(cmd uintptr, uid uint32, q *userQuota) {
		_, _, errno := syscall.Syscall6(syscall.SYS_QUOTACTL, cmd, uintptr(unsafe.Pointer(dev)), uintptr(uid), uintptr(unsafe.Pointer(q)), 0, 0)
		if errno != 0 {
			panic(errno)
		}
	}
	for i, dir := range dirs {
		var st syscall.Stat_t
		check(syscall.Lstat(dir, &st))
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR || st.Uid != 2_000_001+uint32(i) {
			panic("unexpected quota owner")
		}
		if firstBoot {
			apply(setUser, st.Uid, &userQuota{blockHard: kib, inodeHard: inodes, valid: limits})
		}
		var q userQuota
		apply(getUser, st.Uid, &q)
		if q.valid&limits != limits || q.blockHard != kib || q.inodeHard != inodes || q.blockSoft != 0 || q.inodeSoft != 0 {
			panic("missing volume limits")
		}
	}
	if firstBoot {
		syscall.Sync()
	}
}

func checkRetainedLimit() {
	f, err := os.OpenFile(blockProbe, os.O_WRONLY|os.O_APPEND, 0)
	check(err)
	var block [4096]byte
	n, err := f.Write(block[:])
	check(f.Close())
	if n != 0 || !errors.Is(err, syscall.EDQUOT) {
		panic("lost block limit after recovery")
	}
	check(os.Remove(blockProbe))
}

// Each unprivileged job must encounter a quota error while the disk
// still has space for the other job and the supervisor.
func exerciseLimits(retainBlocks bool) {
	f, err := os.OpenFile(blockProbe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	check(err)
	var block [4096]byte
	for n := 0; ; n++ {
		_, err := f.Write(block[:])
		if errors.Is(err, syscall.EDQUOT) && n > 0 {
			break
		}
		check(err)
		if n >= limitKiB/4 {
			panic("missing block limit")
		}
	}
	check(f.Sync())
	check(f.Close())
	if !retainBlocks {
		check(os.Remove(blockProbe))
	}
	name := func(i int) string { return "/data/inode-" + strconv.Itoa(i) }
	n := 0
	for ; n <= limitInodes; n++ {
		f, err := os.OpenFile(name(n), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, syscall.EDQUOT) && n > 0 {
			break
		}
		check(err)
		check(f.Close())
	}
	if n > limitInodes {
		panic("missing inode limit")
	}
	for i := range n {
		check(os.Remove(name(i)))
	}
	syncDir("/data")
}
