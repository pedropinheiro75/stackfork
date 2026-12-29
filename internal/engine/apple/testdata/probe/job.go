package probe

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// The host sends one request before the control session starts: a random
// challenge and its MAC. The guest runs the job and sends one reply: a
// header, both streams and a MAC over all of it. Both MACs cover the image
// digest. The reply also covers the challenge. Nothing is encrypted.
const (
	jobVersion = 1
	jobHeader  = 12 // Version, exit code, two zero bytes and two lengths.
	macSize    = sha256.Size
)

var ErrJob = errors.New("invalid guest job exchange")

// JobKey belongs to one job in one boot. Each side clears its copy after
// the first attempt, and a cleared key is refused.
type JobKey [32]byte

func NewJobKey() JobKey {
	var key JobKey
	rand.Read(key[:])
	return key
}

func (k *JobKey) mac(message, image string, parts ...[]byte) []byte {
	mac := hmac.New(sha256.New, k[:])
	mac.Write([]byte("stackfork/test/job-" + message + "/v1"))
	pin := sha256.Sum256([]byte(image))
	mac.Write(pin[:])
	for _, part := range parts {
		mac.Write(part)
	}
	return mac.Sum(nil)
}

func setJobDeadline(ctx context.Context, wire control.Stream) error {
	deadline, _ := ctx.Deadline()
	return wire.SetDeadline(deadline)
}

func sendJob(wire control.Stream, parts ...[]byte) error {
	for _, part := range parts {
		n, err := wire.Write(part)
		if err != nil {
			return err
		}
		if n != len(part) {
			return io.ErrShortWrite
		}
	}
	return nil
}

// RequestJob asks the guest for its only job run. An error leaves the
// outcome unknown, so never repeat the request. Even with a result, the
// caller must still wait for a clean guest shutdown. Canceling ctx closes
// the wire.
func RequestJob(ctx context.Context, wire control.Stream, key *JobKey, image string) (result guest.JobResult, err error) {
	defer clear(key[:])
	if *key == (JobKey{}) || image == "" {
		return guest.JobResult{}, ErrJob
	}
	stop := context.AfterFunc(ctx, func() { wire.Close() })
	defer stop()
	defer func() {
		if ctx.Err() != nil {
			result, err = guest.JobResult{}, ctx.Err()
		}
	}()
	if err := setJobDeadline(ctx, wire); err != nil {
		return guest.JobResult{}, err
	}
	var challenge [32]byte
	rand.Read(challenge[:])
	if err := sendJob(wire, challenge[:], key.mac("request", image, challenge[:])); err != nil {
		return guest.JobResult{}, err
	}
	var header [jobHeader]byte
	if _, err := io.ReadFull(wire, header[:]); err != nil {
		return guest.JobResult{}, err
	}
	stdout, stderr := binary.BigEndian.Uint32(header[4:]), binary.BigEndian.Uint32(header[8:])
	// Check the lengths before allocating. They aren't authenticated yet.
	if header[0] != jobVersion || header[2] != 0 || header[3] != 0 || stdout > guest.OutputLimit || stderr > guest.OutputLimit {
		return guest.JobResult{}, ErrJob
	}
	body := make([]byte, int(stdout)+int(stderr)+macSize)
	if _, err := io.ReadFull(wire, body); err != nil {
		return guest.JobResult{}, err
	}
	output, mac := body[:len(body)-macSize], body[len(body)-macSize:]
	if !hmac.Equal(mac, key.mac("reply", image, challenge[:], header[:], output)) {
		return guest.JobResult{}, ErrJob
	}
	return guest.JobResult{Stdout: output[:stdout:stdout], Stderr: output[stdout:], ExitCode: header[1]}, nil
}

// ServeJob waits for the request and calls run at most once. It cancels run
// when the host disconnects or sends anything more. It sends no reply if
// run fails. The wire stays open for the control session after a nil error.
func ServeJob(ctx context.Context, wire control.Stream, key *JobKey, image string, run func(context.Context) (guest.JobResult, error)) error {
	defer clear(key[:])
	if *key == (JobKey{}) || image == "" || run == nil {
		return ErrJob
	}
	stop := context.AfterFunc(ctx, func() { wire.Close() })
	defer stop()
	if err := setJobDeadline(ctx, wire); err != nil {
		return err
	}
	var request [32 + macSize]byte
	if _, err := io.ReadFull(wire, request[:]); err != nil {
		return err
	}
	challenge := request[:32]
	if !hmac.Equal(request[32:], key.mac("request", image, challenge)) {
		return ErrJob
	}
	result, err := watchJob(ctx, wire, run)
	if err != nil {
		return err
	}
	if len(result.Stdout) > guest.OutputLimit || len(result.Stderr) > guest.OutputLimit {
		return ErrJob
	}
	header := [jobHeader]byte{jobVersion, result.ExitCode}
	binary.BigEndian.PutUint32(header[4:], uint32(len(result.Stdout)))
	binary.BigEndian.PutUint32(header[8:], uint32(len(result.Stderr)))
	mac := key.mac("reply", image, challenge, header[:], result.Stdout, result.Stderr)
	if err := setJobDeadline(ctx, wire); err != nil {
		return err
	}
	if err := sendJob(wire, header[:], result.Stdout, result.Stderr, mac); err != nil {
		return err
	}
	return ctx.Err()
}

// watchJob reads from the wire during the run. The host has nothing to send
// until it gets the reply, so any end of this read is a lost host, except
// for the deadline set here after the run.
func watchJob(ctx context.Context, wire control.Stream, run func(context.Context) (guest.JobResult, error)) (guest.JobResult, error) {
	if err := wire.SetDeadline(time.Time{}); err != nil {
		return guest.JobResult{}, err
	}
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		var extra [1]byte
		n, err := wire.Read(extra[:])
		if n != 0 {
			err = ErrJob
		}
		cancel()
		ended <- err
	}()
	result, err := run(call)
	// Don't use a fixed past time. The clock of a new guest can be unset.
	expired := wire.SetDeadline(time.Now())
	if expired != nil {
		wire.Close()
	}
	lost := <-ended
	if err != nil {
		return guest.JobResult{}, err
	}
	if expired != nil || !errors.Is(lost, os.ErrDeadlineExceeded) {
		return guest.JobResult{}, errors.Join(ErrJob, expired, lost)
	}
	return result, nil
}
