package iserv

import (
	"errors"
	"fmt"
	"maps"
)

// Sentinel errors returned by the SDK for idiomatic [errors.Is] checks.
var (
	// ErrValidation indicates invalid caller-supplied input parameters.
	ErrValidation = errors.New("iserv: validation error")
	// ErrInvalidDomain indicates a malformed school domain or blocked SSRF target.
	ErrInvalidDomain = errors.New("iserv: invalid school domain")
	// ErrUnauthorized indicates a missing or expired IServ session.
	ErrUnauthorized = errors.New("iserv: unauthorized")
	// ErrInvalidCredentials indicates rejected login credentials.
	ErrInvalidCredentials = errors.New("iserv: invalid credentials")
	// ErrForbidden indicates the authenticated user lacks access to the resource.
	ErrForbidden = errors.New("iserv: forbidden")
	// ErrNotFound indicates the requested resource does not exist on IServ.
	ErrNotFound = errors.New("iserv: not found")
	// ErrUpstreamUnavailable indicates network failure or upstream 5xx errors.
	ErrUpstreamUnavailable = errors.New("iserv: upstream unavailable")
	// ErrUpstreamProtocol indicates malformed or unexpected upstream payloads.
	ErrUpstreamProtocol = errors.New("iserv: upstream protocol error")
	// ErrResponseTooLarge indicates an upstream response exceeded MaxBodyBytes.
	ErrResponseTooLarge = errors.New("iserv: response body too large")
)

// Error represents a structured error returned by SDK operations.
// It wraps a canonical sentinel error (and optionally an underlying cause) so
// callers can inspect errors using [errors.Is] and [errors.AsType].
type Error struct {
	// Err is the canonical package sentinel error category.
	Err error
	// Cause is the optional underlying transport, parsing, or stdlib error.
	Cause error
	// Op identifies the SDK operation that failed (e.g., "auth.login").
	Op string
	// Code is a stable machine-readable error code (e.g., "session_expired").
	Code string
	// Message is a human-readable diagnostic summary without sensitive data.
	Message string
	// StatusCode is the upstream HTTP status code when applicable (0 otherwise).
	StatusCode int
	// Details holds optional safe, non-sensitive metadata (e.g., field name, URL).
	Details map[string]string
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	msg := e.Message
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	if msg == "" {
		msg = e.Code
	}
	if e.Op != "" {
		return fmt.Sprintf("%s: %s", e.Op, msg)
	}
	return msg
}

// Unwrap returns both the canonical sentinel and optional underlying cause so
// [errors.Is] and [errors.As] / [errors.AsType] traverse the full chain.
func (e *Error) Unwrap() []error {
	if e == nil {
		return nil
	}
	switch {
	case e.Err != nil && e.Cause != nil:
		return []error{e.Err, e.Cause}
	case e.Err != nil:
		return []error{e.Err}
	case e.Cause != nil:
		return []error{e.Cause}
	default:
		return nil
	}
}

// ErrorCode extracts the machine-readable error code from err, or returns ""
// if err does not contain an [*Error].
func ErrorCode(err error) string {
	if sdkErr, ok := errors.AsType[*Error](err); ok && sdkErr != nil {
		return sdkErr.Code
	}
	return ""
}

func newError(sentinel error, op, code, message string, details map[string]string) *Error {
	var copied map[string]string
	if len(details) > 0 {
		copied = maps.Clone(details)
	}
	return &Error{
		Err:     sentinel,
		Op:      op,
		Code:    code,
		Message: message,
		Details: copied,
	}
}

func newValidationError(op, code, message, field string) *Error {
	var details map[string]string
	if field != "" {
		details = map[string]string{"field": field}
	}
	return newError(ErrValidation, op, code, message, details)
}

func wrapError(sentinel error, op, code, message string, cause error) *Error {
	if sentinel == nil {
		sentinel = ErrUpstreamUnavailable
	}
	msg := message
	if cause != nil {
		if msg == "" {
			msg = fmt.Sprintf("%s: %s", sentinel.Error(), cause.Error())
		} else {
			msg = fmt.Sprintf("%s: %s", msg, cause.Error())
		}
	}
	var details map[string]string
	if cause != nil {
		details = map[string]string{"cause": cause.Error()}
	}
	return &Error{
		Err:     sentinel,
		Cause:   cause,
		Op:      op,
		Code:    code,
		Message: msg,
		Details: details,
	}
}
