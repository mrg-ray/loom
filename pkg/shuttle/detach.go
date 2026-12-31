package shuttle

import (
	"context"
	"time"
)

// Detachable is implemented by a tool whose call the agent supervises against
// the call's own time limit. Limit reads that limit from the call's
// parameters; zero or less means the call is not supervised and runs as any
// other call. When the limit is reached and the call is still running, the
// agent hands the model the choice to wait for it or kill it, instead of the
// tool killing it.
//
// Opting in promises three things: cancelling the call's context stops its
// work, its output stays bounded while it runs, and a supervised call
// (Detached(ctx)) enforces no time limit of its own — the agent holds the
// only clock.
type Detachable interface {
	Limit(params map[string]interface{}) time.Duration
}

type detachedKey struct{}

// WithDetached marks ctx as the context of a supervised call.
func WithDetached(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedKey{}, true)
}

// Detached reports whether ctx is the context of a supervised call: the tool
// runs no timer of its own; the agent stops it by cancelling ctx.
func Detached(ctx context.Context) bool {
	v, _ := ctx.Value(detachedKey{}).(bool)
	return v
}
