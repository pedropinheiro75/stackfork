//go:build linux || darwin

package guest

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func TestCounterImage(t *testing.T) {
	program := []byte("inert fixture")
	pin := fmt.Sprintf("%x", sha256.Sum256(program))
	image, err := loadCounterImage(program, pin)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := LoadCounterImage(program); err == nil || got.program != nil {
		t.Fatal("accepted an unpinned program")
	}
	program[0]++
	if string(image.program) != "inert fixture" {
		t.Fatal("image retained the input buffer")
	}
	if got, err := loadCounterImage(program, pin); err == nil || got.program != nil {
		t.Fatal("accepted a changed program")
	}
	for _, size := range []int{0, 4<<20 + 1} {
		data := make([]byte, size)
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		if got, err := loadCounterImage(data, digest); err == nil || got.program != nil {
			t.Fatalf("accepted %d bytes", size)
		}
	}
}
