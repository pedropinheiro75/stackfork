package buildstatus

import (
	"strings"
	"testing"
)

var examples = []struct {
	record Record
	wire   string
}{
	{Record{"1a2b3c4d5e6f", 128, "passed"}, "01011a2b3c4d5e6f0000008000000000"},
	{Record{"000000000001", 1, "failed"}, "01020000000000010000000100000000"},
	{Record{"ffffffffffff", 4294967295, "passed"}, "0101ffffffffffffffffffff00000000"},
}

func TestRecords(t *testing.T) {
	for _, x := range examples {
		if wire, err := x.record.Encode(); err != nil || wire != x.wire {
			t.Errorf("encode %+v: %q, %v", x.record, wire, err)
		}
		if r, err := ParseRecord(x.wire); err != nil || r != x.record {
			t.Errorf("decode %q: %+v, %v", x.wire, r, err)
		}
	}
}

func TestInvalidRecord(t *testing.T) {
	wire := examples[0].wire
	for _, s := range []string{
		wire[:31], wire + "\n", strings.ToUpper(wire), "gg" + wire[2:],
		"02" + wire[2:], "0103" + wire[4:], wire[:4] + "000000000000" + wire[16:],
		wire[:16] + "00000000" + wire[24:], wire[:31] + "1", strings.Repeat("a", 32),
	} {
		if _, err := ParseRecord(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for _, r := range []Record{
		{"000000000000", 1, "failed"}, {"1A2B3C4D5E6F", 1, "failed"},
		{"1a2b3c4d5e6", 1, "passed"}, {"1a2b3c4d5e6g", 1, "failed"},
		{"1a2b3c4d5e6f", 0, "passed"}, {"1a2b3c4d5e6f", 1, "unknown"},
	} {
		if _, err := r.Encode(); err == nil {
			t.Errorf("encoded %+v", r)
		}
	}
}
