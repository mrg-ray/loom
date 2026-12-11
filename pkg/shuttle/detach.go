package shuttle

import "context"

// Detachable is implemented by a tool whose call may outlive the agent's time
// limit. Opting in promises two things: cancelling the call's context stops
// its work, and its output stays bounded while it runs. The agent then hands
// the model a handle on a call that reaches the limit, instead of blocking on
// it, and the model waits for it or kills it.
type Detachable interface {
	Detachable() bool
}

type detachedKey struct{}

// WithDetached marks ctx as the context of a detachable call: the agent holds
// its cancel, so the tool need not enforce its own default deadline.
func WithDetached(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedKey{}, true)
}

// Detached reports whether ctx is the context of a detachable call.
func Detached(ctx context.Context) bool {
	v, _ := ctx.Value(detachedKey{}).(bool)
	return v
}
