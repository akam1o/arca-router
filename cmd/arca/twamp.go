package main

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"time"

	"github.com/akam1o/arca-router/pkg/twamp"
)

type twampOptions struct {
	paths  []twamp.Session
	rounds int
}

func parseTWAMP(args []string) (twampOptions, error) {
	var opts twampOptions
	if len(args)%2 == 0 {
		return opts, fmt.Errorf("usage: monitor twamp <ip:port> [source <ip>] [alternate <ip:port>] [alternate-source <ip>] [count <n>] [interval <duration>] [timeout <duration>] [rounds <n>]")
	}
	dst, err := netip.ParseAddrPort(args[0])
	if err != nil {
		return opts, err
	}
	primary := twamp.Session{Reflector: dst, Count: 10, Interval: 100 * time.Millisecond, Timeout: time.Second}
	var alternate netip.AddrPort
	var source netip.Addr
	seen := make(map[string]bool)
	for i := 1; i < len(args); i += 2 {
		key, value := args[i], args[i+1]
		if seen[key] {
			return opts, fmt.Errorf("duplicate TWAMP option %q", key)
		}
		seen[key] = true
		switch key {
		case "source":
			primary.Source, err = netip.ParseAddr(value)
		case "alternate":
			alternate, err = netip.ParseAddrPort(value)
		case "alternate-source":
			source, err = netip.ParseAddr(value)
		case "count":
			primary.Count, err = strconv.Atoi(value)
		case "interval":
			primary.Interval, err = time.ParseDuration(value)
		case "timeout":
			primary.Timeout, err = time.ParseDuration(value)
		case "rounds":
			opts.rounds, err = strconv.Atoi(value)
		default:
			return opts, fmt.Errorf("unknown TWAMP option %q", key)
		}
		if err != nil {
			return opts, fmt.Errorf("%s: %w", key, err)
		}
	}
	if err := primary.Validate(); err != nil {
		return opts, err
	}
	opts.paths = []twamp.Session{primary}
	if alternate.IsValid() {
		second := primary
		second.Reflector, second.Source = alternate, source
		if err := second.Validate(); err != nil {
			return opts, err
		}
		if primary == second {
			return opts, fmt.Errorf("alternate needs a distinct source or reflector")
		}
		opts.paths = append(opts.paths, second)
	} else if source.IsValid() {
		return opts, fmt.Errorf("alternate-source requires alternate")
	}
	if !seen["rounds"] {
		opts.rounds = 1
		if alternate.IsValid() {
			opts.rounds = 3
		}
	}
	if opts.rounds < 1 || opts.rounds > 100 || (time.Duration(primary.Count-1)*primary.Interval+primary.Timeout)*time.Duration(opts.rounds) > 5*time.Minute {
		return opts, fmt.Errorf("TWAMP requires 1–100 rounds and a total duration of at most 5 minutes")
	}
	return opts, nil
}

func (o twampOptions) run(ctx context.Context) error {
	var selector twamp.Selector
	names := []string{"primary", "alternate"}
	fmt.Println("TWAMP Light (CLI host)")
	for round := 1; round <= o.rounds; round++ {
		type measurement struct {
			result twamp.Result
			err    error
		}
		channels := make([]chan measurement, len(o.paths))
		for i, path := range o.paths {
			channels[i] = make(chan measurement, 1)
			go func() {
				result, err := path.Measure(ctx)
				channels[i] <- measurement{result, err}
			}()
		}
		var results [2]twamp.Result
		var failure error
		for i, ch := range channels {
			m := <-ch
			if m.err != nil {
				failure = fmt.Errorf("%s %s: %w", names[i], o.paths[i].Reflector, m.err)
				continue
			}
			r := m.result
			results[i] = r
			fmt.Printf("Round %d %s %s received %d/%d loss %.2f%%", round, names[i], o.paths[i].Reflector, r.Received, r.Sent, 100*float64(r.Sent-r.Received)/float64(r.Sent))
			if r.Received > 0 {
				fmt.Printf(" RTT min/mean/max %s/%s/%s", r.Min, r.Mean, r.Max)
			}
			if r.Received > 1 {
				fmt.Printf(" jitter %s", r.Jitter)
			}
			fmt.Println()
		}
		if failure != nil {
			return failure
		}
		if len(o.paths) == 2 {
			alt, why := selector.Recommend(time.Now(), results[0], results[1])
			name := names[0]
			if alt {
				name = names[1]
			}
			if results[0].Received+results[1].Received == 0 {
				name = "unavailable"
			}
			fmt.Printf("Recommendation: %s (%s)\n", name, why)
		}
	}
	return nil
}
