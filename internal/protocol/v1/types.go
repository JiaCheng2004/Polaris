// Package v1 is the protocol of Polaris: interactions, their answers, and the events of their
// streams. It knows neither HTTP nor storage nor any provider.
package v1

import (
	"encoding/json"
	"time"
)

const Version = "v1"

type InteractionStatus string

const (
	InteractionStatusCreated        InteractionStatus = "created"
	InteractionStatusQueued         InteractionStatus = "queued"
	InteractionStatusInProgress     InteractionStatus = "in_progress"
	InteractionStatusRequiresAction InteractionStatus = "requires_action"
	InteractionStatusCompleted      InteractionStatus = "completed"
	InteractionStatusIncomplete     InteractionStatus = "incomplete"
	InteractionStatusFailed         InteractionStatus = "failed"
	InteractionStatusCancelled      InteractionStatus = "cancelled"
)

func (s InteractionStatus) Terminal() bool {
	switch s {
	case InteractionStatusRequiresAction,
		InteractionStatusCompleted,
		InteractionStatusIncomplete,
		InteractionStatusFailed,
		InteractionStatusCancelled:
		return true
	default:
		return false
	}
}

type InteractionRequest struct {
	ProtocolVersion string                     `json:"protocol_version"`
	Model           string                     `json:"model"`
	Instructions    []ContentPart              `json:"instructions,omitempty"`
	Input           []Item                     `json:"input,omitempty"`
	Tools           []Tool                     `json:"tools,omitempty"`
	ToolChoice      *ToolChoice                `json:"tool_choice,omitempty"`
	Output          OutputSpec                 `json:"output"`
	Generation      GenerationOptions          `json:"generation"`
	Reasoning       *ReasoningOptions          `json:"reasoning,omitempty"`
	Continuation    *Continuation              `json:"continuation,omitempty"`
	Execution       ExecutionPolicy            `json:"execution"`
	Metadata        map[string]string          `json:"metadata,omitempty"`
	Extensions      map[string]json.RawMessage `json:"extensions,omitempty"`
}

type InteractionResponse struct {
	ProtocolVersion     string                     `json:"protocol_version"`
	ID                  string                     `json:"id"`
	Status              InteractionStatus          `json:"status"`
	CreatedAt           time.Time                  `json:"created_at"`
	RequestedModel      string                     `json:"requested_model"`
	ResolvedProvider    string                     `json:"resolved_provider"`
	ResolvedModel       string                     `json:"resolved_model"`
	Output              []Item                     `json:"output,omitempty"`
	Continuation        *Continuation              `json:"continuation,omitempty"`
	Usage               UsageReport                `json:"usage"`
	Cost                *CostReport                `json:"cost,omitempty"`
	CapabilitiesUsed    []string                   `json:"capabilities_used,omitempty"`
	Warnings            []Warning                  `json:"warnings,omitempty"`
	Extensions          []ProviderExtension        `json:"extensions,omitempty"`
	TransportExtensions map[string]json.RawMessage `json:"transport_extensions,omitempty"`
	Incomplete          *IncompleteDetails         `json:"incomplete_details,omitempty"`
	Error               *ProtocolError             `json:"error,omitempty"`
	ProviderRequestID   string                     `json:"provider_request_id,omitempty"`
}

type IncompleteDetails struct {
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

type ExecutionPolicy struct {
	AllowExperimental bool       `json:"allow_experimental,omitempty"`
	AllowEmulation    bool       `json:"allow_emulation,omitempty"`
	Loss              LossPolicy `json:"loss"`
}

type GenerationOptions struct {
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	MaxOutputTokens  *int     `json:"max_output_tokens,omitempty"`
	Seed             *int64   `json:"seed,omitempty"`
	Stop             []string `json:"stop,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
}

type ReasoningMode string

const (
	ReasoningModeDisabled ReasoningMode = "disabled"
	ReasoningModeEnabled  ReasoningMode = "enabled"
	ReasoningModeAuto     ReasoningMode = "auto"
)

type ReasoningEffort string

const (
	ReasoningEffortMinimal ReasoningEffort = "minimal"
	ReasoningEffortLow     ReasoningEffort = "low"
	ReasoningEffortMedium  ReasoningEffort = "medium"
	ReasoningEffortHigh    ReasoningEffort = "high"
	ReasoningEffortXHigh   ReasoningEffort = "xhigh"
	ReasoningEffortMax     ReasoningEffort = "max"
	ReasoningEffortAuto    ReasoningEffort = "auto"
)

type ReasoningSummary string

const (
	ReasoningSummaryNone     ReasoningSummary = "none"
	ReasoningSummaryAuto     ReasoningSummary = "auto"
	ReasoningSummaryConcise  ReasoningSummary = "concise"
	ReasoningSummaryDetailed ReasoningSummary = "detailed"
)

type ReasoningOptions struct {
	Mode         ReasoningMode    `json:"mode"`
	Effort       ReasoningEffort  `json:"effort,omitempty"`
	BudgetTokens *int             `json:"budget_tokens,omitempty"`
	Summary      ReasoningSummary `json:"summary,omitempty"`
}

type OutputModality string

const (
	OutputModalityText  OutputModality = "text"
	OutputModalityImage OutputModality = "image"
	OutputModalityAudio OutputModality = "audio"
	OutputModalityVideo OutputModality = "video"
)

type OutputSpec struct {
	Modalities []OutputModality `json:"modalities"`
	Text       *TextOutputSpec  `json:"text,omitempty"`
	Image      *ImageOutputSpec `json:"image,omitempty"`
	Audio      *AudioOutputSpec `json:"audio,omitempty"`
	Video      *VideoOutputSpec `json:"video,omitempty"`
}

type TextFormat string

const (
	TextFormatText       TextFormat = "text"
	TextFormatJSONObject TextFormat = "json_object"
	TextFormatJSONSchema TextFormat = "json_schema"
)

type TextOutputSpec struct {
	Format TextFormat      `json:"format"`
	Name   string          `json:"name,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
	Strict bool            `json:"strict,omitempty"`
}

type ImageOutputSpec struct {
	MediaType  string `json:"media_type,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Quality    string `json:"quality,omitempty"`
	Background string `json:"background,omitempty"`
}

type AudioOutputSpec struct {
	Voice      string `json:"voice,omitempty"`
	MediaType  string `json:"media_type"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
}

type VideoOutputSpec struct {
	MediaType string `json:"media_type"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	FPS       int    `json:"fps,omitempty"`
}

type ItemType string

const (
	ItemTypeMessage             ItemType = "message"
	ItemTypeFunctionCall        ItemType = "function_call"
	ItemTypeFunctionResult      ItemType = "function_result"
	ItemTypeMCPListTools        ItemType = "mcp_list_tools"
	ItemTypeMCPApprovalRequest  ItemType = "mcp_approval_request"
	ItemTypeMCPApprovalResponse ItemType = "mcp_approval_response"
	ItemTypeMCPCall             ItemType = "mcp_call"
	ItemTypeHostedToolCall      ItemType = "hosted_tool_call"
	ItemTypeHostedToolResult    ItemType = "hosted_tool_result"
	ItemTypeComputerAction      ItemType = "computer_action"
	ItemTypeComputerResult      ItemType = "computer_result"
	ItemTypeCodeExecution       ItemType = "code_execution"
	ItemTypeCodeResult          ItemType = "code_result"
	ItemTypeProviderExtension   ItemType = "provider_extension"
)

type ItemStatus string

const (
	ItemStatusInProgress ItemStatus = "in_progress"
	ItemStatusCompleted  ItemStatus = "completed"
	ItemStatusIncomplete ItemStatus = "incomplete"
	ItemStatusFailed     ItemStatus = "failed"
)

type Item struct {
	ID                  string               `json:"id"`
	Type                ItemType             `json:"type"`
	Status              ItemStatus           `json:"status,omitempty"`
	Message             *Message             `json:"message,omitempty"`
	FunctionCall        *FunctionCall        `json:"function_call,omitempty"`
	FunctionResult      *FunctionResult      `json:"function_result,omitempty"`
	MCPListTools        *MCPListTools        `json:"mcp_list_tools,omitempty"`
	MCPApprovalRequest  *MCPApprovalRequest  `json:"mcp_approval_request,omitempty"`
	MCPApprovalResponse *MCPApprovalResponse `json:"mcp_approval_response,omitempty"`
	MCPCall             *MCPCall             `json:"mcp_call,omitempty"`
	HostedToolCall      *HostedToolCall      `json:"hosted_tool_call,omitempty"`
	HostedToolResult    *HostedToolResult    `json:"hosted_tool_result,omitempty"`
	ComputerAction      *ComputerAction      `json:"computer_action,omitempty"`
	ComputerResult      *ComputerResult      `json:"computer_result,omitempty"`
	CodeExecution       *CodeExecution       `json:"code_execution,omitempty"`
	CodeResult          *CodeResult          `json:"code_result,omitempty"`
	ProviderExtension   *ProviderExtension   `json:"provider_extension,omitempty"`
}

type Role string

const (
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type Message struct {
	Role    Role          `json:"role"`
	Content []ContentPart `json:"content"`
}

type ContentType string

const (
	ContentTypeInputText         ContentType = "input_text"
	ContentTypeOutputText        ContentType = "output_text"
	ContentTypeRefusal           ContentType = "refusal"
	ContentTypeInputImage        ContentType = "input_image"
	ContentTypeOutputImage       ContentType = "output_image"
	ContentTypeInputAudio        ContentType = "input_audio"
	ContentTypeOutputAudio       ContentType = "output_audio"
	ContentTypeInputVideo        ContentType = "input_video"
	ContentTypeOutputVideo       ContentType = "output_video"
	ContentTypeInputFile         ContentType = "input_file"
	ContentTypeReasoningSummary  ContentType = "reasoning_summary"
	ContentTypeCitation          ContentType = "citation"
	ContentTypeAnnotation        ContentType = "annotation"
	ContentTypeSafetyResult      ContentType = "safety_result"
	ContentTypeProviderExtension ContentType = "provider_extension"
)

type ContentPart struct {
	Type       ContentType        `json:"type"`
	Text       *string            `json:"text,omitempty"`
	Blob       *BlobRef           `json:"blob,omitempty"`
	Citation   *Citation          `json:"citation,omitempty"`
	Annotation *Annotation        `json:"annotation,omitempty"`
	Safety     *SafetyResult      `json:"safety_result,omitempty"`
	Extension  *ProviderExtension `json:"provider_extension,omitempty"`
}

// Citation names a source of the text in front of it. The indexes are the characters
// of the source that are cited, not those of the text.
type Citation struct {
	URI        string `json:"uri,omitempty"`
	Title      string `json:"title,omitempty"`
	StartIndex *int   `json:"start_index,omitempty"`
	EndIndex   *int   `json:"end_index,omitempty"`
	FileID     string `json:"file_id,omitempty"`
}

type Annotation struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

type SafetyResult struct {
	Category string   `json:"category"`
	Action   string   `json:"action"`
	Score    *float64 `json:"score,omitempty"`
	Detail   string   `json:"detail,omitempty"`
}

type BlobSource string

const (
	BlobSourceFile         BlobSource = "file"
	BlobSourceInline       BlobSource = "inline"
	BlobSourceURL          BlobSource = "url"
	BlobSourceProviderFile BlobSource = "provider_file"
)

type BlobRef struct {
	Source         BlobSource `json:"source"`
	FileID         string     `json:"file_id,omitempty"`
	Data           string     `json:"data,omitempty"`
	URL            string     `json:"url,omitempty"`
	Provider       string     `json:"provider,omitempty"`
	ProviderFileID string     `json:"provider_file_id,omitempty"`
	MediaType      string     `json:"media_type,omitempty"`
	Filename       string     `json:"filename,omitempty"`
	SizeBytes      *int64     `json:"size_bytes,omitempty"`
	SHA256         string     `json:"sha256,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

// FunctionCall is a call that a model asks for. Its arguments are null in an item that
// is not complete, that is, while they arrive or if the model was stopped before the
// end of them.
type FunctionCall struct {
	CallID    string          `json:"call_id"`
	Index     int             `json:"index"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	// ProviderState is an object that the provider needs to go on after the call, such
	// as the thought signature of a Gemini model. Callers send it back as it is. Only
	// the provider that issued it reads it.
	ProviderState json.RawMessage `json:"provider_state,omitempty"`
}

type FunctionResult struct {
	CallID  string        `json:"call_id"`
	Content []ContentPart `json:"content"`
	IsError bool          `json:"is_error,omitempty"`
}

type ToolDescriptor struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type MCPListTools struct {
	ServerLabel string           `json:"server_label"`
	Tools       []ToolDescriptor `json:"tools"`
}

type MCPApprovalRequest struct {
	ApprovalID  string          `json:"approval_id"`
	ServerLabel string          `json:"server_label"`
	ToolName    string          `json:"tool_name"`
	Arguments   json.RawMessage `json:"arguments"`
}

type MCPApprovalResponse struct {
	ApprovalID string `json:"approval_id"`
	Approved   bool   `json:"approved"`
	Reason     string `json:"reason,omitempty"`
}

type MCPCall struct {
	CallID      string          `json:"call_id"`
	ServerLabel string          `json:"server_label"`
	ToolName    string          `json:"tool_name"`
	Arguments   json.RawMessage `json:"arguments"`
	Output      []ContentPart   `json:"output,omitempty"`
	Error       *ProtocolError  `json:"error,omitempty"`
}

type HostedToolCall struct {
	CallID    string          `json:"call_id"`
	ToolName  string          `json:"tool_name"`
	Arguments json.RawMessage `json:"arguments"`
}

type HostedToolResult struct {
	CallID  string        `json:"call_id"`
	Content []ContentPart `json:"content"`
	IsError bool          `json:"is_error,omitempty"`
}

type ComputerAction struct {
	CallID string          `json:"call_id"`
	Action json.RawMessage `json:"action"`
}

type ComputerResult struct {
	CallID  string        `json:"call_id"`
	Content []ContentPart `json:"content"`
	IsError bool          `json:"is_error,omitempty"`
}

type CodeExecution struct {
	CallID   string `json:"call_id"`
	Language string `json:"language"`
	Code     string `json:"code"`
}

type CodeResult struct {
	CallID   string    `json:"call_id"`
	ExitCode *int      `json:"exit_code,omitempty"`
	Stdout   string    `json:"stdout,omitempty"`
	Stderr   string    `json:"stderr,omitempty"`
	Assets   []BlobRef `json:"assets,omitempty"`
}

type ProviderExtension struct {
	Provider  string          `json:"provider"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	Sensitive bool            `json:"sensitive,omitempty"`
}

type ToolType string

const (
	ToolTypeFunction ToolType = "function"
	ToolTypeMCP      ToolType = "mcp"
	ToolTypeProvider ToolType = "provider"
)

type Tool struct {
	Type     ToolType      `json:"type"`
	Function *FunctionTool `json:"function,omitempty"`
	MCP      *MCPTool      `json:"mcp,omitempty"`
	Provider *ProviderTool `json:"provider,omitempty"`
}

type FunctionTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
	Strict      bool            `json:"strict,omitempty"`
}

type MCPExecutionMode string

const (
	MCPExecutionGateway  MCPExecutionMode = "gateway"
	MCPExecutionProvider MCPExecutionMode = "provider"
)

type ApprovalPolicy string

const (
	ApprovalPolicyAlways  ApprovalPolicy = "always"
	ApprovalPolicyNever   ApprovalPolicy = "never"
	ApprovalPolicyPerTool ApprovalPolicy = "per_tool"
)

type MCPTool struct {
	ServerLabel  string           `json:"server_label"`
	ServerURL    string           `json:"server_url,omitempty"`
	BindingID    string           `json:"binding_id,omitempty"`
	AuthRef      string           `json:"auth_ref,omitempty"`
	AllowedTools []string         `json:"allowed_tools,omitempty"`
	DeniedTools  []string         `json:"denied_tools,omitempty"`
	Approval     ApprovalPolicy   `json:"approval"`
	Execution    MCPExecutionMode `json:"execution"`
}

type ProviderTool struct {
	Provider string          `json:"provider"`
	Name     string          `json:"name"`
	Config   json.RawMessage `json:"config,omitempty"`
}

type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceNone     ToolChoiceMode = "none"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceNamed    ToolChoiceMode = "named"
)

type ToolChoice struct {
	Mode ToolChoiceMode `json:"mode"`
	Type ToolType       `json:"type,omitempty"`
	Name string         `json:"name,omitempty"`
}

type Continuation struct {
	Token         string     `json:"token"`
	Provider      string     `json:"provider"`
	ResolvedModel string     `json:"resolved_model"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	RequiredFor   []string   `json:"required_for,omitempty"`
}

type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
}

type ProtocolError struct {
	Code              string          `json:"code"`
	Message           string          `json:"message"`
	Path              string          `json:"path,omitempty"`
	Retryable         bool            `json:"retryable,omitempty"`
	Provider          string          `json:"provider,omitempty"`
	ProviderRequestID string          `json:"provider_request_id,omitempty"`
	Details           json.RawMessage `json:"details,omitempty"`
}
