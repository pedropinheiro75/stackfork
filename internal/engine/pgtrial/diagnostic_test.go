package pgtrial

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestDiagnostic(t *testing.T) {
	p := NewProcesses(exec.CommandContext)
	cause := errors.Join(errors.New("client failed"), errors.New("shutdown unconfirmed"))
	if p.Diagnostic(nil) != "" || p.Diagnostic(cause) != "client failed shutdown unconfirmed server= client=" {
		t.Fatal("unexpected diagnostic before launch")
	}
	_, out, server := p.command(context.Background(), "postgres")
	out.Write([]byte("private row"))
	server.Write([]byte("denied\n\x1bdetail"))
	_, _, first := p.command(context.Background(), "psql")
	first.Write([]byte("starting"))
	_, out, client := p.command(context.Background(), "psql")
	out.Write([]byte("private row"))
	client.Write([]byte("bad\tinput\x00\x7f\xff"))
	if got := p.Diagnostic(cause); got != "client failed shutdown unconfirmed server=denied  detail client=bad input   " {
		t.Fatalf("unexpected diagnostic %q", got)
	}
	server.Write([]byte(strings.Repeat("s", 512)))
	client.Write([]byte(strings.Repeat("c", 512)))
	want := strings.Repeat("x", 240) + " server=" + strings.Repeat("s", 512) + " client=" + strings.Repeat("c", 512)
	if got := p.Diagnostic(errors.New(strings.Repeat("x", 500))); got != want || len(got) != 1280 {
		t.Fatal("lost a stderr tail or exceeded the record budget")
	}
}

func TestDiagnosticDuringDrain(t *testing.T) {
	p := NewProcesses(exec.CommandContext)
	_, _, server := p.command(context.Background(), "postgres")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1024 {
			server.Write([]byte("s"))
		}
	}()
	for range 1024 {
		if len(p.Diagnostic(context.DeadlineExceeded)) > 1280 {
			t.Fatal("oversize diagnostic")
		}
	}
	<-done
}
