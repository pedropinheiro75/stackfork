//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

// statusRequest returns the record from the Docker reply. Each read must
// answer a fresh challenge, even after the explicit return to Docker.
func statusRequest(t *testing.T, target, method, body string, status int, want string) string {
	t.Helper()
	var challenge string
	if method == http.MethodGet {
		var token [16]byte
		rand.Read(token[:])
		challenge = hex.EncodeToString(token[:])
	}
	reply := dockerRequest(t, target, method, body, challenge, status, buildstatus.ReplySize)
	if status != http.StatusOK {
		if len(reply) != 0 {
			t.Fatal("unexpected body on a refused status request")
		}
		return ""
	}
	if method == http.MethodPut {
		challenge = body
	}
	entry, ok := acknowledgedStatus(reply, challenge, want)
	if !ok {
		t.Fatal("Docker did not confirm the expected build record")
	}
	return entry
}

func acknowledgedStatus(reply []byte, challenge, want string) (string, bool) {
	record, err := buildstatus.ParseReply(reply, challenge)
	if err != nil {
		return "", false
	}
	entry, err := record.Encode()
	if err != nil || entry != want {
		return "", false
	}
	return entry, true
}

func TestAcknowledgedStatus(t *testing.T) {
	const entry = "01011a2b3c4d5e6f0000000100000000"
	const request = "0123456789abcdef0123456789abcdef"
	record := buildstatus.Record{Revision: "1a2b3c4d5e6f", Build: 1, Result: "passed"}
	frame, err := buildstatus.Reply(request, record)
	if err != nil {
		t.Fatal("cannot build a status reply")
	}
	if got, ok := acknowledgedStatus(frame, request, entry); !ok || got != entry {
		t.Fatal("lost the acknowledged record")
	}
	for _, tc := range []struct {
		name          string
		frame         []byte
		request, want string
	}{
		{"stale", frame, "f" + request[1:], entry},
		{"result", frame, request, "0102" + entry[4:]},
		{"revision", frame, request, entry[:4] + "2" + entry[5:]},
		{"number", frame, request, entry[:23] + "2" + entry[24:]},
		{"short", frame[:len(frame)-1], request, entry},
		{"long", append(frame, ' '), request, entry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := acknowledgedStatus(tc.frame, tc.request, tc.want); ok || got != "" {
				t.Fatal("accepted a different or incomplete status reply")
			}
		})
	}
}
