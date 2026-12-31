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

// Via is the AI connection, and the chat in it, through which the actor acts. The
// connection comes from its token. The chat is what the AI says it is, so it serves to
// group and to tell apart, never to decide what is allowed.
type Via struct {
	Connection Ref
	Chat       *Ref
	// Activity and Step are what the AI is doing, by its own words (package audit).
	Activity, Step *uuid.UUID
}

type viaKey struct{}

// WithVia returns a copy of ctx for what an AI does.
func WithVia(ctx context.Context, via Via) context.Context {
	return context.WithValue(ctx, viaKey{}, via)
}

// ViaFrom returns the Via stored in ctx, or a zero one when a person acts.
func ViaFrom(ctx context.Context) Via {
	via, _ := ctx.Value(viaKey{}).(Via)
	return via
}
