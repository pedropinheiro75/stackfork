package guest

import (
	"regexp"
	"testing"
)

func TestHelloBlobs(t *testing.T) {
	names := HelloBlobs()
	if HelloPin() != "sha256:"+names[0] {
		t.Error("the first file is not the manifest")
	}
	seen := map[string]bool{helloSHA256: true}
	for _, name := range names {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(name) || seen[name] {
			t.Error("invalid or repeated digest", name)
		}
		seen[name] = true
	}
}

func TestEndedProcess(t *testing.T) {
	for _, tc := range []struct {
		stat, name string
		ended      bool
	}{
		{"7 (hello) Z 1 7 7 0", "hello", true},
		{"7 (init) Z 1 7 7 0", "init", true},
		{"7 (hello) S 1 7 7 0", "hello", false},
		{"7 (hello) T 1 7 7 0", "hello", false},
		// A process can choose a name that looks like the rest of the line.
		{"7 (hello) Z 1) S 1 7 7 0", "hello) Z 1", false},
		{"7 (a) (hello) Z 1 7 7 0", "a) (hello", true},
		{"7 () Z 1", "", true},
		{"7 (hello)", "", false},
		{"7 hello) Z 1", "", false},
		{") Z (", "", false},
		{"", "", false},
	} {
		if name, ended := endedProcess(tc.stat); name != tc.name || ended != tc.ended {
			t.Errorf("%q: %q %t", tc.stat, name, ended)
		}
	}
}
