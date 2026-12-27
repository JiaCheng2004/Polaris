package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxErrorBodyBytes = 64 * 1024

// APIError is an error that the gateway reported, either as the response or
// inside a stream that had already started.
type APIError struct {
	// StatusCode is the HTTP status. For an error inside a stream it is derived
	// from Type, and it is zero if the type is not known to this client.
	StatusCode int
	Type       string
	Code       string
	Param      string
	Message    string
	Details    json.RawMessage
	Body       []byte
	// RequestID identifies the request in the gateway's logs.
	RequestID string
	// RetryAfter is the time to wait before the next attempt. It is zero if the
	// gateway did not state one.
	RetryAfter time.Duration
	// IdempotencyKey is the key that the request was sent with, if any. Send it
	// again to repeat the same operation.
	IdempotencyKey string
}

// Error returns the error message, implementing the error interface.
func (e *APIError) Error() string {
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return fmt.Sprintf("polaris API error: status=%d", e.StatusCode)
}

// RequestError reports a request without a usable answer, for example after a
// broken connection, a timeout, or a cancellation. The gateway may have
// executed the request.
type RequestError struct {
	Method string
	Path   string
	// RequestID identifies the request in the gateway's logs. It is empty if no
	// response arrived.
	RequestID string
	// IdempotencyKey is the key that the request was sent with, if any. Send it
	// again to repeat the request without executing it twice.
	IdempotencyKey string
	Err            error
}

// Error returns the error message, implementing the error interface.
func (e *RequestError) Error() string {
	return fmt.Sprintf("%s %s failed: %v", e.Method, e.Path, e.Err)
}

// Unwrap returns the cause.
func (e *RequestError) Unwrap() error { return e.Err }

func requestError(req *http.Request, err error) *RequestError {
	return &RequestError{
		Method:         req.Method,
		Path:           req.URL.Path,
		IdempotencyKey: req.Header.Get("Idempotency-Key"),
		Err:            withoutURL(err),
	}
}

func responseError(resp *http.Response, err error) *RequestError {
	failure := requestError(resp.Request, err)
	failure.RequestID = resp.Header.Get("X-Request-ID")
	return failure
}

// withoutURL drops the URL that net/http and net/url add to their errors,
// because the URL of a file can contain a signature.
func withoutURL(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}
	return err
}

func readAPIError(resp *http.Response) *APIError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	var envelope struct {
		Error errorBody `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	failure := envelope.Error.apiError(resp, body)
	failure.StatusCode = resp.StatusCode
	failure.RetryAfter = retryAfter(resp.Header.Get("Retry-After"))
	if failure.Message == "" {
		failure.Message = http.StatusText(resp.StatusCode)
	}
	return failure
}

// decodeStreamError returns the error that a stream event reports, or nil. The
// compatibility protocols use different shapes:
//
//	{"error":{"type":"…","message":"…"}}
//	{"type":"error","error":{"type":"…","message":"…"}}
//	{"type":"error","code":"…","message":"…"}
func decodeStreamError(resp *http.Response, data []byte) *APIError {
	var event struct {
		Type  string     `json:"type"`
		Error *errorBody `json:"error"`
	}
	_ = json.Unmarshal(data, &event)
	if event.Error == nil {
		if event.Type != "error" {
			return nil
		}
		event.Error = &errorBody{}
		_ = json.Unmarshal(data, event.Error)
		event.Error.Type = ""
	}
	failure := event.Error.apiError(resp, data)
	failure.StatusCode = streamErrorStatus(failure.Type)
	return failure
}

type errorBody struct {
	Message string          `json:"message"`
	Type    string          `json:"type"`
	Code    string          `json:"code"`
	Param   string          `json:"param"`
	Details json.RawMessage `json:"details"`
}

func (b errorBody) apiError(resp *http.Response, data []byte) *APIError {
	failure := &APIError{
		Type:           strings.TrimSpace(b.Type),
		Code:           strings.TrimSpace(b.Code),
		Param:          strings.TrimSpace(b.Param),
		Message:        strings.TrimSpace(b.Message),
		Details:        b.Details,
		Body:           data,
		RequestID:      resp.Header.Get("X-Request-ID"),
		IdempotencyKey: resp.Request.Header.Get("Idempotency-Key"),
	}
	if failure.Type == "" {
		failure.Type = "api_error"
	}
	if failure.Message == "" {
		failure.Message = strings.TrimSpace(string(data))
	}
	return failure
}

// streamErrorStatus returns the status that the gateway uses for an error type
// when no stream has started yet.
func streamErrorStatus(errorType string) int {
	switch errorType {
	case "invalid_request_error", "capability_not_supported", "model_not_priced":
		return http.StatusBadRequest
	case "authentication_error":
		return http.StatusUnauthorized
	case "permission_error":
		return http.StatusForbidden
	case "model_not_found":
		return http.StatusNotFound
	case "conflict_error":
		return http.StatusConflict
	case "rate_limit_error", "budget_exceeded":
		return http.StatusTooManyRequests
	case "internal_error":
		return http.StatusInternalServerError
	case "provider_error":
		return http.StatusBadGateway
	case "overloaded":
		return http.StatusServiceUnavailable
	case "timeout_error":
		return http.StatusGatewayTimeout
	default:
		return 0
	}
}

// retryAfter parses the whole seconds that the gateway sends. The bit size keeps
// the result within a time.Duration.
func retryAfter(value string) time.Duration {
	seconds, err := strconv.ParseUint(strings.TrimSpace(value), 10, 31)
	if err != nil {
		return 0
	}
	return time.Duration(seconds) * time.Second
}
