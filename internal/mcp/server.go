package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// maxResultBytes bounds what one tool can put into the context of a model.
const maxResultBytes = 1 << 20

// incompleteKey is the member of _meta that names the sources whose tools are
// missing from a list, or are not all there.
const incompleteKey = "polaris/incomplete"

// Server answers MCP messages over streamable HTTP. It has no sessions: it can answer every
// request without the ones before, also those of the revisions with a handshake.
type Server struct {
	info json.RawMessage
}

// NewServer returns a Server that calls itself by the given version of Polaris.
func NewServer(version string) *Server { return &Server{info: introduce(version)} }

// Handle answers a POST whose body is one message. The error says what failed in the
// gateway or a source and is meant for the log: the answer does not contain it.
func (s *Server) Handle(w http.ResponseWriter, r *http.Request, body []byte, source ToolSource) error {
	request, refusal := decodeRequest(body)
	if refusal != nil {
		return write(w, http.StatusBadRequest, Response{ID: request.ID, Error: refusal})
	}
	if request.IsNotification() {
		w.WriteHeader(http.StatusAccepted)
		return nil
	}
	latest, refusal := checkVersion(r.Header, request)
	if refusal != nil {
		return write(w, http.StatusBadRequest, Response{ID: request.ID, Error: refusal})
	}
	result, err := s.answer(r.Context(), request, latest, source)
	if result != nil {
		return errors.Join(err, write(w, http.StatusOK, Response{ID: request.ID, Result: result}))
	}
	if refusal := new(Error); errors.As(err, &refusal) {
		status := http.StatusOK // as the older revisions want it
		if latest {
			status = refusal.status()
		}
		return write(w, status, Response{ID: request.ID, Error: refusal})
	}
	return errors.Join(fmt.Errorf("mcp %s: %w", request.Method, err), write(w, http.StatusOK, internalError(request.ID)))
}

func internalError(id json.RawMessage) Response {
	return Response{ID: id, Error: &Error{Code: ErrCodeInternal, Message: "the request could not be completed"}}
}

// checkVersion reports whether a request follows the latest revision, and refuses it if it
// does so only in part. Headers for arguments are not compared with them: nothing here
// reads these headers, and the Client makes its own.
func checkVersion(header http.Header, request Request) (bool, *Error) {
	var params struct {
		Name string `json:"name"`
		Meta struct {
			Version      string          `json:"io.modelcontextprotocol/protocolVersion"`
			Capabilities json.RawMessage `json:"io.modelcontextprotocol/clientCapabilities"`
		} `json:"_meta"`
	}
	_ = decode(request.Params, &params) // What cannot be read counts as missing.
	// A repeated header is a list, so it differs from the body, too: another server could
	// have read any of its values.
	field := func(name string) string { return strings.Join(header.Values(name), ",") }
	named := field(versionHeader)
	mismatch := func(name string) (bool, *Error) {
		return false, &Error{Code: ErrCodeHeaderMismatch, Message: "the header " + name + " is missing or differs from the body"}
	}
	switch version := cmp.Or(named, params.Meta.Version); {
	case params.Meta.Version != "" && params.Meta.Version != named:
		return mismatch(versionHeader)
	case version != "" && !slices.Contains(protocolVersions, version):
		data, _ := json.Marshal(map[string]any{"supported": protocolVersions, "requested": version})
		return false, &Error{Code: ErrCodeUnsupportedVersion, Message: "unsupported protocol version", Data: data}
	case version != ProtocolVersionLatest:
		return false, nil
	case params.Meta.Version == "" || !strings.HasPrefix(string(params.Meta.Capabilities), "{"):
		return false, &Error{Code: ErrCodeInvalidParams, Message: "params._meta must contain " + metaVersion + " and " + metaCapabilities}
	}
	if field(methodHeader) != request.Method {
		return mismatch(methodHeader)
	}
	if name, ok := decodeHeader(field(nameHeader)); request.Method == MethodToolsCall && (!ok || name != params.Name) {
		return mismatch(nameHeader)
	}
	return true, nil
}

// answer carries out a request. Beside a result, the error is a *PartialError.
func (s *Server) answer(ctx context.Context, request Request, latest bool, source ToolSource) (any, error) {
	switch {
	case request.Method == MethodToolsList:
		return s.listTools(ctx, request.Params, source)
	case request.Method == MethodToolsCall:
		return s.callTool(ctx, request.Params, source)
	case request.Method == MethodDiscover && latest:
		return s.cacheable(time.Hour, "public", map[string]any{
			"supportedVersions": protocolVersions, "capabilities": map[string]any{"tools": struct{}{}},
		}), nil
	case request.Method == MethodInitialize && !latest:
		return s.initialize(request.Params), nil
	case request.Method == MethodPing && !latest:
		return struct{}{}, nil
	}
	return nil, &Error{Code: ErrCodeMethodNotFound, Message: "method not found: " + request.Method}
}

func (s *Server) initialize(params json.RawMessage) any {
	var requested struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = decode(params, &requested) // Any other value gets the newest revision with this method.
	version := versionHandshake
	if requested.ProtocolVersion != ProtocolVersionLatest && slices.Contains(protocolVersions, requested.ProtocolVersion) {
		version = requested.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      s.info,
	}
}

// cacheable completes a result that clients may keep for a while. In the older revisions
// they ignore the additional members.
func (s *Server) cacheable(ttl time.Duration, scope string, result map[string]any) map[string]any {
	result["resultType"] = resultComplete
	result["ttlMs"] = ttl.Milliseconds()
	result["cacheScope"] = scope
	result["_meta"] = map[string]any{metaServerInfo: s.info}
	return result
}

func (s *Server) listTools(ctx context.Context, params json.RawMessage, source ToolSource) (any, error) {
	var page struct {
		Cursor string `json:"cursor"`
	}
	if len(params) > 0 && decode(params, &page) != nil || page.Cursor != "" {
		return nil, &Error{Code: ErrCodeInvalidParams, Message: "invalid cursor: the list has only one page"}
	}
	tools, err := source.ListTools(ctx)
	partial := new(PartialError)
	if err != nil && !errors.As(err, &partial) {
		return nil, err
	}
	if tools == nil {
		tools = []Tool{}
	}
	result := s.cacheable(listTTL, "private", map[string]any{"tools": tools})
	if err != nil {
		result["ttlMs"] = 0
		result["_meta"] = map[string]any{metaServerInfo: s.info, incompleteKey: partial.Sources()}
	}
	return result, err
}

func (s *Server) callTool(ctx context.Context, params json.RawMessage, source ToolSource) (any, error) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := decode(params, &call); err != nil || strings.TrimSpace(call.Name) == "" {
		return nil, &Error{Code: ErrCodeInvalidParams, Message: "tools/call requires a tool name"}
	}
	result, err := source.CallTool(ctx, strings.TrimSpace(call.Name), call.Arguments)
	if err != nil {
		return nil, err
	}
	encoded, err := s.encode(result)
	if err == nil && len(encoded) > maxResultBytes {
		if result, err = TextResult("tool result exceeded the size limit", nil); err != nil {
			return nil, err
		}
		result.IsError = true
		encoded, err = s.encode(result)
	}
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func (s *Server) encode(result ToolResult) (json.RawMessage, error) {
	meta := map[string]json.RawMessage{}
	maps.Copy(meta, result.Meta)
	meta[metaServerInfo] = s.info
	result.ResultType, result.Meta = resultComplete, meta
	if result.Content == nil {
		result.Content = []json.RawMessage{}
	}
	return json.Marshal(result)
}

func write(w http.ResponseWriter, status int, response Response) error {
	response.JSONRPC = jsonRPCVersion
	body, err := json.Marshal(response)
	if err != nil {
		return errors.Join(err, write(w, http.StatusOK, internalError(response.ID)))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
	return nil
}
