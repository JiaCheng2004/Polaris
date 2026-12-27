package apierror

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/execution"
)

const (
	maxClientMessageRunes  = 2048
	maxUpstreamDetailRunes = 512
)

// ProviderErrorDetails carries the fields a provider adapter parses out of an
// upstream error response, to be normalized into a canonical APIError.
type ProviderErrorDetails struct {
	Message string
	Body    string
	Code    string
	Param   string
	Type    string
	Status  string
}

// ProviderAPIError maps an upstream error response onto the canonical taxonomy.
//
// The client sees the provider's own words only when they explain what is wrong
// with its request. Every other failure concerns the operator's account with the
// provider, and the provider's text about it routinely names organizations, key
// fragments, and internal hosts.
func ProviderAPIError(providerName string, status int, details ProviderErrorDetails) *APIError {
	provider := displayName(providerName)
	code := publicCode(details.Code, details.Status, details.Type)
	reported := status
	if known := cmp.Or(statusOfCode(details.Code), statusOfCode(details.Type)); known != 0 {
		status = known
	}

	var translated *APIError
	switch {
	case quotaExhausted(status, details):
		translated = NewError(http.StatusTooManyRequests, "rate_limit_error", "quota_exceeded", "", provider+" has no quota left for this gateway.")
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		translated = NewError(http.StatusBadRequest, "invalid_request_error", firstNonEmptyText(code, "provider_bad_request"), details.Param, clientMessage(details.Message, provider+" rejected the request."))
	case status == http.StatusRequestEntityTooLarge:
		translated = NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", firstNonEmptyText(code, "request_too_large"), details.Param, clientMessage(details.Message, provider+" rejected the request because it is too large."))
	case status == http.StatusUnauthorized:
		translated = ProviderAuthError(providerName, provider+" rejected the gateway's credentials.")
	case status == http.StatusForbidden:
		translated = ProviderAuthError(providerName, provider+" denied the gateway access to this model or operation.")
	case status == http.StatusNotFound || status == http.StatusGone:
		translated = NewError(http.StatusBadGateway, "provider_error", "provider_model_unavailable", "", provider+" does not offer the requested model or resource.")
	case status == http.StatusRequestTimeout:
		translated = NewError(http.StatusGatewayTimeout, "timeout_error", "provider_timeout", "", provider+" timed out.")
	case status == http.StatusTooManyRequests:
		translated = NewError(http.StatusTooManyRequests, "rate_limit_error", firstNonEmptyText(code, "provider_rate_limit"), "", provider+" is rate limiting the gateway. Try again later.")
	case status >= http.StatusInternalServerError:
		translated = NewError(http.StatusBadGateway, "provider_error", "provider_server_error", "", provider+" failed to process the request.")
	default:
		translated = NewError(http.StatusBadGateway, "provider_error", firstNonEmptyText(code, "provider_error"), "", provider+" returned an unexpected error.")
	}
	translated.Upstream = upstreamDetail(reported, details)
	return translated
}

// ProviderReportedError maps an error the provider reported after it had already
// answered 200: inside a stream, or as the body of a successful response. It gets
// the classification the same failure has as an HTTP error status, so both take
// the same failover path.
func ProviderReportedError(providerName string, details ProviderErrorDetails) *APIError {
	if status := reportedStatus(details); status != 0 {
		return ProviderAPIError(providerName, status, details)
	}
	reported := NewError(http.StatusBadGateway, "provider_error", "provider_stream_error", "", displayName(providerName)+" reported an error while generating the response.")
	reported.Upstream = upstreamDetail(0, details)
	return reported
}

// ProviderAuthError builds a canonical provider auth-failure error.
func ProviderAuthError(providerName string, message string) *APIError {
	message = strings.TrimSpace(message)
	if message == "" {
		message = displayName(providerName) + " authentication failed."
	}
	return NewError(http.StatusBadGateway, "provider_error", "provider_auth_failed", "", message)
}

// ProviderTransportError classifies a transport-level failure (timeout vs
// generic transport error) into a canonical Polaris error.
func ProviderTransportError(err error, providerName string) *APIError {
	provider := displayName(providerName)
	var translated *APIError
	var netErr net.Error
	switch {
	case errors.Is(err, execution.ErrAttemptBudgetExhausted):
		translated = NewError(http.StatusServiceUnavailable, "provider_error", "provider_attempt_budget_exhausted", "", "The request exhausted its shared provider attempt budget.")
	case errors.Is(err, execution.ErrProviderAdmissionRejected):
		translated = NewError(http.StatusServiceUnavailable, "provider_error", "provider_unavailable", "", provider+" is temporarily unavailable.")
	case errors.Is(err, execution.ErrStreamIdleTimeout):
		translated = NewError(http.StatusGatewayTimeout, "timeout_error", "provider_stream_idle_timeout", "", provider+" stopped making transfer progress.")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		translated = NewError(http.StatusGatewayTimeout, "timeout_error", "provider_timeout", "", provider+" timed out.")
	default:
		translated = NewError(http.StatusBadGateway, "provider_error", "provider_transport_error", "", provider+" request failed.")
	}
	translated.Upstream = transportDetail(err)
	return translated
}

func displayName(providerName string) string {
	return firstNonEmptyText(providerName, "The provider")
}

func normalizeProviderCode(values ...string) string {
	value := strings.ToLower(strings.TrimSpace(firstNonEmptyText(values...)))
	return strings.ReplaceAll(value, " ", "_")
}

// publicCode returns the first value that reads as a machine code. Providers also
// put numbers and free text in these members, which would tell a client nothing
// or too much.
func publicCode(values ...string) string {
	for _, value := range values {
		if code := normalizeProviderCode(value); machineCode.MatchString(code) {
			return code
		}
	}
	return ""
}

var machineCode = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// statusOfCode returns the HTTP status that says whose fault a failure is, for codes that
// leave no doubt about it, else 0. Providers send some of them with a status that blames
// somebody else: a refusal of the content as a 403 or 404 looks like a fault of the
// operator's account, and an exhausted account or a retired model as a 400 like one of the
// request.
func statusOfCode(code string) int {
	switch normalizeProviderCode(code) {
	case "insufficient_quota", "billing_hard_limit_reached", "billing_not_active", "billing_error", "servicequotaexceededexception":
		return http.StatusPaymentRequired
	case "model_not_found", "invalid_model", "model_decommissioned", "model_terms_required":
		return http.StatusNotFound
	case "invalid_prompt", "context_length_exceeded",
		"content_filter", "content_policy_violation", "refusal",
		"bio_policy", "cyber_policy", "misalignment_policy_violation", "image_content_policy_violation",
		"invalid_image", "invalid_image_format", "invalid_base64_image", "invalid_image_url", "invalid_image_mode",
		"image_too_large", "image_too_small", "image_file_too_large", "empty_image_file", "image_parse_error",
		"unsupported_image_media_type", "failed_to_download_image", "image_file_not_found", "image_not_found":
		return http.StatusBadRequest
	}
	return 0
}

// quotaExhausted recognizes an account without credit. It does not search the
// provider's text for hints, because that can quote the request.
func quotaExhausted(status int, details ProviderErrorDetails) bool {
	switch status {
	case http.StatusPaymentRequired:
		return true
	case http.StatusBadRequest, http.StatusTooManyRequests:
		// Anthropic reports these as ordinary invalid requests or rate limits.
		for _, message := range []string{
			"Your credit balance is too low",
			"You have reached your API usage limits",
			"You have reached your specified API usage limits",
			"You have reached your specified workspace API usage limits",
		} {
			if strings.HasPrefix(details.Message, message) {
				return true
			}
		}
	}
	return false
}

// reportedStatus returns the HTTP status that matches an in-band error, or 0
// when the provider did not say enough to tell.
func reportedStatus(details ProviderErrorDetails) int {
	for _, value := range []string{details.Code, details.Status, details.Type} {
		if status, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && status >= 400 && status < 600 {
			return status
		}
		if status := statusOfCode(value); status != 0 {
			return status
		}
		switch normalizeProviderCode(value) {
		case "invalid_request_error", "invalid_request", "invalid_argument", "failed_precondition":
			return http.StatusBadRequest
		case "authentication_error", "invalid_api_key", "unauthenticated":
			return http.StatusUnauthorized
		case "permission_error", "permission_denied":
			return http.StatusForbidden
		case "not_found_error", "not_found":
			return http.StatusNotFound
		case "request_too_large":
			return http.StatusRequestEntityTooLarge
		case "timeout_error", "deadline_exceeded":
			return http.StatusRequestTimeout
		case "rate_limit_error", "rate_limit_exceeded", "resource_exhausted":
			return http.StatusTooManyRequests
		case "api_error", "server_error", "internal_server_error", "internal", "overloaded_error", "service_unavailable", "unavailable":
			return http.StatusBadGateway
		}
	}
	return 0
}

func clientMessage(upstream, fallback string) string {
	return truncateRunes(firstNonEmptyText(upstream, fallback), maxClientMessageRunes)
}

func upstreamDetail(status int, details ProviderErrorDetails) string {
	parts := make([]string, 0, 4)
	if status != 0 {
		parts = append(parts, "status="+strconv.Itoa(status))
	}
	if code := normalizeProviderCode(details.Code, details.Status); code != "" {
		parts = append(parts, "code="+code)
	}
	if kind := normalizeProviderCode(details.Type); kind != "" {
		parts = append(parts, "type="+kind)
	}
	// Providers quote the rejected credential when they refuse one.
	if message := firstNonEmptyText(details.Message, details.Body); message != "" && status != http.StatusUnauthorized && status != http.StatusForbidden {
		parts = append(parts, fmt.Sprintf("message=%q", truncateRunes(message, maxUpstreamDetailRunes)))
	}
	return strings.Join(parts, " ")
}

// transportDetail describes a transport failure without the request URL, whose
// query can hold a credential.
func transportDetail(err error) string {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err
	}
	if err == nil {
		return ""
	}
	return truncateRunes(err.Error(), maxUpstreamDetailRunes)
}

func truncateRunes(value string, limit int) string {
	count := 0
	for index := range value {
		if count == limit {
			return value[:index] + "…"
		}
		count++
	}
	return value
}

func firstNonEmptyText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
