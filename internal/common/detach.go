package common

import (
	"context"
	"time"
)

// requestTimeoutKey is the context key under which the RequestTimeout middleware
// stores the length of the request's deadline.
type requestTimeoutKey struct{}

// WithRequestTimeout returns a copy of ctx that carries timeout, the length of the
// request's deadline, so Detach can give detached steps a deadline of the same
// length. The RequestTimeout middleware calls it.
func WithRequestTimeout(ctx context.Context, timeout time.Duration) context.Context {
	return context.WithValue(ctx, requestTimeoutKey{}, timeout)
}

// Detach returns a context for the steps that must still run after a write that
// cannot be undone. It keeps the values of ctx but not its cancellation or deadline,
// and gets a fresh deadline of REQUEST_TIMEOUT_SECONDS (the length RequestTimeout
// stored in ctx), so the steps finish even if the request's deadline passes but
// cannot run forever. Without a stored length the context has no deadline. Call
// cancel when the steps are done:
//
//	ctx, cancel := common.Detach(ctx)
//	defer cancel()
func Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if timeout, ok := ctx.Value(requestTimeoutKey{}).(time.Duration); ok && timeout > 0 {
		return context.WithTimeout(detached, timeout)
	}
	return context.WithCancel(detached)
}
