package discovery

import (
	"bytes"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func question(label string, kind byte) []byte {
	q := []byte{0xab, 0xcd, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, byte(len(label))}
	q = append(q, label...)
	return append(q, 0, 0, kind, 0, 1)
}

func TestSeparateZones(t *testing.T) {
	prefix := netip.MustParsePrefix
	ip := netip.MustParseAddr
	records := map[string]netip.Addr{"API": ip("10.1.0.8"), "db": ip("10.1.0.9")}
	a, err := New(prefix("10.1.0.0/24"), records)
	if err != nil {
		t.Fatal(err)
	}
	delete(records, "db")
	records["API"] = ip("10.2.0.10")
	b, err := New(prefix("10.2.0.0/24"), records)
	if err != nil {
		t.Fatal(err)
	}
	q := question("aPi", 1)
	for zone, last := range map[*Zone][]byte{a: {10, 1, 0, 8}, b: {10, 2, 0, 10}} {
		want := question("aPi", 1)
		want[2], want[7] = 0x85, 1
		want = append(want, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4)
		want = append(want, last...)
		got := zone.Answer(q)
		if !bytes.Equal(got, want) {
			t.Fatalf("answer %x, want %x", got, want)
		}
		clear(got)
		if !bytes.Equal(q, question("aPi", 1)) {
			t.Fatal("modified input")
		}
	}
	want := question("db", 28)
	want[2] = 0x85
	if !bytes.Equal(a.Answer(question("db", 28)), want) {
		t.Fatal("expected no AAAA records")
	}
	want[3] = 3
	if !bytes.Equal(b.Answer(question("db", 28)), want) {
		t.Fatal("foreign service visible")
	}
	want = question("db", 1)
	want[2], want[3] = 0x85, 3
	if !bytes.Equal(b.Answer(question("db", 1)), want) {
		t.Fatal("foreign address visible")
	}
	a.Retire()
	if a.Answer(q) != nil || b.Answer(q) == nil {
		t.Fatal("wrong zone retired")
	}
}

func TestAdmission(t *testing.T) {
	ip := netip.MustParseAddr("10.2.0.2")
	for _, network := range []string{"10.2.0.1/24", "10.2.0.0/23", "192.0.2.0/24", "127.0.0.0/24", "fd00::/64"} {
		if _, err := New(netip.MustParsePrefix(network), nil); err == nil {
			t.Error(network)
		}
	}
	network := netip.MustParsePrefix("10.2.0.0/24")
	for _, address := range []string{"10.2.0.0", "10.2.0.1", "10.2.0.255", "10.1.0.2", "::ffff:10.2.0.2", "::1"} {
		if _, err := New(network, map[string]netip.Addr{"api": netip.MustParseAddr(address)}); err == nil {
			t.Error(address)
		}
	}
	for _, label := range []string{"", "Api", "LOCALHOST", "-bad", "bad-", "api.foo", "123", "café", "a\x00b", strings.Repeat("a", 64)} {
		if _, err := New(network, map[string]netip.Addr{"api": ip, label: ip}); err == nil {
			t.Error(label)
		}
	}
	longest := strings.Repeat("x", 63)
	zone, err := New(network, map[string]netip.Addr{"alias": ip, longest: ip})
	if err != nil || len(zone.Answer(question(longest, 1))) != 97 {
		t.Fatal("maximum label", err)
	}
	for offset, value := range map[int]byte{2: 128, 3: 1, 5: 2, 7: 1, 9: 1, 11: 1, 12: 192, 16: 1} {
		q := question("api", 1)
		q[offset] = value
		if zone.Answer(q) != nil {
			t.Errorf("accepted %x", q)
		}
	}
	q := question("api", 1)
	for i := 0; i < len(q); i++ {
		if zone.Answer(q[:i]) != nil {
			t.Fatal("accepted truncated question")
		}
	}
	if zone.Answer(append(q, 0)) != nil {
		t.Fatal("accepted trailing data")
	}
}

func TestConcurrentRetirement(t *testing.T) {
	z, err := New(netip.MustParsePrefix("172.18.1.0/24"), map[string]netip.Addr{"db": netip.MustParseAddr("172.18.1.8")})
	if err != nil {
		t.Fatal(err)
	}
	q := question("db", 1)
	want := z.Answer(q)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if got := z.Answer(q); got != nil && !bytes.Equal(got, want) {
				t.Error("partial answer")
			}
			z.Retire()
			if z.Answer(q) != nil {
				t.Error("stale answer")
			}
		})
	}
	wg.Wait()
}

func FuzzAnswer(f *testing.F) {
	z, err := New(netip.MustParsePrefix("192.168.1.0/24"), map[string]netip.Addr{"api": netip.MustParseAddr("192.168.1.2")})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(question("api", 1))
	f.Add(question("db", 28))
	f.Fuzz(func(t *testing.T, packet []byte) {
		response := z.Answer(packet)
		if response != nil && (len(response) > 298 || len(response) < 17 || z.Answer(response) != nil) {
			t.Fatal("invalid reply")
		}
	})
}

func TestResolverQueries(t *testing.T) {
	ip := netip.MustParseAddr("10.2.0.2")
	services := map[string]netip.Addr{"api": ip}
	for i := range 255 {
		services["db"+strconv.Itoa(i)] = ip
	}
	prefix := netip.MustParsePrefix("10.2.0.0/24")
	z, err := New(prefix, services)
	if err != nil {
		t.Fatal(err)
	}
	services["extra"] = ip
	if _, err := New(prefix, services); err == nil {
		t.Fatal("accepted too many names")
	}
	opt := []byte{0, 0, 41, 4, 208, 0, 0, 0, 0, 0, 0}
	for _, tc := range []struct {
		name                 string
		kind, rcode, answers byte
	}{
		{"api", 1, 0, 1}, {"api", 28, 0, 0}, {"api", 65, 0, 0}, {"db", 1, 3, 0},
	} {
		q := question(tc.name, tc.kind)
		q[3], q[11] = 0x30, 1
		reply := z.Answer(append(q, opt...))
		if len(reply) != len(q)+16*int(tc.answers)+len(opt) || reply[2] != 0x85 || reply[3] != 0x10|tc.rcode || reply[7] != tc.answers || reply[11] != 1 || !bytes.HasSuffix(reply, opt) {
			t.Fatalf("bad EDNS reply for %v: %x", tc, reply)
		}
	}
	q := question("api", 1)
	q[11] = 1
	options := []byte{0, 0, 41, 16, 0, 0, 0, 128, 0, 0, 5, 0, 12, 0, 1, 0}
	reply := z.Answer(append(q, options...))
	if len(reply) != len(q)+16+11 || reply[len(reply)-4] != 128 {
		t.Fatal("unexpected OPT", reply)
	}
	for _, index := range []int{0, 2, 5, 6, 10, 14} {
		bad := bytes.Clone(options)
		bad[index]++
		if z.Answer(append(q, bad...)) != nil {
			t.Fatalf("accepted bad OPT %x", bad)
		}
	}
	q = question("api", 1)
	multi := append(bytes.Clone(q[:16]), 3, 'd', 'e', 'v', 0, 0, 1, 0, 1)
	if got := z.Answer(multi); len(got) != len(multi) || got[3] != 3 {
		t.Fatal("search suffix", got)
	}
	for _, v := range []byte{2, 8, 128} {
		q[2] = v
		if z.Answer(q) != nil {
			t.Fatal("invalid flags", v)
		}
	}
	q[2], q[3] = 0, 64
	if z.Answer(q) != nil {
		t.Fatal("reserved flag")
	}
	q[3], q[17] = 0, 1
	if got := z.Answer(q); len(got) != len(q) || got[2] != 0x84 || got[3] != 0 {
		t.Fatal("high type", got)
	}
	q[19] = 1
	if got := z.Answer(q); len(got) != len(q) || got[3] != 5 {
		t.Fatal("high class", got)
	}
}
