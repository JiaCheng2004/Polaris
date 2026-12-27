package broker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/transport"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

// upstreamName is how errors call an upstream server. They must not contain its address.
const upstreamName = "The MCP server"

// The headers that pass through in each direction beside those of the protocol. Everything
// else stays here: the credentials of the caller, and what an upstream server says about its
// connection or wants to store in the browser of the caller.
var (
	requestHeaders  = []string{"Accept", "Content-Type", "Last-Event-Id"}
	responseHeaders = []string{"Cache-Control", "Content-Type", "Retry-After", "X-Accel-Buffering"}
)

func copyHeaders(to, from http.Header, names []string) {
	mcp.CopyHeaders(to, from)
	for _, name := range names {
		if values := from.Values(name); len(values) > 0 {
			to[name] = values
		}
	}
}

// pass sends the request of the caller to the upstream server of a binding and passes on
// its answer.
func (h *Handler) pass(c *gin.Context, binding store.MCPBinding) error {
	ctx, span := obs.StartInternalSpan(c.Request.Context(), "mcp.proxy", attribute.String("polaris.mcp_binding_id", binding.ID))
	defer span.End()
	err := h.forward(ctx, c, binding)
	obs.RecordSpanError(span, err)
	return err
}

func (h *Handler) forward(ctx context.Context, c *gin.Context, binding store.MCPBinding) error {
	target, err := mcp.UpstreamURL(binding.UpstreamURL, c.Param("path"))
	if err != nil {
		return apierror.InvalidRequest("invalid_binding_path", "path", "The path cannot be passed on to the MCP server: "+err.Error()+".")
	}
	target.RawQuery = c.Request.URL.RawQuery
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, c.Request.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	copyHeaders(request.Header, c.Request.Header, requestHeaders)
	for name, value := range upstreamHeaders(binding) {
		request.Header.Set(name, value)
	}
	obs.InjectHTTPHeaders(ctx, request.Header)

	response, err := transport.DoLongBody(h.upstream, request)
	if err != nil {
		return endpoint.CallError(ctx, upstreamName, err)
	}
	defer func() { _ = response.Body.Close() }()
	switch status := response.StatusCode; {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// The caller cannot do anything about the credentials of the binding, and an MCP
		// client would take a 401 for a failed login at the gateway.
		return apierror.ProviderAuthError(upstreamName, "The MCP server refused the credentials of the binding.")
	case status >= 300 && status < 400:
		return apierror.NewError(http.StatusBadGateway, "provider_error", "provider_redirect_rejected", "binding_id",
			"The MCP server answered with a redirect, which is not followed. The binding needs the address behind it.")
	}
	copyHeaders(c.Writer.Header(), response.Header, responseHeaders)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(response.StatusCode)
	c.Writer.WriteHeaderNow()

	err = relay(c, response.Body)
	listens := c.Request.Method == http.MethodGet || c.GetHeader("Mcp-Method") == "subscriptions/listen"
	if listens && (errors.Is(err, execution.ErrStreamIdleTimeout) || errors.Is(err, context.DeadlineExceeded)) {
		// The server had nothing to say. A client that listens for messages connects again.
		return nil
	}
	if err != nil {
		return endpoint.CallError(ctx, upstreamName, err)
	}
	return nil
}

// relay passes on what arrives at once, because an event may be all that comes for a
// while.
func relay(c *gin.Context, body io.Reader) error {
	c.Writer.Flush()
	buffer := make([]byte, 32<<10)
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			if _, err := c.Writer.Write(buffer[:n]); err != nil {
				return apierror.Disconnected(err)
			}
			c.Writer.Flush()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
