package pgtrial

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCheckIdentity(t *testing.T) {
	for _, failure := range []string{"success", "retry", "start", "identity", "partial", "starting exit",
		"starting diagnostic", "cancel ready", "cancel stop", "stop"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			f := &fixture{t: t, fail: failure, cancel: cancel}
			err := CheckIdentity(ctx, f)
			want := "start ready stop"
			switch failure {
			case "start":
				want = "start stop"
			case "retry":
				want = "start ready ready stop"
			}
			if (err == nil) != (failure == "success" || failure == "retry") ||
				strings.Join(f.calls, " ") != want || f.row != "" {
				t.Fatal(f.calls, err)
			}
			if strings.HasPrefix(failure, "cancel") && !errors.Is(err, context.Canceled) {
				t.Fatal("lost cancellation", err)
			}
		})
	}
}

func TestCheckIdentityDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{t: t, fail: "starting"}
		if CheckIdentity(context.Background(), f) == nil || len(f.calls) != 0 {
			t.Fatal("started without a deadline")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 125*time.Millisecond)
		defer cancel()
		if err := CheckIdentity(ctx, f); !errors.Is(err, context.DeadlineExceeded) ||
			strings.Join(f.calls, " ") != "start ready ready ready stop" {
			t.Fatal(f.calls, err)
		}
	})
}
