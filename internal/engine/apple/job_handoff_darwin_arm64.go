package apple

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The helper and the process that started it share one private connection. The
// helper sends the identities of the socket and the boot files that it created,
// and then waits. It accepts no client before the other side has found the same
// files, printed the URL and sent jobAdmit. Both can then remove exactly these
// files, whichever process is left.
//
// The record has one line for each file, with its device, inode and name, and
// ends with an empty line. The first line is the socket, the second one the
// boot directory, and the rest are the files in it.
const (
	jobAdmit       = "go\n"
	jobRecordLimit = 8 << 10
	jobBootName    = "boot"

	// jobHandoffLimit covers the checks and the URL of the other side.
	jobHandoffLimit = 10 * time.Second
)

var errJobHandoff = errors.New("invalid job handoff")

type jobRecord struct {
	socket, boot fileID
	files        []jobFile
}

// jobSocket returns a private connection and the end for a child process.
func jobSocket() (net.Conn, *os.File, error) {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
	own, peer := os.NewFile(uintptr(pair[0]), "own"), os.NewFile(uintptr(pair[1]), "peer")
	conn, err := net.FileConn(own)
	own.Close()
	if err != nil {
		peer.Close()
		return nil, nil, err
	}
	return conn, peer, nil
}

// limitConn ends every operation on the connection once ctx ends.
func limitConn(ctx context.Context, conn net.Conn) (stop func() bool) {
	return context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
}

func writeJobRecord(w io.Writer, record jobRecord) error {
	var text strings.Builder
	line := func(id fileID, name string) { fmt.Fprintf(&text, "%d %d %s\n", id.dev, id.ino, name) }
	line(record.socket, jobSocketName)
	line(record.boot, ".")
	for _, f := range record.files {
		line(f.id, f.name)
	}
	_, err := io.WriteString(w, text.String()+"\n")
	return err
}

func readJobRecord(r io.Reader) (record jobRecord, err error) {
	in := bufio.NewReader(io.LimitReader(r, jobRecordLimit))
	for n := 0; ; n++ {
		line, err := in.ReadString('\n')
		if err != nil {
			return jobRecord{}, errJobHandoff
		}
		if line == "\n" && n >= 2 {
			return record, nil
		}
		fields := strings.Split(strings.TrimSuffix(line, "\n"), " ")
		if len(fields) != 3 {
			return jobRecord{}, errJobHandoff
		}
		dev, devErr := strconv.ParseInt(fields[0], 10, 32)
		ino, inoErr := strconv.ParseUint(fields[1], 10, 64)
		id, name := fileID{int32(dev), ino}, fields[2]
		switch {
		case devErr != nil || inoErr != nil:
			return jobRecord{}, errJobHandoff
		case n == 0 && name == jobSocketName:
			record.socket = id
		case n == 1 && name == ".":
			record.boot = id
		case n >= 2 && name != "." && filepath.IsLocal(name) && filepath.Clean(name) == name &&
			!slices.ContainsFunc(record.files, func(f jobFile) bool { return f.name == name }):
			record.files = append(record.files, jobFile{name: name, id: id})
		default:
			return jobRecord{}, errJobHandoff
		}
	}
}

// awaitAdmission returns nil only if the other side has taken over the record.
func awaitAdmission(r io.Reader) error {
	reply := make([]byte, len(jobAdmit))
	if _, err := io.ReadFull(r, reply); err != nil || string(reply) != jobAdmit {
		return errJobHandoff
	}
	return nil
}

// adopt takes over the helper's boot directory. Any returned directory is the
// recorded one, also with an error, so the caller can remove its files.
func (d *jobDir) adopt(record jobRecord) (*jobDir, error) {
	boot, err := d.child(jobBootName)
	if err != nil {
		return nil, err
	}
	if boot.id != record.boot {
		boot.close()
		return nil, errJobReplaced
	}
	var failure error
	for _, f := range record.files {
		var err error
		f.file, err = boot.hold(f)
		failure = errors.Join(failure, err)
		boot.files = append(boot.files, f)
	}
	return boot, failure
}
