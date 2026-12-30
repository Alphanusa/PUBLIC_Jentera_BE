package core

import (
	"context"

	"github.com/google/uuid"
)

// RequestInfo is what the audit log keeps about the request behind an action: the
// client IP (as the app trusts it, see TRUSTED_PROXY_HEADER), the user agent, and
// the request ID of the X-Request-ID header. The RequestInfo middleware stores it in
// every request's context, so services record it without taking it as parameters.
type RequestInfo struct {
	IP        string
	UserAgent string
	RequestID string
}

type requestInfoKey struct{}

// WithRequestInfo returns a copy of ctx that carries info.
func WithRequestInfo(ctx context.Context, info RequestInfo) context.Context {
	return context.WithValue(ctx, requestInfoKey{}, info)
}

// RequestInfoFrom returns the RequestInfo stored in ctx, or a zero RequestInfo
// outside a request (in tests and background jobs).
func RequestInfoFrom(ctx context.Context) RequestInfo {
	info, _ := ctx.Value(requestInfoKey{}).(RequestInfo)
	return info
}

// Ref is an id with the name it had at the time, as the API shows users, servers,
// and sessions.
type Ref struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// RefOf returns a Ref from two nullable columns, or nil without an id.
func RefOf(id *uuid.UUID, name *string) *Ref {
	if id == nil {
		return nil
	}
	ref := &Ref{ID: *id}
	if name != nil {
		ref.Name = *name
	}
	return ref
}

type actorKey struct{}

// WithActor returns a copy of ctx that carries the logged-in user, so services can
// record who made a change without a parameter for it. The auth middleware calls it.
func WithActor(ctx context.Context, actor Ref) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

// Actor returns the user stored by WithActor, or a zero Ref outside a request of a
// logged-in user.
func Actor(ctx context.Context) Ref {
	actor, _ := ctx.Value(actorKey{}).(Ref)
	return actor
}
