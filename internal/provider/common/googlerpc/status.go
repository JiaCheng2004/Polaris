// Package googlerpc reads the google.rpc.Status errors that the Gemini and
// Vertex APIs return.
package googlerpc

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

// Status is google.rpc.Status in its JSON form. As the body of a failed request
// its code is an HTTP status, and the RPC code is named by its status member.
// Within a long-running operation the code is the number of the RPC code.
type Status struct {
	Code    int      `json:"code"`
	Message string   `json:"message"`
	Status  string   `json:"status"`
	Details []Detail `json:"details"`
}

// rpcCodes names the codes of google.rpc.Code.
var rpcCodes = [...]string{
	1: "CANCELLED", 2: "UNKNOWN", 3: "INVALID_ARGUMENT", 4: "DEADLINE_EXCEEDED", 5: "NOT_FOUND",
	6: "ALREADY_EXISTS", 7: "PERMISSION_DENIED", 8: "RESOURCE_EXHAUSTED", 9: "FAILED_PRECONDITION",
	10: "ABORTED", 11: "OUT_OF_RANGE", 12: "UNIMPLEMENTED", 13: "INTERNAL", 14: "UNAVAILABLE",
	15: "DATA_LOSS", 16: "UNAUTHENTICATED",
}

// Detail holds the members of the ErrorInfo and RetryInfo detail types.
type Detail struct {
	Reason     string `json:"reason"`
	RetryDelay string `json:"retryDelay"`
}

// TranslateError is the transport.ErrorTranslator for Google APIs.
func TranslateError(providerName string, status int, _ http.Header, body []byte) *apierror.APIError {
	var envelope struct {
		Error Status `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	return envelope.Error.translate(providerName, status, string(body))
}

// Reported translates an error sent inside a response that had already started.
func (s Status) Reported(providerName string) *apierror.APIError {
	if s.Code >= http.StatusBadRequest {
		return s.translate(providerName, s.Code, "")
	}
	if s.Status == "" && s.Code > 0 && s.Code < len(rpcCodes) {
		s.Status = rpcCodes[s.Code]
	}
	return s.blameProject(providerName, apierror.ProviderReportedError(providerName, apierror.ProviderErrorDetails{Message: s.Message, Status: s.Status}))
}

func (s Status) translate(providerName string, status int, body string) *apierror.APIError {
	var retryAfter time.Duration
	for _, detail := range s.Details {
		// A bad API key is reported as a 400, which would blame the client.
		if detail.Reason == "API_KEY_INVALID" {
			status = http.StatusUnauthorized
		}
		if delay, err := time.ParseDuration(detail.RetryDelay); err == nil && delay > 0 {
			retryAfter = delay
		}
	}
	translated := apierror.ProviderAPIError(providerName, status, apierror.ProviderErrorDetails{
		Message: s.Message,
		Body:    body,
		Status:  s.Status,
	})
	translated.RetryAfter = retryAfter
	return s.blameProject(providerName, translated)
}

// blameProject corrects an error about something that the operator's project lacks, such
// as billing or a supported region. Google reports it as a bad request.
func (s Status) blameProject(providerName string, translated *apierror.APIError) *apierror.APIError {
	if s.Status == "FAILED_PRECONDITION" {
		translated.Status, translated.Type, translated.Code = http.StatusBadGateway, "provider_error", "provider_misconfigured"
		translated.Message = providerName + " does not serve the gateway's project in its present state."
	}
	return translated
}
