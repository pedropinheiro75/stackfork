// Package pgtrial drives fixed SQL trials in a disposable guest.
package pgtrial

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// Runtime owns one fresh server attempt. Start must refuse TCP and use
// the private socket directory. Each PSQL call starts a fresh pinned client
// with bounded streams and a clean environment. Stop must reap the attempt
// even if Start failed partway and report any unconfirmed shutdown.
// All three operations must honor their context.
type Runtime interface {
	Start(context.Context) error
	PSQL(ctx context.Context, args []string, stdin string) (guest.JobResult, error)
	Stop(context.Context) error
}

// ErrStarting means the server could not yet accept a connection.
// Return it with a zero JobResult. Only the identity query can retry.
var ErrStarting = errors.New("PostgreSQL is starting")

const (
	identity = "SELECT current_setting('server_version_num'), current_database(), current_user, inet_client_addr() IS NULL;\n"
	writeRow = "BEGIN;\nCREATE TABLE public.stackfork_probe (value text NOT NULL);\n" +
		"INSERT INTO public.stackfork_probe VALUES (:'probe');\nCOMMIT;\nSELECT 'committed';\n"
	readRow = "SELECT value FROM public.stackfork_probe;\n"
)

type operation uint8

const (
	checkIdentity operation = iota
	createAndRead
	readOnly
)

// CheckIdentity starts and stops a fresh server without touching the trial
// table. Success requires the pinned local identity and a clean shutdown.
func CheckIdentity(ctx context.Context, server Runtime) error {
	_, err := run(ctx, server, checkIdentity)
	return err
}

// Create returns the value to keep outside the disk only after an
// independent read and a clean stop. Discard the disk on any error.
func Create(ctx context.Context, server Runtime) ([32]byte, error) {
	return run(ctx, server, createAndRead)
}

// Read starts a fresh server and returns its single row after a clean stop.
// The caller must compare the result with the value saved outside the disk.
func Read(ctx context.Context, server Runtime) ([32]byte, error) {
	return run(ctx, server, readOnly)
}

// Reopen checks the saved value without giving it to the client.
func Reopen(ctx context.Context, server Runtime, value [32]byte) error {
	if value == [32]byte{} {
		return errors.New("invalid PostgreSQL trial")
	}
	got, err := Read(ctx, server)
	if err != nil {
		return err
	}
	if got != value {
		return errors.New("unexpected PostgreSQL reply")
	}
	return nil
}

type clientFunc func(sql string, extra ...string) (string, error)

func run(ctx context.Context, server Runtime, op operation) ([32]byte, error) {
	var row [32]byte
	err := withServer(ctx, server, func(client clientFunc) error {
		var err error
		row, err = query(client, op)
		return err
	})
	if err != nil {
		return [32]byte{}, err
	}
	return row, nil
}

func withServer(ctx context.Context, server Runtime, serve func(clientFunc) error) (err error) {
	if _, ok := ctx.Deadline(); !ok || server == nil {
		return errors.New("invalid PostgreSQL trial")
	}
	if err := expired(ctx); err != nil {
		return err
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if server.Stop(stop) != nil || expired(stop) != nil {
			err = errors.Join(err, errors.New("PostgreSQL shutdown unconfirmed"))
		}
		if cause := expired(ctx); cause != nil && !errors.Is(err, cause) {
			err = errors.Join(cause, err)
		}
	}()
	if server.Start(ctx) != nil {
		return errors.New("PostgreSQL start failed")
	}
	client := func(sql string, extra ...string) (string, error) {
		for {
			if err := expired(ctx); err != nil {
				return "", err
			}
			args := []string{"-X", "-w", "-qAt", "-h", "/run/pgtrial", "-p", "5432", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}
			result, err := server.PSQL(ctx, append(args, extra...), sql)
			if result.ExitCode != 0 || len(result.Stderr) != 0 {
				return "", errors.New("PostgreSQL client failed")
			}
			if sql == identity && err == ErrStarting && len(result.Stdout) == 0 {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(50 * time.Millisecond):
					continue
				}
			}
			if err != nil {
				return "", errors.New("unexpected PostgreSQL reply")
			}
			return string(result.Stdout), expired(ctx)
		}
	}
	reply, err := client(identity)
	if err != nil {
		return err
	}
	if reply != "170012|postgres|postgres|t\n" {
		return errors.New("unexpected PostgreSQL identity")
	}
	return serve(client)
}

func query(client clientFunc, op operation) ([32]byte, error) {
	var row [32]byte
	var value [32]byte
	switch op {
	case checkIdentity:
		return row, nil
	case createAndRead:
		rand.Read(value[:])
		if value == [32]byte{} {
			return row, errors.New("invalid PostgreSQL trial")
		}
		reply, err := client(writeRow, "-v", "probe="+hex.EncodeToString(value[:]))
		if err != nil {
			return row, err
		}
		if reply != "committed\n" {
			return row, errors.New("unexpected PostgreSQL commit reply")
		}
	case readOnly:
		// Read the existing row without supplying the expected value.
	default:
		return row, errors.New("invalid PostgreSQL trial")
	}
	reply, err := client(readRow)
	if err != nil {
		return row, err
	}
	const width = 2 * len(row)
	if len(reply) != width+1 || reply[width] != '\n' {
		return row, errors.New("invalid PostgreSQL row length")
	}
	if _, err := hex.Decode(row[:], []byte(reply[:width])); err != nil || row == [32]byte{} ||
		hex.EncodeToString(row[:]) != reply[:width] || op == createAndRead && row != value {
		return [32]byte{}, errors.New("unexpected PostgreSQL row")
	}
	return row, nil
}

func expired(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}
