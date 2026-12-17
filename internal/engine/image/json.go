package image

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

// encoding/json matches fields case-insensitively and merges duplicate
// objects. Refuse ambiguous metadata before decoding any descriptor.
func uniqueKeys(data []byte) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 64 {
			return false
		}
		t, err := d.Token()
		if err != nil {
			return false
		}
		switch t {
		case json.Delim('{'):
			keys := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				k, ok := key.(string)
				// Restrict names to ASCII so all readers agree on folding.
				// Values, including annotation text, can use Unicode.
				for i := 0; i < len(k); i++ {
					if k[i] >= utf8.RuneSelf {
						return false
					}
				}
				k = strings.ToUpper(k)
				if err != nil || !ok || keys[k] || !value(depth+1) {
					return false
				}
				keys[k] = true
			}
		case json.Delim('['):
			for d.More() {
				if !value(depth + 1) {
					return false
				}
			}
		default:
			return true
		}
		_, err = d.Token()
		return err == nil
	}
	if !value(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
