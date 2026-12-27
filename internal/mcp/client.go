package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	// maxResponseBytes bounds the answer of an upstream server.
	maxResponseBytes = 4 << 20
	// listTimeout bounds the wait for the tools of an upstream server.
	listTimeout = 5 * time.Second
	// maxListPages bounds what is read from a server that never stops.
	maxListPages = 10
)

// Client is a ToolSource that calls an upstream server over streamable HTTP. It
// sends the headers configured for that server and never a credential of the
// caller. It does not follow redirects, which would take those headers elsewhere.
//
// A Client remembers for a while which tools the server has and which revision it speaks.
type Client struct {
	url     string
	headers map[string]string
	http    *http.Client
	info    json.RawMessage
	nextID  atomic.Int64
	known   atomic.Pointer[catalog]

	mu      sync.Mutex
	listing *listing // the one at work, or nil
}

// catalog is what a server has said about itself.
type catalog struct {
	asked    time.Time
	fresh    time.Duration // how long the server wants the list to be used
	version  string        // empty if the server has not answered
	tools    []Tool
	mirrored map[string][]mirrored // by the name of the tool
}

// listing gets the tools of a server for everybody who waits for them.
type listing struct {
	done  chan struct{}
	found *catalog
	err   error
}

// NewClient returns a client for the server at url. The transport of httpClient has to limit
// how long a server may take to begin its answer. The time limit of httpClient is not used,
// because a tool may work for long while it reports its progress. The client calls itself by
// the given version of Polaris.
func NewClient(url string, headers map[string]string, httpClient *http.Client, version string) *Client {
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{url: url, headers: headers, http: transport.WrapHTTPClient(&client), info: introduce(version)}
}

// ListTools returns the tools on all pages of the server. With an error it returns those it
// got until then.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	if known := c.known.Load(); known != nil && time.Since(known.asked) < known.fresh {
		return known.tools, nil
	}
	found, err := c.ask(ctx)
	return found.tools, err
}

// ask gets the tools of the server and remembers them. Callers that come in the meantime
// wait for the same answer: otherwise all of them would ask at once when a list gets too old.
func (c *Client) ask(ctx context.Context) (*catalog, error) {
	c.mu.Lock()
	current := c.listing
	if current == nil {
		current = &listing{done: make(chan struct{})}
		c.listing = current
		// It must not end with the request that came first. It also has network attempts of
		// its own, or those of a request would limit the number of servers in an aggregate.
		ctx, cancel := execution.WithScope(context.WithoutCancel(ctx), maxListPages+2, listTimeout, listTimeout)
		go func() {
			defer cancel()
			current.found, current.err = c.list(ctx)
			c.mu.Lock()
			c.listing = nil
			c.mu.Unlock()
			close(current.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-current.done:
		return current.found, current.err
	case <-ctx.Done():
		return &catalog{}, ctx.Err()
	}
}

// list reads the tools in the revision that the server spoke the last time or else in the
// latest one. It goes on with another one if the server does not know that.
func (c *Client) list(ctx context.Context) (*catalog, error) {
	version := ProtocolVersionLatest
	if known := c.known.Load(); known != nil {
		version = known.version
	}
	found, err := c.pages(ctx, version)
	if version != ProtocolVersionLatest && found.version == "" && errors.As(err, new(*refusedError)) {
		found, err = c.pages(ctx, ProtocolVersionLatest) // It has been replaced by a newer server.
	}
	if other := otherVersion(err); other != "" && found.version == "" {
		return c.pages(ctx, other)
	}
	return found, err
}

// pages reads the tools in one revision of the protocol and remembers them.
func (c *Client) pages(ctx context.Context, version string) (*catalog, error) {
	found := &catalog{asked: time.Now(), fresh: listTTL, mirrored: map[string][]mirrored{}}
	params := map[string]any{}
	for range maxListPages {
		raw, err := c.call(ctx, version, MethodToolsList, params, nil)
		if err != nil {
			return found, err
		}
		var page struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
			TTL        *int64            `json:"ttlMs"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return found, fmt.Errorf("mcp upstream: decode tools/list: %w", err)
		}
		found.version = version
		for _, description := range page.Tools {
			if err := found.add(description); err != nil {
				slog.WarnContext(ctx, "tool of an MCP server left out", "server", c.name(), "error", err)
			}
		}
		if page.TTL != nil {
			ttl := min(*page.TTL, listTTL.Milliseconds())
			found.fresh = min(found.fresh, time.Duration(ttl)*time.Millisecond)
		}
		if page.NextCursor == "" {
			c.known.Store(found)
			return found, nil
		}
		params = map[string]any{"cursor": page.NextCursor}
	}
	return found, fmt.Errorf("mcp upstream: the list has more than %d pages", maxListPages)
}

// name returns what the log calls the server. The rest of its address can be a secret.
func (c *Client) name() string {
	if address, err := url.Parse(c.url); err == nil {
		return address.Host
	}
	return ""
}

// add adds a tool unless it breaks the rules of the protocol. Clients check them, too, and
// for many of them one such tool would make the whole list useless.
func (c *catalog) add(description json.RawMessage) error {
	var tool Tool
	if err := json.Unmarshal(description, &tool); err != nil {
		return err
	}
	if tool.Name == "" {
		return errors.New("it has no name")
	}
	var err error
	if tool.InputSchema, err = InputSchema(tool.InputSchema); err != nil {
		return fmt.Errorf("%s: %w", tool.Name, err)
	}
	if c.mirrored[tool.Name], err = mirroredArguments(tool.InputSchema); err != nil {
		return fmt.Errorf("%s: %w", tool.Name, err)
	}
	c.tools = append(c.tools, tool)
	return nil
}

// otherVersion returns the revision to go on with after an error, or nothing. A server that
// does not know the latest revision answers with 400, and may say which ones it speaks.
func otherVersion(err error) string {
	refusal := new(refusedError)
	if !errors.As(err, &refusal) || refusal.status != http.StatusBadRequest {
		return ""
	}
	if refusal.reason == nil || !refusal.reason.protocol() {
		return versionFallback
	}
	var versions struct {
		Supported []string `json:"supported"`
	}
	_ = json.Unmarshal(refusal.reason.Data, &versions)
	for _, version := range protocolVersions[1:] {
		if slices.Contains(versions.Supported, version) {
			return version
		}
	}
	return ""
}

// CallTool calls a tool of the server. The call is never repeated, because the tool may
// have been executed before the error.
func (c *Client) CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error) {
	known := c.known.Load()
	if known == nil || time.Since(known.asked) >= listTTL {
		switch found, err := c.ask(ctx); {
		case found.version != "":
			known = found
		case known == nil:
			return ToolResult{}, err
		}
		// Otherwise the old list has to do: a server without a list may well have the tool.
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage("{}")
	}
	header := http.Header{}
	if known.version == ProtocolVersionLatest {
		header.Set(nameHeader, encodeHeader(name))
		mirror(header, known.mirrored[name], arguments)
	}
	raw, err := c.call(ctx, known.version, MethodToolsCall, map[string]any{"name": name, "arguments": arguments}, header)
	if err != nil {
		if refusal := new(refusedError); errors.As(err, &refusal) {
			c.known.Store(nil) // The server may have changed.
		}
		return ToolResult{}, err
	}
	var result ToolResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return ToolResult{}, fmt.Errorf("mcp upstream: decode tools/call: %w", err)
	}
	if kind := cmp.Or(result.ResultType, resultComplete); kind != resultComplete {
		return ToolResult{}, fmt.Errorf("mcp upstream: the result has the type %q", kind)
	}
	return result, nil
}

// refusedError says that the server has refused a request.
type refusedError struct {
	status int
	reason *Error // may be nil
}

func (e *refusedError) Error() string {
	if e.reason != nil {
		return fmt.Sprintf("mcp upstream: status %d: %v", e.status, e.reason)
	}
	return fmt.Sprintf("mcp upstream: status %d", e.status)
}

// call sends a request and returns the result. It adds to params what the revision wants. An
// *Error is one for the caller of a tool.
func (c *Client) call(ctx context.Context, version, method string, params map[string]any, header http.Header) (json.RawMessage, error) {
	if version == ProtocolVersionLatest {
		params["_meta"] = map[string]any{metaVersion: version, metaClientInfo: c.info, metaCapabilities: struct{}{}}
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("mcp upstream: encode params: %w", err)
	}
	id := strconv.AppendInt(nil, c.nextID.Add(1), 10)
	body, err := json.Marshal(Request{JSONRPC: jsonRPCVersion, ID: id, Method: method, Params: encoded})
	if err != nil {
		return nil, fmt.Errorf("mcp upstream: encode request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, withoutURL(err)
	}
	if header != nil {
		request.Header = header
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set(versionHeader, version)
	if version == ProtocolVersionLatest {
		request.Header.Set(methodHeader, method)
	}
	for name, value := range c.headers {
		request.Header.Set(name, value)
	}
	obs.InjectHTTPHeaders(ctx, request.Header)

	response, err := transport.DoLongBody(c.http, request)
	if err != nil {
		return nil, withoutURL(err)
	}
	defer func() { _ = response.Body.Close() }()
	result, err := readResult(response, id)
	var reason *Error
	errors.As(err, &reason)
	switch status := response.StatusCode; {
	case status >= 200 && status < 300 && reason == nil:
		return result, err
	case method == MethodToolsCall && reason != nil && !reason.protocol() && status != http.StatusUnauthorized && status != http.StatusForbidden:
		return nil, reason
	default:
		// The caller cannot do anything about the credentials of the binding, nor about
		// how Polaris and the server talk to each other.
		return nil, &refusedError{status, reason}
	}
}

// withoutURL removes the address from an error of net/http. It can contain a
// credential, and errors are logged.
func withoutURL(err error) error {
	if request := new(url.Error); errors.As(err, &request) {
		err = request.Err
	}
	return fmt.Errorf("mcp upstream: %w", err)
}

// readResult returns the result of the request with the given id. In an event
// stream, other messages can come before it.
func readResult(resp *http.Response, id json.RawMessage) (json.RawMessage, error) {
	body := io.LimitReader(resp.Body, maxResponseBytes+1)
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType != "text/event-stream" {
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, fmt.Errorf("mcp upstream: read response: %w", err)
		}
		if len(data) > maxResponseBytes {
			return nil, fmt.Errorf("mcp upstream: response exceeds %d bytes", maxResponseBytes)
		}
		message, err := decodeMessage(data)
		if err != nil {
			return nil, err
		}
		return message.resultFor(id)
	}
	events := transport.NewSSEReaderWithLimit(body, maxResponseBytes)
	for {
		event, err := events.Next()
		if err != nil {
			return nil, fmt.Errorf("mcp upstream: event stream without an answer: %w", err)
		}
		if event.Data == "" || event.Event != "" && event.Event != "message" {
			continue
		}
		message, err := decodeMessage([]byte(event.Data))
		if err != nil {
			return nil, err
		}
		if message.Method == "" {
			return message.resultFor(id)
		}
	}
}

// message is anything that an upstream server can send. Only a request or a
// notification has a method.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *Error          `json:"error"`
}

func decodeMessage(data []byte) (message, error) {
	var m message
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("mcp upstream: decode response: %w", err)
	}
	if m.JSONRPC != jsonRPCVersion {
		return m, errors.New("mcp upstream: the response is not JSON-RPC 2.0")
	}
	return m, nil
}

func (m message) resultFor(id json.RawMessage) (json.RawMessage, error) {
	// An error has no id if the server could not read that of the request.
	if m.Error != nil && (bytes.Equal(m.ID, id) || len(m.ID) == 0 || string(m.ID) == "null") {
		return nil, m.Error
	}
	if !bytes.Equal(m.ID, id) {
		return nil, errors.New("mcp upstream: the response is for another request")
	}
	if !bytes.HasPrefix(m.Result, []byte("{")) {
		return nil, errors.New("mcp upstream: the response has no result")
	}
	return m.Result, nil
}
