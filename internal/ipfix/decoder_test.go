package ipfix

import (
	"encoding/hex"
	"testing"
)

func message(domain byte, id uint16, body string) []byte {
	b, err := hex.DecodeString(body)
	if err != nil {
		panic(err)
	}
	m := append(make([]byte, 20), b...)
	m[1] = 10
	be.PutUint16(m[2:], uint16(len(m)))
	m[15] = domain
	be.PutUint16(m[16:], id)
	be.PutUint16(m[18:], uint16(len(b)+4))
	return m
}

func TestLateTemplate(t *testing.T) {
	var d Decoder
	msg := message(1, 256, "00000002c00002020005000001f4")
	if r, e := d.Decode(msg); e != nil || len(r) != 0 || d.Unresolved != 1 {
		t.Fatal(r, e)
	}
	clear(msg)
	const spec = "01000004000a0004000800040002000200010004"
	if r, e := d.Decode(message(2, 2, spec)); e != nil || len(r) != 0 {
		t.Fatal(r, e)
	}
	if _, e := d.Decode(message(1, 2, spec+"01010002")); e == nil || d.Unresolved != 1 {
		t.Fatal("accepted incomplete template")
	}
	r, e := d.Decode(message(1, 2, spec))
	if e != nil || len(r) != 1 || r[0].Domain != 1 || r[0].Source.String() != "192.0.2.2" || r[0].Ingress != 2 || r[0].Packets != 5 || r[0].Octets != 500 || r[0].HasVRF || d.Unresolved != 0 {
		t.Fatal(r, e)
	}
	if r, e := d.Decode(message(1, 2, spec)); e != nil || len(r) != 0 {
		t.Fatal("replayed data twice")
	}
}

func TestIPv6VRF(t *testing.T) {
	var d Decoder
	if _, e := d.Decode(message(1, 2, "01000006001b001000ea0004000a000480010001000000090001000400020001")); e != nil {
		t.Fatal(e)
	}
	r, e := d.Decode(message(1, 256, "20010db80000000000000000000000010000002a00000007ff000005dc03"))
	if e != nil || len(r) != 1 || r[0].Source.String() != "2001:db8::1" || !r[0].HasVRF || r[0].VRF != 42 || r[0].Octets != 1500 || r[0].Packets != 3 {
		t.Fatal(r, e)
	}
}
