// Package pgtrial drives one fixed SQL trial in a disposable guest.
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

// ErrStarting means the socket was unavailable before a connection.
// Return it with a zero JobResult. Only the identity query can retry.
var ErrStarting = errors.New("PostgreSQL is starting")

const (
	identity = "SELECT current_setting('server_version_num'), current_database(), current_user, inet_client_addr() IS NULL;\n"
	writeRow = "BEGIN;\nCREATE TABLE public.stackfork_probe (value text NOT NULL);\n" +
		"INSERT INTO public.stackfork_probe VALUES (:'probe');\nCOMMIT;\nSELECT 'committed';\n"
	readRow = "SELECT value FROM public.stackfork_probe;\n"
)

// Create returns the value to keep outside the disk only after an
// independent read and a clean stop. Discard the disk on any error.
func Create(ctx context.Context, server Runtime) ([32]byte, error) {
	var value [32]byte
	rand.Read(value[:])
	if err := run(ctx, server, value, true); err != nil {
		return [32]byte{}, err
	}
	return value, nil
}

// Reopen checks the saved value without giving it to the client.
func Reopen(ctx context.Context, server Runtime, value [32]byte) error {
	return run(ctx, server, value, false)
}

func run(ctx context.Context, server Runtime, value [32]byte, create bool) (err error) {
	if _, ok := ctx.Deadline(); !ok || server == nil || value == [32]byte{} {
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

	client := func(sql, want string, extra ...string) error {
		for {
			if err := expired(ctx); err != nil {
				return err
			}
			args := []string{"-X", "-w", "-qAt", "-h", "/run/pgtrial", "-p", "5432", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}
			result, err := server.PSQL(ctx, append(args, extra...), sql)
			if result.ExitCode != 0 || len(result.Stderr) != 0 {
				return errors.New("PostgreSQL client failed")
			}
			if sql == identity && err == ErrStarting && len(result.Stdout) == 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(50 * time.Millisecond):
					continue
				}
			}
			if err != nil || string(result.Stdout) != want {
				return errors.New("unexpected PostgreSQL reply")
			}
			return expired(ctx)
		}
	}
	if err := client(identity, "170012|postgres|postgres|t\n"); err != nil {
		return err
	}
	expected := hex.EncodeToString(value[:])
	if create {
		if err := client(writeRow, "committed\n", "-v", "probe="+expected); err != nil {
			return err
		}
	}
	return client(readRow, expected+"\n")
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
