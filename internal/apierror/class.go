package apierror

// Class says what the gateway may do after a provider attempt failed.
type Class int

const (
	// ClassFinal failures are the request's own fault, or end its execution.
	// Another target would not help.
	ClassFinal Class = iota
	// ClassTransient failures may not repeat on another target. Trying one adds
	// load during an incident, so it has to fit the retry budget.
	ClassTransient
	// ClassAccount failures concern the gateway's own standing with the provider:
	// its credential, its balance, or its access to the model. Another target can
	// serve the request, but only an operator can repair this one.
	ClassAccount
	// ClassRefused failures happened locally, before anything was sent, because
	// the target's circuit is open or its concurrency limit is reached.
	ClassRefused
)

// Failover reports whether another target may be tried.
func (c Class) Failover() bool { return c != ClassFinal }

func (c Class) String() string {
	switch c {
	case ClassTransient:
		return "transient"
	case ClassAccount:
		return "account"
	case ClassRefused:
		return "refused"
	default:
		return "final"
	}
}

// Class derives the failure class from the error's stable type and code.
func (e *APIError) Class() Class {
	if e == nil {
		return ClassFinal
	}
	switch e.Code {
	case "provider_attempt_budget_exhausted":
		return ClassFinal
	case "provider_unavailable":
		return ClassRefused
	case "provider_auth_failed", "provider_misconfigured", "provider_model_unavailable", "quota_exceeded":
		return ClassAccount
	}
	switch e.Type {
	case "provider_error", "rate_limit_error", "timeout_error":
		return ClassTransient
	default:
		return ClassFinal
	}
}
