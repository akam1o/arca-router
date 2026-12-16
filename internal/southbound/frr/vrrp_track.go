package frr

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

// VRRPTrack is local to one router. Peers sharing an etcd configuration
// typically have different upstream links, BFD neighbors and routes.
type VRRPTrack struct {
	id          int
	iface, link string
	peer        netip.Addr
	route       netip.Prefix
	hold        time.Duration
}

var trackName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,14}$`)

func ParseVRRPTrack(raw string) (*VRRPTrack, error) {
	t := &VRRPTrack{hold: 5 * time.Second}
	seen := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		key, val, ok := strings.Cut(item, "=")
		if !ok || val == "" || seen[key] {
			return nil, fmt.Errorf("invalid or duplicate VRRP tracking field %q", key)
		}
		seen[key] = true
		var err error
		switch key {
		case "group":
			t.id, err = strconv.Atoi(val)
		case "interface":
			t.iface = val
		case "link":
			t.link = val
		case "bfd":
			t.peer, err = netip.ParseAddr(val)
			if t.peer.Zone() != "" || t.peer.IsUnspecified() || t.peer.IsMulticast() || t.peer.Is4In6() {
				return nil, fmt.Errorf("expected a unicast BFD peer")
			}
		case "route":
			t.route, err = netip.ParsePrefix(val)
			if t.route != t.route.Masked() || t.route.Addr().Is4In6() {
				return nil, fmt.Errorf("expected a canonical route prefix")
			}
		case "hold":
			t.hold, err = time.ParseDuration(val)
		default:
			return nil, fmt.Errorf("unknown VRRP tracking field %q", key)
		}
		if err != nil {
			return nil, err
		}
	}
	if t.id < 1 || t.id > 255 || !trackName.MatchString(t.iface) || (t.link != "" && !trackName.MatchString(t.link)) {
		return nil, fmt.Errorf("expected group 1-255 and Linux interface names")
	}
	if t.link == "" && !t.route.IsValid() && !t.peer.IsValid() {
		return nil, fmt.Errorf("expected at least one of link, route or bfd")
	}
	if t.hold < 0 || t.hold > time.Hour {
		return nil, fmt.Errorf("hold must be between 0s and 1h")
	}
	return t, nil
}

// SetVRRPTrack must be called before Init.
func (p *FRRPlugin) SetVRRPTrack(track *VRRPTrack) { p.track = track }

func (t *VRRPTrack) configured(cfg *pkgfrr.Config) bool {
	if cfg != nil && cfg.VRRP != nil {
		for _, group := range cfg.VRRP.Groups {
			if group.ID == t.id && group.Interface == t.iface {
				return true
			}
		}
	}
	return false
}

func (t *VRRPTrack) healthy(ctx context.Context) (bool, error) {
	var unknown error
	if t.link != "" {
		links, err := net.Interfaces()
		if err != nil {
			unknown = err
		} else {
			up := false
			for _, link := range links {
				if link.Name == t.link {
					up = link.Flags&net.FlagUp != 0 && link.Flags&net.FlagRunning != 0
				}
			}
			if !up {
				return false, nil
			}
		}
	}
	if t.route.IsValid() {
		if up, err := pkgfrr.MainRouteUp(ctx, t.route); err != nil {
			unknown = err
		} else if !up {
			return false, nil
		}
	}
	if t.peer.IsValid() {
		if up, err := pkgfrr.BFDPathUp(ctx, t.peer); err != nil {
			unknown = err
		} else if !up {
			return false, nil
		}
	}
	return unknown == nil, unknown
}

type trackState struct {
	down         bool
	healthySince time.Time
	owned        bool
}

// An unavailable observer must neither withdraw a healthy group nor
// re-enable one on incomplete evidence.
func (s *trackState) observe(now time.Time, up bool, err error, hold time.Duration) {
	if err != nil || !up {
		s.healthySince = time.Time{}
		if err == nil {
			s.down = true
		}
		return
	}
	if s.down {
		if s.healthySince.IsZero() {
			s.healthySince = now
		}
		if now.Sub(s.healthySince) >= hold {
			s.down = false
		}
	}
}

func (p *FRRPlugin) runVRRPTrack(ctx context.Context) {
	t := p.track
	period := 100 * time.Millisecond
	if t.peer.IsValid() {
		// Do not add a full 100 ms sampling interval to BFD's negotiated
		// detection time. This is local observation, not a wire timer.
		period = 50 * time.Millisecond
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	var state trackState
	var previous *pkgfrr.Config
	var checkAt time.Time
	var warned bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		p.mu.Lock()
		cfg := p.currentFRRConfig
		p.mu.Unlock()
		if !t.configured(cfg) {
			state, previous = trackState{}, nil
			continue
		}
		sample, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		up, err := t.healthy(sample)
		cancel()
		now := time.Now()
		before := state.down
		state.observe(now, up, err, t.hold)
		if err == nil && (cfg != previous || state.down != before || !now.Before(checkAt)) {
			err = p.syncTrackedGroup(ctx, cfg, &state, pkgfrr.SetVRRPShutdown)
			if err == nil {
				previous, checkAt = cfg, now.Add(time.Second)
			} else {
				checkAt = time.Time{}
			}
		}
		if err != nil && !warned && ctx.Err() == nil {
			p.log.Warn("VRRP tracking unavailable", "group", t.id, "error", err)
		}
		warned = err != nil
	}
}

func (p *FRRPlugin) syncTrackedGroup(ctx context.Context, cfg *pkgfrr.Config, state *trackState,
	set func(context.Context, string, int, bool) error) error {
	t := p.track
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	status, err := p.statusReader.ReadVRRPStatus(ctx)
	if err != nil {
		return err
	}
	for _, g := range status.Groups {
		if g.VRID != t.id || g.Interface != t.iface || g.Shutdown == nil {
			continue
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if cfg != p.currentFRRConfig {
			return nil
		}
		if *g.Shutdown && !state.owned {
			return fmt.Errorf("VRRP group %d was already shut down outside tracking", t.id)
		}
		if *g.Shutdown == state.down {
			state.owned = state.down
			return nil
		}
		if err := set(ctx, t.iface, t.id, state.down); err != nil {
			return err
		}
		state.owned = state.down
		p.log.Info("VRRP path tracking changed group", "interface", t.iface, "group", t.id, "shutdown", state.down)
		return nil
	}
	return fmt.Errorf("missing VRRP shutdown state on %s group %d", t.iface, t.id)
}
