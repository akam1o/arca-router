// Package commitpolicy carries the retention setting from a validated
// configuration to the matching datastore commit, without changing the
// public CommitRequest or storing a second copy of the configuration.
package commitpolicy

import (
	"context"

	"github.com/akam1o/arca-router/pkg/config"
)

type key struct{}

type Candidate struct {
	text  string
	limit int
}

// New captures scalars at the serialization or parsing boundary. It never
// retains the mutable configuration model.
func New(text string, cfg *config.Config) *Candidate {
	if cfg == nil {
		return nil
	}
	limit := config.DefaultMaxConfigurations
	if cfg.System != nil && cfg.System.ConfigurationDatabase != nil {
		d := cfg.System.ConfigurationDatabase
		if d.Validate() != nil {
			return nil
		}
		limit = d.MaxConfigurations
	}
	return &Candidate{text, limit}
}

func (p *Candidate) Bind(ctx context.Context) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, p)
}

// Match rejects replaced candidates, including text changed during secret
// protection. Only the value stored in the transaction is authoritative.
func Match(ctx context.Context, stored string) (int, bool) {
	p, ok := ctx.Value(key{}).(*Candidate)
	if !ok || p.text != stored {
		return 0, false
	}
	return p.limit, true
}
