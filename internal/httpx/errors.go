// Package httpx is Pastefy's HTTP layer: an ordered router with named middleware, a request context and the JSON
// response and error formats of the Java server.
package httpx

import (
	"errors"
	"fmt"
)

// Error is an error with an HTTP status. Name is the Java server's exception class name, which clients see in the
// "exception" field of the error response.
type Error struct {
	Status  int
	Name    string
	Message string
	// Public reports whether Message is shown to the client (true for errors meant for the person using the app).
	Public bool
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Name + ": " + e.Message
	}
	return e.Name
}

func newErr(status int, name, msg string) *Error {
	return &Error{Status: status, Name: name, Message: msg, Public: true}
}

// Errorf returns an HTTPException with the status and a message for the person using the app.
func Errorf(status int, format string, args ...any) *Error {
	return newErr(status, "HTTPException", fmt.Sprintf(format, args...))
}

// NotFound is a 404 NotFoundException ("Resource not found" unless a message is given).
func NotFound(msg ...string) *Error {
	m := "Resource not found"
	if len(msg) > 0 {
		m = msg[0]
	}
	return newErr(404, "NotFoundException", m)
}

// Authentication is a 401 AuthenticationException.
func Authentication(msg ...string) *Error {
	m := "Not authenticated"
	if len(msg) > 0 {
		m = msg[0]
	}
	return newErr(401, "AuthenticationException", m)
}

// AwaitingAccess is a 403 AwaitingAccessException.
func AwaitingAccess() *Error { return newErr(403, "AwaitingAccessException", "Awaiting access") }

// Blocked is a 401 BlockedException.
func Blocked() *Error { return newErr(401, "BlockedException", "Blocked") }

// FeatureDisabled is a 403 FeatureDisabledException.
func FeatureDisabled(msg ...string) *Error {
	m := "Feature disabled"
	if len(msg) > 0 {
		m = msg[0]
	}
	return newErr(403, "FeatureDisabledException", m)
}

// PastePrivate is a 403 PastePrivateException.
func PastePrivate() *Error { return newErr(403, "PastePrivateException", "Paste is private") }

// PermissionsDenied is a 403 PermissionsDeniedException.
func PermissionsDenied(msg ...string) *Error {
	m := "Permission denied"
	if len(msg) > 0 {
		m = msg[0]
	}
	return newErr(403, "PermissionsDeniedException", m)
}

// Validation is a request body that fails validation (a required field is missing, a value is out of range).
// The Java server answered 500 for these; this server answers 400.
func Validation(msg string) *Error { return newErr(400, "ValidationException", msg) }

// Parse is a request body that can't be read (for example broken JSON). The Java server answered 500; this server
// answers 400.
func Parse(msg string) *Error { return newErr(400, "ParseException", msg) }

// RateLimited is a request over the rate limit: a 429 HTTPException, as the Java server's RequestRateLimiter answers.
func RateLimited() *Error {
	return newErr(429, "HTTPException", "Too many requests. Try again in a few seconds.")
}

// ErrNext makes the router try the next matching route, like a Java handler that returned null.
var ErrNext = errors.New("next route")

// ExceptionResponse is the JSON body of every error response.
type ExceptionResponse struct {
	Success   bool    `json:"success"`
	Exception string  `json:"exception"`
	Message   *string `json:"message,omitempty"`
	Error     bool    `json:"error"`
	Exists    bool    `json:"exists"`
}

// NewExceptionResponse builds the error body for err.
func NewExceptionResponse(err error) (int, ExceptionResponse) {
	var he *Error
	if errors.As(err, &he) {
		r := ExceptionResponse{Exception: he.Name, Error: true}
		if he.Public && he.Message != "" {
			m := he.Message
			r.Message = &m
		}
		return he.Status, r
	}
	return 500, ExceptionResponse{Exception: "InternalServerError", Error: true}
}

// ActionResponse is {"success": bool}.
type ActionResponse struct {
	Success bool `json:"success"`
}
