package reliability

import (
	"errors"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
)

// verdict is what the end of a request says about its target.
type verdict int

const (
	unknown   verdict = iota // nothing
	answered                 // it works, but refused this request because of its content
	succeeded                // it works
	failed
)

// judgeConnection tells whether the provider could be reached.
func judgeConnection(outcome execution.Outcome) verdict {
	switch {
	case outcome.Local && outcome.Status == 0:
		return unknown
	case outcome.Unreachable:
		return failed
	default:
		return succeeded
	}
}

// judgeModel tells whether the model did what it was asked for. Whatever else
// goes wrong after connecting counts against the model alone: a status can
// depend on the endpoint, on the rights of the credentials and on what the
// caller sent, so it must not stop requests to the provider's other models.
func judgeModel(outcome execution.Outcome) verdict {
	if outcome.Local || outcome.Unreachable {
		return unknown
	}
	err := outcome.Err
	if err == nil {
		if outcome.Status < http.StatusBadRequest {
			return succeeded
		}
		err = apierror.ProviderAPIError("", outcome.Status, apierror.ProviderErrorDetails{})
	}
	if reported, ok := errors.AsType[*apierror.APIError](err); ok {
		switch reported.Class() {
		case apierror.ClassFinal:
			return answered
		case apierror.ClassRefused:
			return unknown
		}
	}
	return failed
}
