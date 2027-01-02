//go:build linux || darwin

package pgtrial

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestVisitExitSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, start := visitStart(t)
	route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
	host, guest := visitRouteLinks(t, route)
	boot := VisitBoot{Fresh: true, Control: [32]byte{1}}
	db := visitFixture{fixture: fixture{t: t}, initial: "0\n", receipts: []string{"committed|1\n"}}
	in, send := visitPipe(t)
	read, out := visitPipe(t)
	req, write := visitPipe(t)
	receive, res := visitPipe(t)
	want := VisitExit{[32]byte{2}, JobUsage{80 << 20, 25e6}, JobUsage{24 << 20, 20e6}}
	done := make(chan error, 1)
	go func() {
		got, err := ReceiveVisitBoot(ctx, guest, route, boot.Control)
		if err != nil {
			done <- err
			return
		}
		jobs := make(chan error, 2)
		go func() { jobs <- ServeVisitPipes(ctx, &db, got.Fresh, req, res) }()
		go func() { jobs <- RunVisitApp(ctx, got.Prior, in, out, write, receive) }()
		err = ServeVisitAppSession(ctx, guest, got.Prior, send, read)
		if err = errors.Join(err, <-jobs, <-jobs); err != nil {
			guest.Close()
			done <- err
			return
		}
		done <- ReportVisitExit(ctx, guest, want.Control, JobExit{Reaped: true, Usage: want.Database}, JobExit{Reaped: true, Usage: want.Application})
	}()
	client, err := boot.OpenClient(ctx, host, store, start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.VisitJSON(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := client.StopWithReceipt(ctx)
	if peer := <-done; err != nil || peer != nil || got != want {
		t.Fatal(got, err, peer)
	}
	if _, err := client.StopWithReceipt(ctx); err == nil {
		t.Fatal("reused client")
	}
}

func TestVisitExitJobs(t *testing.T) {
	good := JobExit{Reaped: true, Usage: JobUsage{1, 1}}
	for _, bad := range []JobExit{
		{Usage: good.Usage},
		{Reaped: true, Status: syscall.WaitStatus(1 << 8), Usage: good.Usage},
		{Reaped: true, Status: syscall.WaitStatus(syscall.SIGKILL), Usage: good.Usage},
		{Reaped: true, OOMKills: 1, Usage: good.Usage},
		{Reaped: true, Usage: JobUsage{1, 0}},
		{Reaped: true, Usage: JobUsage{0, 1}},
		{Reaped: true, Usage: JobUsage{80<<20 + 1, 1}},
		{Reaped: true, Usage: JobUsage{1, 25e6 + 1}},
	} {
		for _, pair := range [][2]JobExit{{bad, good}, {good, bad}} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			host, guest := visitLinks(t)
			err := ReportVisitExit(ctx, guest, [32]byte{2}, pair[0], pair[1])
			cancel()
			if err != relay.ErrProtocol {
				t.Fatal(pair, err)
			}
			requireVisitClosure(t, host)
		}
	}
}

func requireVisitClosure(t *testing.T, link *relay.Link) {
	t.Helper()
	select {
	case <-link.Done():
	case <-time.After(time.Second):
		t.Fatal("link still open")
	}
	var b [1]byte
	if n, err := link.Read(b[:]); n != 0 || (err != io.EOF && err != relay.ErrProtocol) {
		t.Fatal("unexpected data", b, err)
	}
}

func TestVisitExitRefusal(t *testing.T) {
	for _, name := range []string{"stop", "tag", "stale", "empty", "memory", "cpu", "short", "cancel"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			host, guest := visitLinks(t)
			client := VisitClient{link: host, control: [32]byte{1}, total: 7}
			done := make(chan error, 1)
			go func() {
				got, err := client.StopWithReceipt(ctx)
				if got != (VisitExit{}) {
					t.Error("published failed receipt", got)
				}
				done <- err
			}()
			err := guest.Respond(ctx, 2, func(_ context.Context, data []byte) ([]byte, error) {
				if !bytes.Equal(data, visitFrame('S', 7)) {
					return nil, relay.ErrProtocol
				}
				if name == "stop" {
					return visitFrame('D', 6), nil
				}
				return visitFrame('D', 7), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			exit := VisitExit{[32]byte{2}, JobUsage{1, 1}, JobUsage{1, 1}}
			switch name {
			case "stale":
				exit.Control = [32]byte{1}
			case "empty":
				exit.Control = [32]byte{}
			case "memory":
				exit.Application.PeakBytes = 24<<20 + 1
			case "cpu":
				exit.Application.CPUUsec = 20e6 + 1
			}
			frame, err := binary.Append([]byte{'E'}, binary.BigEndian, exit)
			if err != nil {
				t.Fatal(err)
			}
			if name == "tag" {
				frame[0] = 'X'
			}
			if name == "short" || name == "cancel" {
				frame = frame[:8]
			}
			if name != "stop" {
				if _, err = guest.Write(frame); err != nil {
					t.Fatal(err)
				}
			}
			if name == "short" {
				guest.Close()
			}
			if name == "cancel" {
				cancel()
			}
			if err := <-done; err == nil || client.link != nil || ctx.Err() == context.DeadlineExceeded {
				t.Fatal("accepted invalid exit or timed out", err)
			}
			requireVisitClosure(t, guest)
		})
	}
}

func TestVisitExitAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host, guest := visitLinks(t)
	done := make(chan error, 1)
	job := JobExit{Reaped: true, Usage: JobUsage{1, 1}}
	go func() { done <- ReportVisitExit(ctx, guest, [32]byte{2}, job, job) }()
	var frame [65]byte
	if _, err := io.ReadFull(host, frame[:]); err != nil || frame[0] != 'E' {
		t.Fatal(err)
	}
	if _, err := host.Write([]byte{'X'}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != relay.ErrProtocol {
		t.Fatal(err)
	}
	requireVisitClosure(t, host)
}

func TestVisitExitRequiresDeadline(t *testing.T) {
	host, guest := visitLinks(t)
	client := VisitClient{link: host, control: [32]byte{1}}
	if got, err := client.StopWithReceipt(context.Background()); err == nil || got != (VisitExit{}) || client.link != nil {
		t.Fatal(got, err)
	}
	requireVisitClosure(t, guest)
}
