package openaicompat

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

func translateError(providerName string, status int, _ http.Header, body []byte) *apierror.APIError {
	reported := decodeError(body)
	details := reported.details()
	details.Body = string(body)
	return apierror.ProviderAPIError(providerName, reported.status(status), details)
}

func decodeError(body []byte) *WireError {
	var envelope struct {
		Error *WireError `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	reported := envelope.Error
	if reported == nil {
		// Some servers send the members without the enclosing object.
		reported = &WireError{}
		_ = json.Unmarshal(body, reported)
	}
	if reported.Message == "" {
		reported.Message = scalar(validationMessage(body))
	}
	return reported
}

// WireError is the error object of the OpenAI wire format. Compatible servers
// vary it: some send numeric codes, and some a bare string in its place.
type WireError struct {
	Message scalar `json:"message"`
	Type    scalar `json:"type"`
	Code    scalar `json:"code"`
	Param   scalar `json:"param"`
	// Metadata is what OpenRouter tells about an error: its kind, the input or the
	// patterns for which a filter refused the request, and the budget that is spent.
	Metadata struct {
		ErrorType    scalar   `json:"error_type"`
		Reasons      []scalar `json:"reasons"`
		FlaggedInput scalar   `json:"flagged_input"`
		Patterns     []scalar `json:"patterns"`
		LimitSource  scalar   `json:"limit_source"`
	} `json:"metadata"`
}

func (e *WireError) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*e = WireError{Message: scalar(text)}
		return nil
	}
	type object WireError
	_ = json.Unmarshal(data, (*object)(e))
	return nil
}

// Reported translates an error sent with a 200 status: inside a stream, or in
// place of a response.
func (e *WireError) Reported(providerName string) *apierror.APIError {
	return apierror.ProviderReportedError(providerName, e.details())
}

func (e *WireError) details() apierror.ProviderErrorDetails {
	details := apierror.ProviderErrorDetails{
		Message: string(e.Message),
		Type:    string(cmp.Or(e.Type, e.Metadata.ErrorType)),
		Code:    string(e.Code),
		Param:   string(e.Param),
	}
	if e.Metadata.FlaggedInput != "" || len(e.Metadata.Reasons)+len(e.Metadata.Patterns) > 0 {
		details.Code = "content_filter"
	}
	// xAI refuses content like a missing permission. After this sentence it names the
	// operator's team and API key.
	const violation = "Content violates usage guidelines."
	if rest, found := strings.CutPrefix(details.Message, violation); found {
		details.Code, details.Message = "content_policy_violation", violation
		if _, check, found := strings.Cut(rest, "Failed check: "); found {
			details.Message += " Failed check: " + check
		}
	}
	return details
}

// status corrects the HTTP status of the failures that some providers report
// under a misleading one. The status decides whose fault a failure is.
func (e *WireError) status(reported int) int {
	switch {
	case reported == http.StatusForbidden && e.Metadata.LimitSource != "":
		// OpenRouter's answer when a budget of the operator is spent.
		return http.StatusPaymentRequired
	case reported == http.StatusBadRequest && strings.HasPrefix(string(e.Message), "Incorrect API key"):
		// xAI documents 400 for a key it does not know.
		return http.StatusUnauthorized
	}
	return reported
}

// validationMessage reads the errors of servers built on FastAPI, such as
// Mistral's: a "detail" that is text or a list of rejected members, sometimes
// wrapped in "message".
func validationMessage(body []byte) string {
	var document struct {
		Detail  json.RawMessage `json:"detail"`
		Message struct {
			Detail json.RawMessage `json:"detail"`
		} `json:"message"`
	}
	_ = json.Unmarshal(body, &document)
	detail := document.Detail
	if len(detail) == 0 {
		detail = document.Message.Detail
	}
	var text string
	if json.Unmarshal(detail, &text) == nil {
		return text
	}
	var issues []struct {
		Location []scalar `json:"loc"`
		Message  string   `json:"msg"`
	}
	_ = json.Unmarshal(detail, &issues)
	lines := make([]string, 0, len(issues))
	for _, issue := range issues {
		path := make([]string, len(issue.Location))
		for index, element := range issue.Location {
			path[index] = string(element)
		}
		lines = append(lines, strings.Join(path, ".")+": "+issue.Message)
	}
	return strings.Join(lines, "; ")
}

// scalar accepts any JSON scalar as text. Other values decode as empty.
type scalar string

func (s *scalar) UnmarshalJSON(data []byte) error {
	var text string
	switch {
	case json.Unmarshal(data, &text) == nil:
		*s = scalar(text)
	case strings.ContainsAny(string(data[:1]), "{[n"):
		*s = ""
	default:
		*s = scalar(data)
	}
	return nil
}
