package twamp

import "time"

// Selector compares two paths over consecutive measurement windows.
// Its zero value prefers the primary. It recommends, never installs, a route.
type Selector struct {
	alternate bool
	streak    int
	until     time.Time
}

// Recommend requires three consecutive wins and a 30-second hold after
// switching. Missing measurements break the streak. A fully lost window is
// evidence only if the other path actually returned probes.
func (s *Selector) Recommend(now time.Time, primary, alternate Result) (useAlternate bool, reason string) {
	current, other := primary, alternate
	if s.alternate {
		current, other = other, current
	}
	switch {
	case current.Sent == 0 || other.Sent == 0 || current.Received+other.Received == 0:
		reason = "insufficient evidence"
	case now.Before(s.until):
		reason = "hold-down"
	case better(other, current):
		s.streak++
		if s.streak < 3 {
			return s.alternate, "confirming improvement"
		}
		s.alternate = !s.alternate
		s.until = now.Add(30 * time.Second)
		reason = "sustained improvement"
	default:
		reason = "no sustained advantage"
	}
	s.streak = 0
	return s.alternate, reason
}

func better(candidate, current Result) bool {
	if candidate.Received == 0 {
		return false
	}
	// Compare delivery ratios without rounding. Never trade higher loss
	// for a lower RTT; require a five percentage point gain on loss alone.
	gain := candidate.Received*current.Sent - current.Received*candidate.Sent
	if current.Received == 0 || gain*20 >= current.Sent*candidate.Sent {
		return true
	}
	cost := current.Mean + current.Jitter
	return gain >= 0 && cost-(candidate.Mean+candidate.Jitter) >= max(time.Millisecond, cost/10)
}
