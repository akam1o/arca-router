package grpc

import (
	"context"

	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
)

const sessionLifetime = "arca-session-lifetime"

// WithConnectionLifetime opts an interactive CreateSession call into cleanup
// on transport loss. Existing API clients can still reconnect by session ID.
func WithConnectionLifetime(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, sessionLifetime, "connection")
}

type sessionConnectionKey struct{}
type sessionConnection struct{ closed bool } // protected by SessionManager.mu
type sessionConnections struct{ manager *SessionManager }

func sessionOwner(ctx context.Context) *sessionConnection {
	values := metadata.ValueFromIncomingContext(ctx, sessionLifetime)
	if len(values) != 1 || values[0] != "connection" {
		return nil
	}
	owner, _ := ctx.Value(sessionConnectionKey{}).(*sessionConnection)
	return owner
}

func (sessionConnections) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, sessionConnectionKey{}, &sessionConnection{})
}

func (h sessionConnections) HandleConn(ctx context.Context, event stats.ConnStats) {
	if _, ok := event.(*stats.ConnEnd); !ok {
		return
	}
	owner, _ := ctx.Value(sessionConnectionKey{}).(*sessionConnection)
	if owner == nil {
		return
	}
	m := h.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	owner.closed = true
	for id, session := range m.sessions {
		if session.owner == owner {
			m.closeLocked(id, session)
		}
	}
}

func (sessionConnections) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

func (sessionConnections) HandleRPC(context.Context, stats.RPCStats) {}
