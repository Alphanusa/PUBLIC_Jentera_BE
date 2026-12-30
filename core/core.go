// Package core and the packages below it are what every Jentera shares, on a server
// with a team or on one person's desktop: servers, SSH, terminals, sudo permits, and
// the audit log.
//
// They know nothing of HTTP, logins, or a particular database. Who acts comes in
// through the context (WithActor); whether they may is decided by the caller; and
// each package names the storage it needs as an interface.
package core

import (
	"errors"
	"net/http"
)

// Storage returns these, whatever database it uses.
var (
	ErrNotFound  = errors.New("not found")
	ErrDuplicate = errors.New("duplicate")
)

// APIError is an error for the person who asked. Code is fixed, Message is for
// people, and Status is the HTTP status that says the same.
type APIError struct {
	Status  int
	Code    string
	Message string
	Data    any
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

// NewError returns an APIError without data.
func NewError(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

// Conflict is a valid request that does not fit the current state (409).
func Conflict(code, message string) *APIError {
	return NewError(http.StatusConflict, code, message)
}

// ErrorCode returns the fixed code of an APIError, or "" for any other error.
func ErrorCode(err error) string {
	var e *APIError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
