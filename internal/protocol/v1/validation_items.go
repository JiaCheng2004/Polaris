package v1

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
)

func (c FunctionCall) validate(v *validator, path string, partial bool) {
	requireName(v, path+".call_id", c.CallID)
	if c.Index < 0 {
		v.add(path+".index", "out_of_range", "cannot be negative")
	}
	requireToolName(v, path+".name", c.Name)
	if len(c.ProviderState) > 0 {
		validateJSONObject(v, path+".provider_state", c.ProviderState)
	}
	if partial {
		if len(c.Arguments) > 0 && bytes.IndexByte(c.Arguments, 0) >= 0 {
			v.add(path+".arguments", "invalid_fragment", "cannot contain a NUL byte")
		}
	} else {
		validateJSONObject(v, path+".arguments", c.Arguments)
	}
}

func (r FunctionResult) validate(v *validator, path string) {
	requireName(v, path+".call_id", r.CallID)
	if len(r.Content) == 0 {
		v.add(path+".content", "required", "function result content must not be empty")
	}
	validateToolResultContent(v, path+".content", r.Content)
}

func (d ToolDescriptor) validate(v *validator, path string) {
	requireToolName(v, path+".name", d.Name)
	validateJSONObject(v, path+".input_schema", d.InputSchema)
}

func (m MCPListTools) validate(v *validator, path string) {
	requireName(v, path+".server_label", m.ServerLabel)
	if m.Tools == nil {
		v.add(path+".tools", "required", "tools array is required")
	}
	name := v.distinct("tool name must be unique")
	for toolPath, tool := range each(v, path+".tools", m.Tools) {
		tool.validate(v, toolPath)
		name(toolPath+".name", tool.Name)
	}
}

func (m MCPApprovalRequest) validate(v *validator, path string, partial bool) {
	requireName(v, path+".approval_id", m.ApprovalID)
	requireName(v, path+".server_label", m.ServerLabel)
	requireToolName(v, path+".tool_name", m.ToolName)
	validateArguments(v, path+".arguments", m.Arguments, partial)
}

func (m MCPApprovalResponse) validate(v *validator, path string) {
	requireName(v, path+".approval_id", m.ApprovalID)
	if !m.Approved && strings.TrimSpace(m.Reason) == "" {
		v.add(path+".reason", "required", "denied approval requires a reason")
	}
}

func (m MCPCall) validate(v *validator, path string, partial bool) {
	requireName(v, path+".call_id", m.CallID)
	requireName(v, path+".server_label", m.ServerLabel)
	requireToolName(v, path+".tool_name", m.ToolName)
	validateArguments(v, path+".arguments", m.Arguments, partial)
	validateToolResultContent(v, path+".output", m.Output)
	if m.Error != nil {
		m.Error.validate(v, path+".error")
	}
}

func (h HostedToolCall) validate(v *validator, path string, partial bool) {
	requireName(v, path+".call_id", h.CallID)
	requireToolName(v, path+".tool_name", h.ToolName)
	validateArguments(v, path+".arguments", h.Arguments, partial)
}

func (h HostedToolResult) validate(v *validator, path string) {
	requireName(v, path+".call_id", h.CallID)
	if len(h.Content) == 0 {
		v.add(path+".content", "required", "hosted tool result content must not be empty")
	}
	validateToolResultContent(v, path+".content", h.Content)
}

func (c ComputerAction) validate(v *validator, path string, partial bool) {
	requireName(v, path+".call_id", c.CallID)
	validateArguments(v, path+".action", c.Action, partial)
}

func (c ComputerResult) validate(v *validator, path string) {
	requireName(v, path+".call_id", c.CallID)
	if len(c.Content) == 0 {
		v.add(path+".content", "required", "computer result content must not be empty")
	}
	validateToolResultContent(v, path+".content", c.Content)
}

func (c CodeExecution) validate(v *validator, path string) {
	requireName(v, path+".call_id", c.CallID)
	requireName(v, path+".language", c.Language)
	if c.Code == "" {
		v.add(path+".code", "required", "code must not be empty")
	}
}

func (c CodeResult) validate(v *validator, path string) {
	requireName(v, path+".call_id", c.CallID)
	for assetPath, asset := range each(v, path+".assets", c.Assets) {
		asset.validate(v, assetPath)
	}
}

func (t Tool) Validate() error {
	v := &validator{}
	t.validate(v, "tool")
	return v.err()
}

func (t Tool) validate(v *validator, path string) {
	if t.Type != ToolTypeFunction && t.Type != ToolTypeMCP && t.Type != ToolTypeProvider {
		v.add(path+".type", "invalid_enum", "unknown tool type")
	}
	if countNonNil(t.Function, t.MCP, t.Provider) != 1 {
		v.add(path, "one_of", "exactly one tool payload is required")
	}
	switch t.Type {
	case ToolTypeFunction:
		if t.Function == nil {
			v.add(path+".function", "required", "function payload is required")
		}
	case ToolTypeMCP:
		if t.MCP == nil {
			v.add(path+".mcp", "required", "mcp payload is required")
		}
	case ToolTypeProvider:
		if t.Provider == nil {
			v.add(path+".provider", "required", "provider payload is required")
		}
	}
	if t.Function != nil {
		t.Function.validate(v, path+".function")
	}
	if t.MCP != nil {
		t.MCP.validate(v, path+".mcp")
	}
	if t.Provider != nil {
		t.Provider.validate(v, path+".provider")
	}
}

func (t Tool) name() string {
	switch {
	case t.Function != nil:
		return t.Function.Name
	case t.MCP != nil:
		return t.MCP.ServerLabel
	case t.Provider != nil:
		return t.Provider.Name
	default:
		return ""
	}
}

func (t FunctionTool) validate(v *validator, path string) {
	requireToolName(v, path+".name", t.Name)
	validateJSONObject(v, path+".input_schema", t.InputSchema)
}

func (t MCPTool) validate(v *validator, path string) {
	requireName(v, path+".server_label", t.ServerLabel)
	if (t.ServerURL == "") == (t.BindingID == "") {
		v.add(path, "one_of", "exactly one of server_url or binding_id is required")
	}
	if t.ServerURL != "" {
		parsed, err := url.Parse(t.ServerURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			v.add(path+".server_url", "invalid_url", "must be an absolute HTTPS URL")
		}
	}
	if t.BindingID != "" {
		requireName(v, path+".binding_id", t.BindingID)
	}
	if t.AuthRef != "" {
		requireName(v, path+".auth_ref", t.AuthRef)
	}
	validateUniqueStrings(v, path+".allowed_tools", t.AllowedTools)
	validateUniqueStrings(v, path+".denied_tools", t.DeniedTools)
	allowed := make(map[string]bool, len(t.AllowedTools))
	for _, name := range t.AllowedTools {
		allowed[name] = true
	}
	for namePath, name := range each(v, path+".denied_tools", t.DeniedTools) {
		if allowed[*name] {
			v.add(namePath, "conflict", "tool cannot be both allowed and denied")
		}
	}
	if t.Approval != ApprovalPolicyAlways && t.Approval != ApprovalPolicyNever && t.Approval != ApprovalPolicyPerTool {
		v.add(path+".approval", "invalid_enum", "unknown approval policy")
	}
	if t.Execution != MCPExecutionGateway && t.Execution != MCPExecutionProvider {
		v.add(path+".execution", "invalid_enum", "unknown MCP execution mode")
	}
	if t.Execution == MCPExecutionProvider && t.BindingID != "" {
		v.add(path+".binding_id", "conflict", "provider execution requires a provider-visible server URL")
	}
}

func (t ProviderTool) validate(v *validator, path string) {
	requireName(v, path+".provider", t.Provider)
	requireToolName(v, path+".name", t.Name)
	if len(t.Config) > 0 {
		validateJSONObject(v, path+".config", t.Config)
	}
}

func (c ToolChoice) validate(v *validator, path string) {
	if c.Mode != ToolChoiceAuto && c.Mode != ToolChoiceNone && c.Mode != ToolChoiceRequired && c.Mode != ToolChoiceNamed {
		v.add(path+".mode", "invalid_enum", "unknown tool choice mode")
	}
	if c.Mode == ToolChoiceNamed {
		if c.Type != ToolTypeFunction && c.Type != ToolTypeMCP && c.Type != ToolTypeProvider {
			v.add(path+".type", "invalid_enum", "named choice requires a valid tool type")
		}
		if c.Type == ToolTypeMCP {
			requireName(v, path+".name", c.Name)
		} else {
			requireToolName(v, path+".name", c.Name)
		}
	} else if c.Type != "" || c.Name != "" {
		v.add(path, "conflict", "type and name require named mode")
	}
}

// validateArguments accepts that a call in progress has none yet, which is null in JSON.
func validateArguments(v *validator, path string, data json.RawMessage, partial bool) {
	if !partial || len(data) > 0 && string(data) != "null" {
		validateJSONObject(v, path, data)
	}
}

func validateToolResultContent(v *validator, path string, content []ContentPart) {
	for partPath, part := range each(v, path, content) {
		part.validate(v, partPath)
		switch part.Type {
		case ContentTypeInputText, ContentTypeInputImage, ContentTypeInputAudio,
			ContentTypeInputVideo, ContentTypeInputFile, ContentTypeProviderExtension:
		default:
			v.add(partPath+".type", "invalid_tool_result", "tool results require input content parts")
		}
	}
}
