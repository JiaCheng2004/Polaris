// Package middleware holds what every request passes through before its handler:
// request IDs, the configuration snapshot, tracing, logging, metrics, recovery,
// CORS, load shedding, body limits, authentication, rate limits, budgets, usage
// records and idempotency. Handlers read what it found out through the functions
// on the gin context.
package middleware

import (
	"cmp"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
)

const (
	authContextKey = "polaris.auth"
	requestIDKey   = "polaris.request_id"
	traceIDKey     = "polaris.trace_id"
	outcomeKey     = "polaris.request_outcome"
	runtimeKey     = "polaris.runtime"
)

type AuthContext struct {
	OrganizationID     string
	ProjectID          string
	PrincipalID        string
	PrincipalKind      identity.PrincipalKind
	VirtualKeyID       string
	KeyID              string
	OwnerID            string
	KeyPrefix          string
	RateLimit          string
	AllowedModels      []string
	AllowedModalities  []modality.Modality
	AllowedToolsets    []string
	AllowedMCPBindings []string
	PolicyModels       []string
	PolicyModalities   []modality.Modality
	PolicyToolsets     []string
	PolicyMCPBindings  []string
	IsAdmin            bool
	Mode               string
	TokenSource        string
	Actions            []identity.Action
	Roles              []string
}

// DefaultProject is the project of evaluation keys that belong to nobody.
const DefaultProject = "legacy-default"

// FileProject returns the project that owns the files of the caller. In evaluation,
// keys need not belong to a project.
func (auth AuthContext) FileProject() string {
	return cmp.Or(strings.TrimSpace(auth.ProjectID), strings.TrimSpace(auth.OwnerID), DefaultProject)
}

// RequestOutcome is what a request did, for metrics, logs, traces and billing.
type RequestOutcome struct {
	Model              string
	Provider           string
	Modality           modality.Modality
	InterfaceFamily    string
	TokenSource        modality.TokenCountSource
	UsageComplete      bool
	CacheStatus        string
	FallbackModel      string
	FallbackProvider   string
	Toolset            string
	MCPBinding         string
	StatusCode         int
	ErrorType          string
	ProviderLatencyMs  int
	TotalLatencyMs     int
	PromptTokens       int
	CompletionTokens   int
	TotalTokens        int
	Tier               string
	Deployment         string
	CachedInputTokens  int
	CacheWrite5mTokens int
	CacheWrite1hTokens int
	ReasoningTokens    int
	InputImageTokens   int
	OutputImageTokens  int
	InputAudioTokens   int
	OutputAudioTokens  int
	CachedAudioTokens  int
	AudioSeconds       float64
	OutputAudioSeconds float64
	VideoSeconds       float64
	VideoResolution    string
	VideoWithAudio     bool
	Characters         int
	Images             int
	FinishReasons      []string
	Hedged             bool
	// Exposure is the worst that the request can have set off at providers. If nobody
	// says so, one of them may charge for it.
	Exposure execution.Exposure
}

// SetUsage takes over the token counts of a provider. Complete says that they cover
// all that providers can charge for the request, without which the hard budget
// charges the whole reservation.
func (outcome *RequestOutcome) SetUsage(usage modality.Usage, complete bool) {
	usage = usage.Normalized()
	outcome.TokenSource = usage.Source
	outcome.UsageComplete = complete && usage.Source == modality.TokenCountSourceProviderReported
	outcome.PromptTokens = usage.PromptTokens
	outcome.CompletionTokens = usage.CompletionTokens
	outcome.TotalTokens = usage.TotalTokens
	outcome.CachedInputTokens = usage.CachedInputTokens
	outcome.CacheWrite5mTokens = usage.CacheWrite5mTokens
	outcome.CacheWrite1hTokens = usage.CacheWrite1hTokens
	outcome.ReasoningTokens = usage.ReasoningTokens
}

func SetAuthContext(c *gin.Context, auth AuthContext) {
	c.Set(authContextKey, auth)
}

func GetAuthContext(c *gin.Context) AuthContext {
	value, ok := c.Get(authContextKey)
	if !ok {
		return AuthContext{}
	}
	auth, ok := value.(AuthContext)
	if !ok {
		return AuthContext{}
	}
	return auth
}

func SetRequestID(c *gin.Context, requestID string) {
	c.Set(requestIDKey, requestID)
}

func GetRequestID(c *gin.Context) string {
	value, ok := c.Get(requestIDKey)
	if !ok {
		return ""
	}
	requestID, _ := value.(string)
	return requestID
}

func SetTraceID(c *gin.Context, traceID string) {
	c.Set(traceIDKey, traceID)
}

func GetTraceID(c *gin.Context) string {
	value, ok := c.Get(traceIDKey)
	if !ok {
		return ""
	}
	traceID, _ := value.(string)
	return traceID
}

func SetRequestOutcome(c *gin.Context, outcome RequestOutcome) {
	if c != nil && (outcome.Tier == "" || outcome.Deployment == "") {
		if snapshot, ok := GetRuntimeSnapshot(c); ok && snapshot != nil {
			if providerConfig, exists := snapshot.Config.Providers[outcome.Provider]; exists {
				if outcome.Tier == "" {
					outcome.Tier = providerConfig.PricingTier
				}
				if outcome.Deployment == "" {
					outcome.Deployment = providerConfig.PricingDeployment
				}
			}
		}
	}
	c.Set(outcomeKey, outcome)
}

func GetRequestOutcome(c *gin.Context) (RequestOutcome, bool) {
	value, ok := c.Get(outcomeKey)
	if !ok {
		return RequestOutcome{}, false
	}
	outcome, ok := value.(RequestOutcome)
	if !ok {
		return RequestOutcome{}, false
	}
	return outcome, true
}

func SetRuntimeSnapshot(c *gin.Context, snapshot *gwruntime.Snapshot) {
	c.Set(runtimeKey, snapshot)
}

func GetRuntimeSnapshot(c *gin.Context) (*gwruntime.Snapshot, bool) {
	value, ok := c.Get(runtimeKey)
	if !ok {
		return nil, false
	}
	snapshot, ok := value.(*gwruntime.Snapshot)
	if !ok {
		return nil, false
	}
	return snapshot, true
}

func RuntimeSnapshot(c *gin.Context, holder *gwruntime.Holder) *gwruntime.Snapshot {
	if snapshot, ok := GetRuntimeSnapshot(c); ok {
		return snapshot
	}
	if holder == nil {
		return nil
	}
	return holder.Current()
}
