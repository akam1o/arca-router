package twamp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestResidenceAcrossNTPEra(t *testing.T) {
	start := time.Unix(0, 0)
	var p [41]byte
	wire.PutUint64(p[28:], 0x83aa7e8000000000)
	wire.PutUint16(p[36:], 0x1601)
	wire.PutUint16(p[12:], 1)
	wire.PutUint64(p[16:], 0xfffffffff0000000)
	wire.PutUint64(p[4:], 0x10000000)
	if d, ok := sample(p[:], start, start.Add(150*time.Millisecond)); !ok || d != 25*time.Millisecond {
		t.Fatalf("RTT = %v, valid = %t", d, ok)
	}
	if _, ok := sample(p[:], start, start.Add(time.Millisecond)); ok {
		t.Fatal("accepted negative network delay")
	}
}

func TestLossAndJitter(t *testing.T) {
	got := summarize([]time.Duration{20, -1, 10, 40, -1, 30})
	if got != (Result{Sent: 6, Received: 4, Min: 10, Max: 40, Mean: 25, Jitter: 16}) {
		t.Fatal(got)
	}
	if got := summarize([]time.Duration{-1, -1}); got != (Result{Sent: 2}) {
		t.Fatal(got)
	}
}

func TestLightExchange(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "::1"} {
		t.Run(addr, func(t *testing.T) {
			source := netip.MustParseAddr(addr)
			server, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(source, 0)))
			if err != nil {
				if source.Is6() {
					t.Skip(err)
				}
				t.Fatal(err)
			}
			defer func() { _ = server.Close() }()
			s := Session{Source: source, Reflector: server.LocalAddr().(*net.UDPAddr).AddrPort(), Count: 3, Interval: 10 * time.Millisecond, Timeout: 300 * time.Millisecond}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- reflectBurst(server)
			}()
			got, err := s.Measure(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got.Sent != 3 || got.Received != 2 || got.Max < 15*time.Millisecond {
				t.Fatalf("unexpected reordered burst: %+v", got)
			}
			s.Timeout = time.Minute
			ctx, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
			defer stop()
			if _, err := s.Measure(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cancel blocked read: %v", err)
			}
		})
	}
}

func reflectBurst(conn *net.UDPConn) error {
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	var peer *net.UDPAddr
	var replies [3][41]byte
	for i := range replies {
		var req [256]byte
		n, src, err := conn.ReadFromUDP(req[:])
		if err != nil {
			return err
		}
		if n != 41 || wire.Uint32(req[:]) != uint32(i) || req[13] == 0 {
			return errors.New("invalid TWAMP Light request")
		}
		peer = src
		replies[i][13] = 1
		copy(replies[i][24:], req[:14])
	}
	// Reply out of order, duplicate #2, and corrupt #1's echoed timestamp.
	replies[1][28] ^= 1
	for i, seq := range []int{2, 2, 1, 0} {
		p := replies[seq]
		wire.PutUint32(p[:], uint32(i))
		if _, err := conn.WriteToUDP(p[:], peer); err != nil {
			return err
		}
	}
	return nil
}
