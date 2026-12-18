// Package discovery answers a small subset of DNS inside one guest
// environment. It does not open sockets or forward requests.
package discovery

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"strings"
	"sync"
)

// Zone belongs to a single environment generation. The caller must
// select it from the receiving namespace, never from the request.
type Zone struct {
	mu    sync.RWMutex
	names map[string][4]byte
}

// New validates a supervisor-assigned private IPv4 /24 and its service
// addresses. Reserve .0, .1 and .255 for network infrastructure. More
// than one label may refer to the same address.
func New(network netip.Prefix, services map[string]netip.Addr) (*Zone, error) {
	if !network.Addr().Is4() || !network.Addr().IsPrivate() || network.Bits() != 24 || network != network.Masked() {
		return nil, errors.New("invalid service network")
	}
	if len(services) > 256 {
		return nil, errors.New("too many service names")
	}
	z := &Zone{names: make(map[string][4]byte, len(services))}
	for label, ip := range services {
		name, ok := serviceName(label)
		if !ok || !network.Contains(ip) {
			return nil, errors.New("invalid service entry")
		}
		a := ip.As4()
		if a[3] < 2 || a[3] == 255 {
			return nil, errors.New("reserved service address")
		}
		if _, exists := z.names[name]; exists {
			return nil, errors.New("duplicate service name")
		}
		z.names[name] = a
	}
	return z, nil
}

func serviceName(label string) (string, bool) {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return "", false
	}
	letter := false
	for i := 0; i < len(label); i++ {
		c := label[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
			letter = true
		case c >= '0' && c <= '9', c == '-':
		default:
			return "", false
		}
	}
	name := strings.ToLower(label)
	return name, letter && name != "localhost"
}

// Retire stops future answers. Discard the zone and drain its transport
// before reusing any of the addresses.
func (z *Zone) Retire() {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.names = nil
}

// questionEnd validates one uncompressed DNS name and the four bytes
// for type and class. Only single-label names can match a service.
func questionEnd(q []byte) (int, string) {
	for i := 12; i < len(q) && i < 12+255; {
		n := int(q[i])
		if n > 63 {
			break
		}
		if n == 0 {
			if i+5 > len(q) {
				break
			}
			if i == 13+int(q[12]) {
				name, ok := serviceName(string(q[13:i]))
				if ok {
					return i + 5, name
				}
			}
			return i + 5, ""
		}
		i += n + 1
	}
	return 0, ""
}

// Accept one EDNS version zero OPT record. Ignore well-formed options
// without reflecting their contents into the reply.
func validOPT(p []byte) bool {
	be := binary.BigEndian
	if len(p) < 11 || p[0] != 0 || be.Uint16(p[1:]) != 41 || p[5] != 0 || p[6] != 0 || int(be.Uint16(p[9:])) != len(p)-11 {
		return false
	}
	for options := p[11:]; len(options) > 0; {
		if len(options) < 4 {
			return false
		}
		n := 4 + int(be.Uint16(options[2:]))
		if n > len(options) {
			return false
		}
		options = options[n:]
	}
	return true
}

// Answer accepts one uncompressed question with an optional EDNS0
// record. Malformed requests and retired zones get no reply.
func (z *Zone) Answer(packet []byte) []byte {
	const (
		rd                 = 0x0100
		ad                 = 0x0020
		cd                 = 0x0010
		authoritativeReply = 0x8400
		nameError          = 3
		refused            = 5
		internet           = 1
		a                  = 1
	)
	be := binary.BigEndian
	if len(packet) < 17 || len(packet) > 1232 {
		return nil
	}
	flags := be.Uint16(packet[2:])
	additional := be.Uint16(packet[10:])
	if flags&^(rd|ad|cd) != 0 || be.Uint16(packet[4:]) != 1 || be.Uint32(packet[6:]) != 0 || additional > 1 {
		return nil
	}
	end, name := questionEnd(packet)
	if end == 0 || (additional == 0 && end != len(packet)) || (additional == 1 && !validOPT(packet[end:])) {
		return nil
	}
	kind := be.Uint16(packet[end-4:])
	class := be.Uint16(packet[end-2:])
	z.mu.RLock()
	defer z.mu.RUnlock()
	if z.names == nil {
		return nil
	}
	ip, found := z.names[name]
	reply := append(make([]byte, 0, end+27), packet[:end]...)
	flags = authoritativeReply | (flags & (rd | cd))
	switch {
	case class != internet || kind == 251 || kind == 252: // No zone transfers.
		flags = flags&^0x0400 | refused
	case !found:
		flags |= nameError
	case kind == a:
		be.PutUint16(reply[6:], 1)
		// Point to the question name. One IN A record with TTL zero.
		reply = append(reply, 0xc0, 12, 0, a, 0, internet, 0, 0, 0, 0, 0, 4)
		reply = append(reply, ip[:]...)
	}
	be.PutUint16(reply[2:], flags)
	if additional == 1 {
		// Advertise 1232 bytes, preserve DO and return no options.
		reply = append(reply, 0, 0, 41, 4, 208, 0, 0, packet[end+7]&0x80, 0, 0, 0)
	}
	return reply
}
