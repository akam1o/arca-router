// Package ipfix decodes fixed-width IPFIX v10 templates and delta records.
package ipfix

import (
	"encoding/binary"
	"errors"
	"net/netip"
)

type Record struct {
	Domain          uint32
	Source          netip.Addr
	Ingress         uint32
	VRF             uint32
	HasVRF          bool
	Packets, Octets uint64
}

type field struct{ id, size uint16 }
type template struct {
	fields []field
	width  int
}
type key struct {
	domain uint32
	id     uint16
}

// Decoder belongs to exactly one UDP transport session.
type Decoder struct {
	templates    map[key]template
	pending      map[key][][]byte
	pendingBytes int
	Unresolved   uint64
}

var be = binary.BigEndian
var errInvalid = errors.New("invalid or unsupported IPFIX message")

// Decode applies template updates only after validating the entire message.
func (d *Decoder) Decode(msg []byte) ([]Record, error) {
	if len(msg) < 16 || be.Uint16(msg) != 10 || int(be.Uint16(msg[2:])) != len(msg) {
		return nil, errInvalid
	}
	domain := be.Uint32(msg[12:])
	updates := map[key]template{}
	waiting := map[key][][]byte{}
	var records []Record
	parse := func(t template, set []byte) bool {
		for len(set) >= t.width {
			r, ok := t.parse(set[:t.width])
			if ok {
				r.Domain = domain
				records = append(records, r)
			}
			set = set[t.width:]
		}
		for _, v := range set {
			if v != 0 {
				return false
			}
		}
		return true
	}
	for msg = msg[16:]; len(msg) > 0; {
		if len(msg) < 4 {
			return nil, errInvalid
		}
		id, n := be.Uint16(msg), int(be.Uint16(msg[2:]))
		if n < 4 || n > len(msg) {
			return nil, errInvalid
		}
		set := msg[4:n]
		msg = msg[n:]
		switch {
		case id == 2:
			for len(set) >= 4 {
				k := key{domain, be.Uint16(set)}
				count := int(be.Uint16(set[2:]))
				set = set[4:]
				if k.id < 256 || count == 0 || count > 128 {
					return nil, errInvalid
				}
				var t template
				for range count {
					if len(set) < 4 {
						return nil, errInvalid
					}
					f := field{be.Uint16(set), be.Uint16(set[2:])}
					set = set[4:]
					if f.id&0x8000 != 0 {
						if len(set) < 4 {
							return nil, errInvalid
						}
						set = set[4:] // enterprise number; do not interpret private fields
					}
					t.width += int(f.size)
					if f.size == 0 || t.width > 65515 {
						return nil, errInvalid
					}
					t.fields = append(t.fields, f)
				}
				updates[k] = t
			}
		case id >= 256:
			k := key{domain, id}
			t, ok := updates[k]
			if !ok {
				t, ok = d.templates[k]
			}
			if !ok {
				if len(set) > 0 {
					waiting[k] = append(waiting[k], set)
				}
				continue
			}
			if !parse(t, set) {
				return nil, errInvalid
			}
			continue
		default:
			continue
		}
		for _, v := range set {
			if v != 0 {
				return nil, errInvalid
			}
		}
	}
	if d.templates == nil {
		d.templates = make(map[key]template)
	}
	size := len(d.templates)
	for k := range updates {
		if _, ok := d.templates[k]; !ok {
			size++
		}
	}
	if size > 256 {
		return nil, errInvalid
	}
	// VPP can flush its first data set before sending the corresponding
	// template. Copy only bounded, unresolved data, never the caller's buffer.
	if d.pending == nil {
		d.pending = make(map[key][][]byte)
	}
	for k, sets := range waiting {
		for _, s := range sets {
			d.Unresolved++
			if d.pendingBytes+len(s)+32 <= 1<<20 {
				d.pending[k] = append(d.pending[k], append([]byte(nil), s...))
				d.pendingBytes += len(s) + 32
			}
		}
	}
	for k, t := range updates {
		d.templates[k] = t
		for _, s := range d.pending[k] {
			start := len(records)
			if parse(t, s) {
				d.Unresolved--
			} else {
				records = records[:start]
			}
			d.pendingBytes -= len(s) + 32
		}
		delete(d.pending, k)
	}
	return records, nil
}

func (t template) parse(b []byte) (Record, bool) {
	var r Record
	var ingress, packets, octets bool
	for _, f := range t.fields {
		v := b[:f.size]
		b = b[f.size:]
		switch f.id {
		case 1, 2, 10, 234:
			if len(v) > 8 || (f.id >= 10 && len(v) > 4) {
				return Record{}, false
			}
			var n uint64
			for _, x := range v {
				n = n<<8 | uint64(x)
			}
			switch f.id {
			case 1:
				r.Octets, octets = n, true
			case 2:
				r.Packets, packets = n, true
			case 10:
				r.Ingress, ingress = uint32(n), true
			case 234:
				r.VRF, r.HasVRF = uint32(n), true
			}
		case 8, 27:
			if (f.id == 8 && len(v) != 4) || (f.id == 27 && len(v) != 16) {
				return Record{}, false
			}
			r.Source, _ = netip.AddrFromSlice(v)
		}
	}
	return r, ingress && packets && octets && r.Source.IsValid()
}
