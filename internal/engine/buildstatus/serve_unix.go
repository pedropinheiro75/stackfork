//go:build darwin || linux

package buildstatus

import (
	"io"
	"os"
	"syscall"
)

// SeriesLimit matches the number of reads on a restored guest pipe.
const SeriesLimit = 32

// Serve handles one operation selected by the trusted launcher. The caller
// holds the volume lease, sets deadlines and closes both ends on return.
// A failed create reply does not mean the write failed.
func (s Store) Serve(operation string, in io.Reader, out io.Writer) error {
	dir, err := os.Lstat(s.Dir)
	if err != nil || dir.Mode() != os.ModeDir|0700 {
		return errFile
	}
	st := dir.Sys().(*syscall.Stat_t)
	if st.Uid != s.UID || st.Gid != s.GID {
		return errFile
	}

	switch operation {
	case "create":
		raw, err := lastRequest(in)
		if err != nil {
			return err
		}
		r, err := ParseRecord(raw)
		if err != nil {
			return err
		}
		if err := s.Create(r); err != nil {
			return err
		}
		return respond(out, raw, r)
	case "read", "series":
		r, err := s.Open()
		if err != nil {
			return err
		}
		if operation == "series" {
			return series(in, out, r)
		}
		request, err := lastRequest(in)
		if err != nil {
			return err
		}
		return respond(out, request, r)
	default:
		return os.ErrInvalid
	}
}

// Wait for EOF before acting on a single request or the final series slot.
func lastRequest(in io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(in, RecordSize+1))
	if err != nil {
		return "", err
	}
	if len(data) != RecordSize {
		return "", os.ErrInvalid
	}
	return string(data), nil
}

func series(in io.Reader, out io.Writer, r Record) error {
	var request [RecordSize]byte
	for i := range SeriesLimit {
		_, err := io.ReadFull(in, request[:])
		if err == io.EOF && i > 0 {
			return nil
		}
		if err != nil {
			return err
		}
		if i == SeriesLimit-1 {
			var extra [1]byte
			if _, err := io.ReadFull(in, extra[:]); err != io.EOF {
				return os.ErrInvalid
			}
		}
		if err := respond(out, string(request[:]), r); err != nil {
			return err
		}
	}
	return nil
}

func respond(out io.Writer, request string, r Record) error {
	body, err := Reply(request, r)
	if err != nil {
		return err
	}
	n, err := out.Write(body)
	if err == nil && n != len(body) {
		return io.ErrShortWrite
	}
	return err
}
