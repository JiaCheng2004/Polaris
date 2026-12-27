// Package apierror defines Polaris's OpenAI-compatible error type and the
// translation of provider failures into it. It has no HTTP framework or gateway
// dependency, so provider adapters and the outbound transport can produce
// canonical errors; internal/gateway/httputil renders them.
package apierror

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// APIError is the canonical Polaris error carried across every layer and
// rendered as the OpenAI-compatible error envelope.
type APIError struct {
	Status  int
	Type    string
	Code    string
	Param   string
	Message string
	Details any

	// RetryAfter is how long the provider asked callers to wait, if it did.
	RetryAfter time.Duration
	// Upstream is what the provider reported, for logs and traces only. It can
	// identify the operator's account or infrastructure, so it is never rendered.
	Upstream string
}

// ErrorEnvelope is the JSON wire shape: {"error": {...}}.
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody is the inner error object of the envelope.
type ErrorBody struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
	Details any    `json:"details,omitempty"`
}

// NewError constructs an APIError.
func NewError(status int, typ, code, param, message string) *APIError {
	return &APIError{
		Status:  status,
		Type:    typ,
		Code:    code,
		Param:   param,
		Message: message,
	}
}

// InvalidRequest reports what the caller has to change, in param unless the
// problem concerns the request as a whole.
func InvalidRequest(code, param, message string) *APIError {
	return NewError(http.StatusBadRequest, "invalid_request_error", code, param, message)
}

// InvalidResponse reports a provider that answered with something other than what
// its API promises.
func InvalidResponse(message string) *APIError {
	return NewError(http.StatusBadGateway, "provider_error", "provider_invalid_response", "", message)
}

// ClientDisconnected is the type and code of errors for callers who did not wait for
// the answer. They are seen in logs and metrics only.
const ClientDisconnected = "client_disconnected"

// Disconnected returns the error for a caller who left, which showed as cause. The
// status is what web servers commonly log for such requests.
func Disconnected(cause error) *APIError {
	return &APIError{
		Status: 499, Type: ClientDisconnected, Code: ClientDisconnected,
		Message: "The client closed the connection before the end.", Upstream: cause.Error(),
	}
}

// StoreUnavailable returns the error for a failed call of the database. Only logs show
// the cause.
func StoreUnavailable(cause error) *APIError {
	return &APIError{
		Status: http.StatusServiceUnavailable, Type: "internal_error", Code: "store_unavailable",
		Message: "The database is temporarily unavailable.", Upstream: cause.Error(),
	}
}

// From returns the canonical error carried by err. Any other error becomes a
// generic internal error that reveals nothing about its cause.
func From(err error) *APIError {
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		return apiErr
	}
	return NewError(http.StatusInternalServerError, "internal_error", "internal_error", "", "An internal error occurred.")
}

func (e *APIError) Error() string {
	return e.Message
}

// Envelope returns the public wire form of the error.
func (e *APIError) Envelope() ErrorEnvelope {
	return ErrorEnvelope{Error: ErrorBody{
		Message: e.Message,
		Type:    e.Type,
		Code:    e.Code,
		Param:   e.Param,
		Details: e.Details,
	}}
}

// WithDetails attaches structured, non-secret diagnostic context to an error.
// Details are part of the public wire contract and must not contain credentials,
// prompts, or provider response bodies.
func (e *APIError) WithDetails(details any) *APIError {
	if e != nil {
		e.Details = details
	}
	return e
}

// RequestBodyTooLargeError builds the 413 error for an over-limit request body.
func RequestBodyTooLargeError(maxBytes int64) *APIError {
	if maxBytes <= 0 {
		return NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", "request_body_too_large", "", "Request body exceeds the configured maximum size.")
	}
	return NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", "request_body_too_large", "", fmt.Sprintf("Request body exceeds the configured maximum size of %d bytes.", maxBytes))
}
