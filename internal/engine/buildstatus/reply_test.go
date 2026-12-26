package buildstatus

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const challenge = "0123456789abcdef0123456789abcdef"

func TestReplies(t *testing.T) {
	if ReplySize >= relay.Limit {
		t.Fatal("no room for the series ordinal")
	}
	for i, want := range []string{
		`{"request":"0123456789abcdef0123456789abcdef","revision":"1a2b3c4d5e6f","build":128,"result":"passed"}` + "       \n",
		`{"request":"0123456789abcdef0123456789abcdef","revision":"000000000001","build":1,"result":"failed"}` + "         \n",
		`{"request":"0123456789abcdef0123456789abcdef","revision":"ffffffffffff","build":4294967295,"result":"passed"}` + "\n",
	} {
		r := examples[i].record
		body, err := Reply(challenge, r)
		if err != nil || len(body) != 110 || !json.Valid(body) || string(body) != want {
			t.Fatalf("reply %d: %q, %v", i, body, err)
		}
		got, err := ParseReply([]byte(want), challenge)
		if err != nil || got != r {
			t.Fatalf("parse %d: %+v, %v", i, got, err)
		}
	}
}

func TestRejectReply(t *testing.T) {
	body, err := Reply(challenge, examples[1].record)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", challenge[:31], challenge + "0", strings.ToUpper(challenge), "z" + challenge[1:]} {
		if _, err := Reply(token, examples[1].record); err == nil {
			t.Errorf("accepted request %q", token)
		}
	}
	if _, err := Reply(challenge, Record{}); err == nil {
		t.Fatal("rendered invalid result")
	}
	if _, err := ParseReply(body, "a"+challenge[1:]); err == nil {
		t.Fatal("accepted a different request")
	}
	frame := string(body)
	for _, bad := range []string{
		challenge, "api:" + challenge, frame[1:], frame + " ", frame[:109] + " ",
		frame[:108] + "\t\n", frame[:108] + "!\n",
		strings.Replace(frame, `"build":1`, `"build":0`, 1),
		strings.Replace(frame, `"failed"`, `"PASSED"`, 1),
		strings.Replace(frame, `"build":1,"result":"failed"`, `"result":"failed","build":1`, 1),
		strings.Replace(frame, "}         ", `,"x":1}   `, 1),
		strings.Replace(frame, "}         ", `,"build":1}`, 1),
	} {
		if _, err := ParseReply([]byte(bad), challenge); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
