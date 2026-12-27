// Package mcp implements the tools part of the Model Context Protocol over
// streamable HTTP: a stateless server, a client for upstream servers, and an
// aggregate that offers the tools of several sources as one. The gateway adapts
// its stores and permissions to the ToolSource interface.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ProtocolVersionLatest is the newest revision of the protocol that Polaris speaks.
// Since then there is no handshake: every request names its revision and what the client
// can do, and repeats in headers what a server between the two wants to know. In the older
// revisions a client sends initialize first.
const ProtocolVersionLatest = "2026-07-28"

// protocolVersions are all revisions that Polaris speaks, the newest first.
var protocolVersions = []string{ProtocolVersionLatest, versionHandshake, versionFallback, "2025-03-26"}

const (
	// versionHandshake is the newest revision with initialize.
	versionHandshake = "2025-11-25"
	// versionFallback is for an upstream server that does not know the latest revision and
	// does not say what else it speaks. Every server that reads the header knows this one.
	versionFallback = "2025-06-18"
)

// JSON-RPC methods that the server answers.
const (
	MethodDiscover   = "server/discover"
	MethodInitialize = "initialize"
	MethodPing       = "ping"
	MethodToolsList  = "tools/list"
	MethodToolsCall  = "tools/call"
)

// Members of _meta in the latest revision.
const (
	metaVersion      = "io.modelcontextprotocol/protocolVersion"
	metaCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaClientInfo   = "io.modelcontextprotocol/clientInfo"
	metaServerInfo   = "io.modelcontextprotocol/serverInfo"
)

// resultComplete is the resultType of a final result. Servers of the older revisions
// leave it out.
const resultComplete = "complete"

// listTTL is how long a list of tools can be used before it is asked for again.
const listTTL = 30 * time.Second

// introduce returns how a version of Polaris presents itself to clients and servers.
func introduce(version string) json.RawMessage {
	info, _ := json.Marshal(map[string]string{"name": "polaris", "version": version}) // Texts can always be encoded.
	return info
}

// Tool is one tool in the result of tools/list. What Polaris does not need itself
// stays raw, so that nothing an upstream server says about its tool is lost.
type Tool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description,omitempty"`
	Icons        json.RawMessage `json:"icons,omitempty"`
	InputSchema  json.RawMessage `json:"inputSchema,omitempty"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Annotations  json.RawMessage `json:"annotations,omitempty"`
	Meta         json.RawMessage `json:"_meta,omitempty"`
}

// anyArguments is the schema of a tool that says nothing about its arguments.
const anyArguments = `{"type":"object"}`

// InputSchema returns the schema for the arguments of a tool in the form that the protocol
// requires: it has to say that they are an object. Servers often forget that, above all for
// tools without arguments. With an error, the result permits any arguments.
func InputSchema(schema json.RawMessage) (json.RawMessage, error) {
	schema = bytes.TrimSpace(schema)
	if len(schema) == 0 {
		return json.RawMessage(anyArguments), nil
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(schema, &members) != nil {
		return json.RawMessage(anyArguments), errors.New("the input schema is not an object")
	}
	switch kind, named := members["type"]; {
	case len(members) == 0:
		return json.RawMessage(anyArguments), nil
	case !named:
		return append([]byte(`{"type":"object",`), schema[1:]...), nil
	case string(kind) != `"object"`:
		return json.RawMessage(anyArguments), errors.New(`the input schema does not have the type "object"`)
	}
	return schema, nil
}

// ToolResult is the result of tools/call. The content blocks stay raw: there are
// text, image, audio and resource blocks, each with members of its own.
type ToolResult struct {
	ResultType        string                     `json:"resultType,omitempty"`
	Content           []json.RawMessage          `json:"content"`
	StructuredContent json.RawMessage            `json:"structuredContent,omitempty"`
	IsError           bool                       `json:"isError"`
	Meta              map[string]json.RawMessage `json:"_meta,omitempty"`
}

// TextResult is the result of a tool that returns text and, unless structured is
// nil, a value to go with it.
func TextResult(text string, structured any) (ToolResult, error) {
	block, err := json.Marshal(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{"text", text})
	if err != nil {
		return ToolResult{}, err
	}
	result := ToolResult{Content: []json.RawMessage{block}}
	if structured != nil {
		result.StructuredContent, err = json.Marshal(structured)
	}
	return result, err
}

// ToolSource is a set of tools: a local toolset, an upstream server or an
// aggregate.
//
// An *Error from its methods is for the caller of the tool and is passed on. Any
// other error is internal: the caller learns only that the request failed.
type ToolSource interface {
	// ListTools returns all tools. With a *PartialError it returns those that it could get.
	ListTools(ctx context.Context) ([]Tool, error)
	CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error)
}
