// Package broker serves the MCP endpoints of the evaluation modes. An MCP binding offers
// the tools of a toolset, which Polaris executes, or passes requests on to an upstream
// server with the credentials of the operator. The aggregate offers the tools of all
// bindings that the caller may use.
//
//	handler.go  the endpoints and what the caller may use
//	toolset.go  the tools of a toolset
//	proxy.go    upstream servers
package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
	"github.com/JiaCheng2004/Polaris/internal/transport"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

const (
	// upstreamTimeout is how long an upstream server may take to begin its answer. The rest
	// of it may take as long as the request, if the server does not fall silent.
	upstreamTimeout = time.Minute
	// clientTTL is how long the aggregate keeps the client for an upstream server.
	clientTTL = 10 * time.Minute
)

// Store is the part of the evaluation database that describes the tools.
type Store interface {
	GetMCPBinding(ctx context.Context, id string) (*store.MCPBinding, error)
	ListMCPBindings(ctx context.Context) ([]store.MCPBinding, error)
	GetToolset(ctx context.Context, id string) (*store.Toolset, error)
	GetToolDefinition(ctx context.Context, id string) (*store.ToolDefinition, error)
}

// Deps is what a Handler needs from the process.
type Deps struct {
	Runtime *gwruntime.Holder
	Store   Store
	Tools   *tooling.Registry
	Metrics *metrics.Recorder // may be nil
	Version string            // of Polaris, for MCP clients
}

// Handler serves the MCP endpoints.
type Handler struct {
	deps     Deps
	server   *mcp.Server
	clients  *store.TTLCache[*mcp.Client] // of the aggregate, by the ID of their binding
	upstream *http.Client
}

// New returns a Handler.
func New(deps Deps) *Handler { return newHandler(deps, upstreamTimeout) }

func newHandler(deps Deps, timeout time.Duration) *Handler {
	return &Handler{
		deps: deps, server: mcp.NewServer(deps.Version), clients: store.NewTTLCache[*mcp.Client](clientTTL),
		upstream: transport.WrapHTTPClient(&http.Client{
			Transport: transport.DefaultTransport(timeout),
			// A redirect would take the credentials of a binding to another place.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}),
	}
}

// Aggregate handles GET and POST /mcp. The names of its tools begin with the ID of their
// binding.
func (h *Handler) Aggregate(c *gin.Context) error {
	return h.observe(c, "mcp.aggregate", "mcp_aggregate", "_aggregate", func() error {
		if c.Request.Method == http.MethodGet {
			return describe(c, gin.H{"aggregate": true})
		}
		ctx, access := c.Request.Context(), h.access(c)
		bindings, err := h.deps.Store.ListMCPBindings(ctx)
		if err != nil {
			return endpoint.StoreError(ctx, err)
		}
		var sources []mcp.Source
		for _, binding := range bindings {
			if access.refuses(binding) != nil {
				continue
			}
			source := mcp.Source{Name: binding.ID, Tools: toolset{h, binding.ToolsetID}}
			if binding.Kind == store.MCPBindingKindUpstreamProxy {
				source.Tools = h.client(binding)
			}
			sources = append(sources, source)
		}
		return h.serve(c, &mcp.Aggregate{Sources: sources})
	})
}

// client returns the client for the server of a binding. It is kept, because it remembers
// what the server has to offer. The server of a binding never changes.
func (h *Handler) client(binding store.MCPBinding) *mcp.Client {
	client, _ := h.clients.Load(binding.ID, func() (*mcp.Client, error) {
		return mcp.NewClient(binding.UpstreamURL, upstreamHeaders(binding), h.upstream, h.deps.Version), nil
	})
	return client
}

// Binding handles GET, POST and DELETE /mcp/:binding_id and the paths below it.
func (h *Handler) Binding(c *gin.Context) error {
	id := strings.TrimSpace(c.Param("binding_id"))
	return h.observe(c, "mcp.broker", "mcp_binding", id, func() error {
		if id == "" {
			return apierror.InvalidRequest("missing_binding_id", "binding_id", "MCP binding id is required.")
		}
		ctx, access := c.Request.Context(), h.access(c)
		if !access.caller.AllowsMCPBinding(id) {
			return bindingNotAllowed()
		}
		binding, err := h.binding(ctx, id)
		if err != nil {
			return err
		}
		obs.AnnotateCurrentSpan(ctx,
			attribute.String("polaris.mcp_binding_kind", string(binding.Kind)), attribute.String("polaris.toolset_id", binding.ToolsetID))
		middleware.SetRequestOutcome(c, middleware.RequestOutcome{InterfaceFamily: "mcp", MCPBinding: id, Toolset: binding.ToolsetID})
		if err := access.refuses(*binding); err != nil {
			return err
		}
		if binding.Kind == store.MCPBindingKindUpstreamProxy {
			return h.pass(c, *binding)
		}
		return h.local(c, *binding)
	})
}

// observe runs an endpoint inside of a span and counts how it ended.
func (h *Handler) observe(c *gin.Context, span, operation, binding string, run func() error) error {
	ctx, current := obs.StartInternalSpan(c.Request.Context(), span, attribute.String("polaris.mcp_binding_id", binding))
	defer current.End()
	c.Request = c.Request.WithContext(ctx)
	middleware.SetRequestOutcome(c, middleware.RequestOutcome{InterfaceFamily: "mcp", MCPBinding: binding})

	err := run()
	status := "ok"
	var refusal *apierror.APIError
	var answered *answeredError
	switch {
	case errors.As(err, &answered):
		level, event := slog.LevelError, "mcp request failed"
		if partial := new(mcp.PartialError); errors.As(answered.cause, &partial) {
			level, event = slog.LevelWarn, "mcp tools incomplete"
		}
		slog.Log(ctx, level, event, "request_id", middleware.GetRequestID(c), "mcp_binding", binding, "error", answered.cause)
		status, err = "error", nil
	case errors.As(err, &refusal) && refusal.Status == http.StatusForbidden:
		status = "forbidden"
	case err != nil || c.Writer.Status() >= http.StatusBadRequest:
		status = "error"
	}
	h.deps.Metrics.IncMCPRequest(operation, status)
	return err
}

// answeredError is a failure that the caller has been told about already.
type answeredError struct{ cause error }

func (e *answeredError) Error() string { return e.cause.Error() }

func (h *Handler) binding(ctx context.Context, id string) (*store.MCPBinding, error) {
	err := store.ErrNotFound
	var binding *store.MCPBinding
	if endpoint.Comparable(id) {
		binding, err = h.deps.Store.GetMCPBinding(ctx, id)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierror.NewError(http.StatusNotFound, "invalid_request_error", "binding_not_found", "binding_id", "MCP binding was not found.")
	}
	if err != nil {
		return nil, endpoint.StoreError(ctx, err)
	}
	return binding, nil
}

// access is what a caller may use.
type access struct {
	caller middleware.AuthContext
	tools  bool // Polaris executes tools
}

func (h *Handler) access(c *gin.Context) access {
	snapshot := middleware.RuntimeSnapshot(c, h.deps.Runtime)
	return access{
		caller: middleware.GetAuthContext(c),
		tools:  snapshot != nil && snapshot.Config.Tools.Enabled,
	}
}

// refuses returns why the caller cannot use a binding, or nil.
func (a access) refuses(binding store.MCPBinding) error {
	switch {
	case !a.caller.AllowsMCPBinding(binding.ID):
		return bindingNotAllowed()
	case !binding.Enabled:
		return forbidden("binding_disabled", "MCP binding is disabled.")
	case binding.Kind == store.MCPBindingKindUpstreamProxy:
		return nil
	case binding.Kind != store.MCPBindingKindLocalToolset:
		return fmt.Errorf("MCP binding %s has the unknown kind %q", binding.ID, binding.Kind)
	case !a.tools:
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "tools_disabled", "", "Local tool execution is disabled.")
	case !a.caller.AllowsToolset(binding.ToolsetID):
		return forbidden("toolset_not_allowed", "API key is not permitted to use this toolset.")
	}
	return nil
}

func bindingNotAllowed() error {
	return forbidden("mcp_binding_not_allowed", "API key is not permitted to use this MCP binding.")
}

func forbidden(code, message string) error {
	return apierror.NewError(http.StatusForbidden, "permission_error", code, "binding_id", message)
}

// local answers a request to a binding whose tools Polaris executes.
func (h *Handler) local(c *gin.Context, binding store.MCPBinding) error {
	ctx, span := obs.StartInternalSpan(c.Request.Context(), "mcp.local_toolset",
		attribute.String("polaris.mcp_binding_id", binding.ID), attribute.String("polaris.toolset_id", binding.ToolsetID))
	defer span.End()
	c.Request = c.Request.WithContext(ctx)
	switch {
	case strings.Trim(c.Param("path"), "/") != "":
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "binding_path_not_found", "path", "The binding of a local toolset has no paths.")
	case c.Request.Method == http.MethodPost:
		return h.serve(c, toolset{h, binding.ToolsetID})
	}
	return describe(c, gin.H{"binding_id": binding.ID, "kind": binding.Kind, "toolset_id": binding.ToolsetID})
}

// describe answers GET with what the endpoint is. An MCP client uses GET to listen for
// messages of the server, but Polaris has none, for which the protocol requires a 405.
func describe(c *gin.Context, document gin.H) error {
	if c.Request.Method != http.MethodGet || strings.Contains(c.GetHeader("Accept"), "text/event-stream") {
		c.Header("Allow", "GET, POST")
		return apierror.NewError(http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "", "This MCP endpoint has no sessions and no messages of its own. Use POST.")
	}
	document["transport"] = "streamable_http"
	document["protocol_version"] = mcp.ProtocolVersionLatest
	document["capabilities"] = gin.H{"tools": true}
	c.JSON(http.StatusOK, document)
	return nil
}

// serve lets the MCP server answer a POST.
func (h *Handler) serve(c *gin.Context, tools mcp.ToolSource) error {
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	switch err := h.server.Handle(c.Writer, c.Request, body, tools); {
	case err == nil:
		return nil
	case errors.Is(c.Request.Context().Err(), context.Canceled):
		return apierror.Disconnected(err)
	default:
		return &answeredError{err}
	}
}

// upstreamHeaders returns the headers of a binding. The control plane stores nothing but
// valid ones.
func upstreamHeaders(binding store.MCPBinding) map[string]string {
	var headers map[string]string
	_ = json.Unmarshal([]byte(binding.HeadersJSON), &headers)
	return headers
}
