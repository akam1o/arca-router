package twamp

import (
	"testing"
	"time"
)

func TestRecommendationStability(t *testing.T) {
	var s Selector
	start := time.Now()
	slow := Result{Sent: 100, Received: 100, Mean: 20 * time.Millisecond}
	fast := Result{Sent: 100, Received: 100, Mean: 10 * time.Millisecond}
	lost := Result{Sent: 100}
	for _, tc := range []struct {
		second             int
		primary, alternate Result
		want               bool
	}{
		{0, slow, fast, false}, {1, slow, fast, false},
		{2, lost, lost, false},
		{3, slow, fast, false}, {4, slow, fast, false}, {5, slow, fast, true},
		{6, fast, slow, true}, {7, fast, slow, true}, {8, fast, slow, true},
		{35, fast, lost, true}, {36, fast, lost, true}, {37, fast, lost, false},
	} {
		if got, why := s.Recommend(start.Add(time.Duration(tc.second)*time.Second), tc.primary, tc.alternate); got != tc.want {
			t.Fatalf("at %ds: alternate=%t (%s)", tc.second, got, why)
		}
	}
}

func TestComparisonMargins(t *testing.T) {
	current := Result{Sent: 100, Received: 95, Mean: 20 * time.Millisecond}
	for _, candidate := range []Result{
		{Sent: 100, Received: 94, Mean: time.Millisecond},
		{Sent: 100, Received: 95, Mean: 19 * time.Millisecond},
		{Sent: 100, Received: 95, Mean: 10 * time.Millisecond, Jitter: 12 * time.Millisecond},
	} {
		if better(candidate, current) {
			t.Fatalf("should retain current path: %+v", candidate)
		}
	}
	if !better(Result{Sent: 20, Received: 20, Mean: 30 * time.Millisecond}, current) {
		t.Fatal("missed five-point loss improvement")
	}
}
