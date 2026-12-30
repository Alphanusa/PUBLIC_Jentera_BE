package common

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

type userIDKey struct{}

// WithUserID returns a copy of ctx that carries the ID of the user whose access
// token the request carries. The auth middleware (Authenticate) calls it, so a
// service can tell who made a change, for example an admin managing users, without
// a parameter for it.
func WithUserID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, userIDKey{}, id)
}

// UserID returns the user stored by WithUserID, or uuid.Nil on routes without
// authentication.
func UserID(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(userIDKey{}).(uuid.UUID)
	return id
}
