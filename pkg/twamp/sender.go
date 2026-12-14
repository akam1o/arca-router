// Package twamp measures paths using unauthenticated TWAMP Light (RFC 5357,
// Appendix I). The operator provisions a reflector and port out of band.
package twamp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

type Session struct {
	Source            netip.Addr
	Reflector         netip.AddrPort
	Count             int
	Interval, Timeout time.Duration
}

type Result struct {
	Sent, Received         int
	Min, Mean, Max, Jitter time.Duration
}

func (s Session) Validate() error {
	dst := s.Reflector.Addr()
	if !dst.IsValid() || dst.IsUnspecified() || dst.IsMulticast() || dst.Is4In6() || s.Reflector.Port() == 0 {
		return errors.New("TWAMP requires a unicast reflector address and port")
	}
	if s.Source.IsValid() && (s.Source.BitLen() != dst.BitLen() || s.Source.Is4In6() || s.Source.IsMulticast() || s.Source.IsUnspecified()) {
		return errors.New("TWAMP source must be unicast and match the reflector address family")
	}
	if s.Count < 1 || s.Count > 1000 || s.Interval < 10*time.Millisecond || s.Interval > time.Minute || s.Timeout < time.Millisecond || s.Timeout > time.Minute {
		return errors.New("TWAMP requires 1–1000 probes, interval 10–60000 ms and timeout 1–60000 ms")
	}
	return nil
}

var wire = binary.BigEndian

func timestamp(t time.Time) uint64 {
	return uint64(t.Unix()+2208988800)<<32 | (uint64(t.Nanosecond())<<32)/1e9
}

// Use a monotonic local clock and subtract only the reflector's residence
// time. Unsigned NTP subtraction handles a seconds-field wrap in 2036.
func sample(packet []byte, start, end time.Time) (time.Duration, bool) {
	if len(packet) < 41 || packet[13] == 0 || packet[12]&0x40 != 0 ||
		wire.Uint64(packet[28:]) != timestamp(start) || wire.Uint16(packet[36:]) != 0x1601 {
		return 0, false
	}
	elapsed := end.Sub(start)
	delta := wire.Uint64(packet[4:]) - wire.Uint64(packet[16:])
	if delta>>32 > 60 {
		return 0, false
	}
	residence := time.Duration(delta>>32)*time.Second + time.Duration(uint64(uint32(delta))*1e9>>32)
	return elapsed - residence, elapsed >= residence
}

// Measure keeps a fixed sending cadence even when earlier probes are lost.
// A connected socket restricts responses to the configured reflector.
func (s Session) Measure(ctx context.Context) (Result, error) {
	if err := s.Validate(); err != nil {
		return Result{}, err
	}
	network := "udp6"
	if s.Reflector.Addr().Is4() {
		network = "udp4"
	}
	var local *net.UDPAddr
	if s.Source.IsValid() {
		local = net.UDPAddrFromAddrPort(netip.AddrPortFrom(s.Source, 0))
	}
	conn, err := net.DialUDP(network, local, net.UDPAddrFromAddrPort(s.Reflector))
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = conn.Close() }()
	if network == "udp4" {
		err = ipv4.NewConn(conn).SetTTL(255)
	} else {
		err = ipv6.NewConn(conn).SetHopLimit(255)
	}
	if err != nil {
		return Result{}, fmt.Errorf("set TWAMP hop limit: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	res, err := s.exchange(ctx, conn)
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	return res, err
}

func (s Session) exchange(ctx context.Context, conn *net.UDPConn) (Result, error) {
	starts := make([]time.Time, s.Count)
	rtts := make([]time.Duration, s.Count)
	for i := range rtts {
		rtts[i] = -1
	}
	var request [41]byte
	wire.PutUint16(request[12:], 0x1601) // unsynchronized, ~1 ms error estimate
	var reply [2048]byte
	next := time.Now()
	sent, received := 0, 0
	for received < s.Count {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		now := time.Now()
		if sent < s.Count && !now.Before(next) {
			starts[sent] = now
			wire.PutUint32(request[:], uint32(sent))
			wire.PutUint64(request[4:], timestamp(now))
			if _, err := conn.Write(request[:]); err != nil {
				return Result{}, err
			}
			sent++
			next = now.Add(s.Interval)
			if sent == s.Count {
				next = now.Add(s.Timeout)
			}
		}
		if sent == s.Count && !now.Before(next) {
			break
		}
		if err := conn.SetReadDeadline(next); err != nil {
			return Result{}, err
		}
		n, err := conn.Read(reply[:])
		end := time.Now()
		if err != nil {
			var e net.Error
			if errors.As(err, &e) && e.Timeout() {
				continue
			}
			return Result{}, err
		}
		if n < 41 {
			continue
		}
		seq := wire.Uint32(reply[24:])
		if seq >= uint32(sent) || rtts[seq] >= 0 || end.Sub(starts[seq]) > s.Timeout {
			continue
		}
		if rtt, ok := sample(reply[:n], starts[seq], end); ok {
			rtts[seq] = rtt
			received++
		}
	}
	return summarize(rtts), nil
}

// Jitter is the mean absolute RTT difference between successive valid
// samples in sender order, independent of packet arrival order.
func summarize(rtts []time.Duration) Result {
	r := Result{Sent: len(rtts)}
	var prev time.Duration
	for _, d := range rtts {
		if d < 0 {
			continue
		}
		if r.Received == 0 {
			r.Min = d
		} else {
			r.Jitter += max(d-prev, prev-d)
		}
		prev = d
		r.Min = min(r.Min, d)
		r.Max = max(r.Max, d)
		r.Mean += d
		r.Received++
	}
	if r.Received > 0 {
		r.Mean /= time.Duration(r.Received)
	}
	if r.Received > 1 {
		r.Jitter /= time.Duration(r.Received - 1)
	}
	return r
}
