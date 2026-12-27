package mcp

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

const jsonRPCVersion = "2.0"

// The error codes of JSON-RPC 2.0, and those of the Model Context Protocol, for which the
// range from -32099 to -32020 is reserved.
const (
	ErrCodeParse              = -32700
	ErrCodeInvalidRequest     = -32600
	ErrCodeMethodNotFound     = -32601
	ErrCodeInvalidParams      = -32602
	ErrCodeInternal           = -32603
	ErrCodeHeaderMismatch     = -32020
	ErrCodeUnsupportedVersion = -32022
)

// Request is a JSON-RPC 2.0 request or notification. A notification omits id.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification reports whether the request carries no id (fire-and-forget).
func (r Request) IsNotification() bool { return len(r.ID) == 0 }

// Response is a JSON-RPC 2.0 response. Exactly one of Result/Error is set. An error has no
// id if that of the request could not be read.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC 2.0 error object. It reaches the caller.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message) }

// protocol reports whether the error is about the exchange of messages between one client
// and one server.
func (e *Error) protocol() bool { return e.Code >= -32099 && e.Code <= ErrCodeHeaderMismatch }

// status returns the HTTP status that the latest revision wants for the error.
func (e *Error) status() int {
	switch e.Code {
	case ErrCodeMethodNotFound:
		return http.StatusNotFound
	case ErrCodeInvalidParams:
		return http.StatusBadRequest
	}
	return http.StatusOK
}

// UnknownTool is the error for a tool that a source does not have.
func UnknownTool(name string) *Error {
	return &Error{Code: ErrCodeInvalidParams, Message: "unknown tool: " + name}
}

// decodeRequest parses one message. With an error it returns the id if that is
// usable, so that the caller can tell which request failed.
func decodeRequest(data []byte) (Request, *Error) {
	if err := jsonstrict.Check(data); err != nil {
		return Request{}, &Error{Code: ErrCodeParse, Message: "parse error: " + err.Error()}
	}
	var req Request
	if err := decode(data, &req); err != nil {
		return Request{}, &Error{Code: ErrCodeInvalidRequest, Message: "the body must be one JSON-RPC request"}
	}
	switch {
	case !req.IsNotification() && !validID(req.ID):
		return Request{}, &Error{Code: ErrCodeInvalidRequest, Message: "id must be a string or an integer"}
	case req.JSONRPC != jsonRPCVersion:
		return req, &Error{Code: ErrCodeInvalidRequest, Message: `jsonrpc must be "2.0"`}
	case req.Method == "":
		return req, &Error{Code: ErrCodeInvalidRequest, Message: "method is required"}
	}
	return req, nil
}

// decode reads what a client has sent. For encoding/json, "METHOD" would be the method as
// well, but not for others that may have checked the message on its way.
func decode(data []byte, dst any) error {
	return jsonv2.Unmarshal(data, dst, jsontext.AllowInvalidUTF8(true))
}

// validID reports whether id, which is valid JSON, is a string or an integer.
func validID(id json.RawMessage) bool {
	return id[0] == '"' || len(bytes.Trim(id, "-0123456789")) == 0
}
