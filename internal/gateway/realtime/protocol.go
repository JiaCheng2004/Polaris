package realtime

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

// conversation is the provider's side of a session. An event for which Send
// returns an error has not reached the provider.
type conversation[In, Out any] interface {
	Send(event In) error
	Events() <-chan Out
	Close() error
}

// protocol is one kind of session: its configuration, the events that a client
// may send (In) and those that it receives (Out).
type protocol[Config, In, Out any] struct {
	kind         durablesession.Kind
	object       string // as the descriptor calls the session
	path         string // of the socket, up to the ID of the session
	idPrefix     string
	secretPrefix string
	responds     bool // the provider answers, and reports what each answer has used
	cancel       In   // stops the running answer

	// complete fills in what a configuration leaves out, and refuses what the
	// gateway does not support for any model.
	complete func(snapshot *gwruntime.Snapshot, cfg *Config) error
	// wanted says which model a configuration asks for, and what for.
	wanted func(cfg *Config) endpoint.Selection
	// choose finds the model and makes the configuration fit it.
	choose func(c *gin.Context, deps endpoint.Deps, cfg *Config) (provider.Model, error)
	// connect starts a session on the connection that the registry has.
	connect func(ctx context.Context, registry *provider.Registry, model provider.Model, cfg Config) (conversation[In, Out], error)

	inspectInput  func(snapshot *gwruntime.Snapshot, event In) (input, error)
	inspectOutput func(event *Out) output
	opened        func(descriptor modality.AudioSessionDescriptor) Out
	failed        func(eventID string, failure *modality.AudioError) Out
}

// input is what the gateway has to know about an event from the client.
type input struct {
	id       string // that the client gave it, if any
	audio    string // base64
	text     int    // bytes
	response bool   // asks for an answer
	cancel   bool   // stops the running answer
	close    bool   // ends the session
}

// member is what an event of some type has besides its type and its ID.
type member struct {
	name     string
	required bool
}

// checkMembers refuses an event that has a member of another type. What the client
// wants with it would be lost without a word.
func checkMembers(members map[string]member, kind string, present map[string]bool) error {
	own, known := members[kind]
	if !known {
		return apierror.InvalidRequest("unknown_event_type", "type", "Unknown type of event.")
	}
	for _, name := range slices.Sorted(maps.Keys(present)) {
		if present[name] && name != own.name {
			return apierror.InvalidRequest("invalid_json", name, fmt.Sprintf("Field '%s' does not belong to an event of type '%s'.", name, kind))
		}
	}
	if own.required && !present[own.name] {
		return apierror.InvalidRequest("missing_"+own.name, own.name, fmt.Sprintf("Field '%s' is required.", own.name))
	}
	return nil
}

// checkUpdate refuses an update that would change the choice of the model.
func checkUpdate(routing *modality.RoutingOptions) error {
	if routing == nil {
		return nil
	}
	return apierror.InvalidRequest("invalid_json", "session.routing", "Field 'session.routing' is not supported: a session keeps its model.")
}

// output is what the gateway has to know about an event for the client.
type output struct {
	partOfResponse bool   // so it has to name one
	responseID     string // which answer it belongs to, if any
	last           bool   // the answer is over
	refused        bool   // the provider will not give the answer that was asked for
	audio          string // base64
	text           int    // bytes
	usage          *modality.AudioUsage
	failure        *modality.AudioError
}
