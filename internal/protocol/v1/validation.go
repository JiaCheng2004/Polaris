package v1

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"mime"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

const (
	maxMetadataEntries  = 64
	maxMetadataValueLen = 1024
)

var (
	namePattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,255}$`)
	toolNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	extensionPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	decimalPattern   = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	currencyPattern  = regexp.MustCompile(`^[A-Z]{3}$`)
)

type ValidationIssue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ValidationError struct {
	Issues []ValidationIssue `json:"issues"`
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return "validation failed"
	}
	parts := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		parts = append(parts, issue.Path+": "+issue.Message)
	}
	return strings.Join(parts, "; ")
}

// MaxIssues is how many problems of a value are listed at most. Nobody reads more, and a
// request of a few megabytes can have millions.
const MaxIssues = 100

type validator struct {
	issues []ValidationIssue
}

func (v *validator) add(path, code, message string) {
	if !v.full() {
		v.issues = append(v.issues, ValidationIssue{Path: path, Code: code, Message: message})
	}
}

func (v *validator) full() bool { return len(v.issues) >= MaxIssues }

func (v *validator) err() error {
	if len(v.issues) == 0 {
		return nil
	}
	return &ValidationError{Issues: v.issues}
}

// each visits the elements of a list with their paths, as long as there is room for more
// issues.
func each[T any](v *validator, path string, list []T) iter.Seq2[string, *T] {
	return func(yield func(string, *T) bool) {
		for index := range list {
			if v.full() || !yield(fmt.Sprintf("%s[%d]", path, index), &list[index]) {
				return
			}
		}
	}
}

// distinct returns a function that reports a value that it was given before.
func (v *validator) distinct(message string) func(path, value string) {
	seen := map[string]bool{}
	return func(path, value string) {
		if value != "" && seen[value] {
			v.add(path, "duplicate", message)
		}
		seen[value] = true
	}
}

func (r InteractionRequest) Validate() error {
	v := &validator{}
	r.validate(v, "request")
	return v.err()
}

func (r InteractionRequest) validate(v *validator, path string) {
	if r.ProtocolVersion != Version {
		v.add(path+".protocol_version", "invalid_version", "must equal "+Version)
	}
	if strings.TrimSpace(r.Model) == "" {
		v.add(path+".model", "required", "must not be empty")
	}
	if len(r.Input) == 0 && r.Continuation == nil {
		v.add(path+".input", "required", "input or continuation is required")
	}
	for partPath, part := range each(v, path+".instructions", r.Instructions) {
		part.validate(v, partPath)
		if part.Type != ContentTypeInputText {
			v.add(partPath+".type", "unsupported_instruction_part", "instructions only accept input_text")
		}
	}
	itemID := v.distinct("item id must be unique")
	for itemPath, item := range each(v, path+".input", r.Input) {
		item.validate(v, itemPath, false)
		itemID(itemPath+".id", item.ID)
	}
	toolName, toolTypes := v.distinct("tool name must be unique"), map[string]ToolType{}
	for toolPath, tool := range each(v, path+".tools", r.Tools) {
		tool.validate(v, toolPath)
		toolName(toolPath, tool.name())
		toolTypes[tool.name()] = tool.Type
	}
	if r.ToolChoice != nil {
		r.ToolChoice.validate(v, path+".tool_choice")
		if len(r.Tools) == 0 && r.ToolChoice.Mode != ToolChoiceNone {
			v.add(path+".tool_choice", "tool_missing", "tool choice requires at least one tool")
		}
		if r.ToolChoice.Mode == ToolChoiceNamed {
			kind, exists := toolTypes[r.ToolChoice.Name]
			if !exists {
				v.add(path+".tool_choice.name", "unknown_tool", "named tool is not present in tools")
			} else if kind != r.ToolChoice.Type {
				v.add(path+".tool_choice.type", "tool_type_mismatch", "named tool has a different type")
			}
		}
	}
	r.Output.validate(v, path+".output")
	r.Generation.validate(v, path+".generation")
	if r.Reasoning != nil {
		r.Reasoning.validate(v, path+".reasoning")
	}
	if r.Continuation != nil {
		r.Continuation.validate(v, path+".continuation")
	}
	r.Execution.validate(v, path+".execution")
	validateMetadata(v, path+".metadata", r.Metadata)
	validateExtensions(v, path+".extensions", r.Extensions)
}

func (r InteractionResponse) Validate() error {
	v := &validator{}
	r.validate(v, "response")
	return v.err()
}

func (r InteractionResponse) validate(v *validator, path string) {
	if r.ProtocolVersion != Version {
		v.add(path+".protocol_version", "invalid_version", "must equal "+Version)
	}
	requireName(v, path+".id", r.ID)
	if !validInteractionStatus(r.Status) {
		v.add(path+".status", "invalid_enum", "unknown interaction status")
	}
	if r.CreatedAt.IsZero() {
		v.add(path+".created_at", "required", "must not be zero")
	}
	if strings.TrimSpace(r.RequestedModel) == "" {
		v.add(path+".requested_model", "required", "must not be empty")
	}
	requireName(v, path+".resolved_provider", r.ResolvedProvider)
	if strings.TrimSpace(r.ResolvedModel) == "" {
		v.add(path+".resolved_model", "required", "must not be empty")
	}
	itemID := v.distinct("item id must be unique")
	for itemPath, item := range each(v, path+".output", r.Output) {
		item.validate(v, itemPath, item.Status == ItemStatusIncomplete)
		itemID(itemPath+".id", item.ID)
	}
	if r.Status == InteractionStatusCompleted && len(r.Output) == 0 {
		v.add(path+".output", "required", "completed interaction must contain output")
	}
	if r.Status == InteractionStatusRequiresAction {
		hasAction := false
		for _, item := range r.Output {
			if item.Type == ItemTypeFunctionCall || item.Type == ItemTypeMCPApprovalRequest || item.Type == ItemTypeHostedToolCall {
				hasAction = true
				break
			}
		}
		if !hasAction {
			v.add(path+".output", "action_missing", "requires_action status requires an actionable output item")
		}
	}
	if r.Status == InteractionStatusFailed && r.Error == nil {
		v.add(path+".error", "required", "failed interaction requires an error")
	}
	if r.Status != InteractionStatusFailed && r.Error != nil {
		v.add(path+".error", "forbidden", "error is only valid for failed interactions")
	}
	if r.Error != nil {
		r.Error.validate(v, path+".error")
	}
	if r.Status == InteractionStatusIncomplete && r.Incomplete == nil {
		v.add(path+".incomplete_details", "required", "incomplete interaction requires details")
	}
	if r.Status != InteractionStatusIncomplete && r.Incomplete != nil {
		v.add(path+".incomplete_details", "forbidden", "details are only valid for incomplete interactions")
	}
	if r.Incomplete != nil && strings.TrimSpace(r.Incomplete.Reason) == "" {
		v.add(path+".incomplete_details.reason", "required", "must not be empty")
	}
	if r.Continuation != nil {
		r.Continuation.validate(v, path+".continuation")
	}
	r.Usage.validate(v, path+".usage")
	if r.Cost != nil {
		r.Cost.validate(v, path+".cost")
	}
	validateUniqueStrings(v, path+".capabilities_used", r.CapabilitiesUsed)
	for warningPath, warning := range each(v, path+".warnings", r.Warnings) {
		warning.validate(v, warningPath)
	}
	for extensionPath, extension := range each(v, path+".extensions", r.Extensions) {
		extension.validate(v, extensionPath)
	}
	validateExtensions(v, path+".transport_extensions", r.TransportExtensions)
}

func (p ExecutionPolicy) validate(v *validator, path string) {
	p.Loss.validate(v, path+".loss")
}

func (p LossPolicy) Validate() error {
	v := &validator{}
	p.validate(v, "loss_policy")
	return v.err()
}

func (p LossPolicy) validate(v *validator, path string) {
	if p.Mode != "" && p.Mode != LossPolicyError && p.Mode != LossPolicyAllowListed {
		v.add(path+".mode", "invalid_enum", "must be error or allow_listed")
	}
	validateUniqueStrings(v, path+".accepted_codes", p.AcceptedCodes)
	if p.Mode != LossPolicyAllowListed && len(p.AcceptedCodes) > 0 {
		v.add(path+".accepted_codes", "forbidden", "accepted codes require allow_listed mode")
	}
	if p.Mode == LossPolicyAllowListed && len(p.AcceptedCodes) == 0 {
		v.add(path+".accepted_codes", "required", "allow_listed mode requires accepted codes")
	}
}

func (o GenerationOptions) validate(v *validator, path string) {
	if o.Temperature != nil && (*o.Temperature < 0 || *o.Temperature > 2) {
		v.add(path+".temperature", "out_of_range", "must be between 0 and 2")
	}
	if o.TopP != nil && (*o.TopP < 0 || *o.TopP > 1) {
		v.add(path+".top_p", "out_of_range", "must be between 0 and 1")
	}
	if o.MaxOutputTokens != nil && *o.MaxOutputTokens <= 0 {
		v.add(path+".max_output_tokens", "out_of_range", "must be positive")
	}
	if o.PresencePenalty != nil && (*o.PresencePenalty < -2 || *o.PresencePenalty > 2) {
		v.add(path+".presence_penalty", "out_of_range", "must be between -2 and 2")
	}
	if o.FrequencyPenalty != nil && (*o.FrequencyPenalty < -2 || *o.FrequencyPenalty > 2) {
		v.add(path+".frequency_penalty", "out_of_range", "must be between -2 and 2")
	}
	distinct := v.distinct("must be unique")
	for stopPath, stop := range each(v, path+".stop", o.Stop) {
		if *stop == "" { // A line break is a sensible value.
			v.add(stopPath, "required", "must not be empty")
		}
		distinct(stopPath, *stop)
	}
}

func (o ReasoningOptions) validate(v *validator, path string) {
	if o.Mode != ReasoningModeDisabled && o.Mode != ReasoningModeEnabled && o.Mode != ReasoningModeAuto {
		v.add(path+".mode", "invalid_enum", "unknown reasoning mode")
	}
	if o.Effort != "" && !validReasoningEffort(o.Effort) {
		v.add(path+".effort", "invalid_enum", "unknown reasoning effort")
	}
	if o.BudgetTokens != nil && *o.BudgetTokens <= 0 {
		v.add(path+".budget_tokens", "out_of_range", "must be positive")
	}
	if o.Summary != "" && !validReasoningSummary(o.Summary) {
		v.add(path+".summary", "invalid_enum", "unknown reasoning summary mode")
	}
	if o.Mode == ReasoningModeDisabled && (o.Effort != "" || o.BudgetTokens != nil || (o.Summary != "" && o.Summary != ReasoningSummaryNone)) {
		v.add(path, "conflict", "disabled reasoning cannot set effort, budget, or summary")
	}
}

func (o OutputSpec) validate(v *validator, path string) {
	if len(o.Modalities) == 0 {
		v.add(path+".modalities", "required", "must contain at least one modality")
	}
	distinct := v.distinct("output modality must be unique")
	for modalityPath, modality := range each(v, path+".modalities", o.Modalities) {
		if !validOutputModality(*modality) {
			v.add(modalityPath, "invalid_enum", "unknown output modality")
		}
		distinct(modalityPath, string(*modality))
	}
	validateOutputPointer := func(modality OutputModality, present bool, field string) {
		if present && !slices.Contains(o.Modalities, modality) {
			v.add(path+"."+field, "unexpected", "output details require the matching modality")
		}
	}
	validateOutputPointer(OutputModalityText, o.Text != nil, "text")
	validateOutputPointer(OutputModalityImage, o.Image != nil, "image")
	validateOutputPointer(OutputModalityAudio, o.Audio != nil, "audio")
	validateOutputPointer(OutputModalityVideo, o.Video != nil, "video")
	if o.Text != nil {
		o.Text.validate(v, path+".text")
	}
	if o.Image != nil {
		o.Image.validate(v, path+".image")
	}
	if o.Audio == nil && slices.Contains(o.Modalities, OutputModalityAudio) {
		v.add(path+".audio", "required", "audio output requires format details")
	}
	if o.Audio != nil {
		o.Audio.validate(v, path+".audio")
	}
	if o.Video == nil && slices.Contains(o.Modalities, OutputModalityVideo) {
		v.add(path+".video", "required", "video output requires format details")
	}
	if o.Video != nil {
		o.Video.validate(v, path+".video")
	}
}

func (o TextOutputSpec) validate(v *validator, path string) {
	if o.Format != TextFormatText && o.Format != TextFormatJSONObject && o.Format != TextFormatJSONSchema {
		v.add(path+".format", "invalid_enum", "unknown text output format")
	}
	if o.Format == TextFormatJSONSchema {
		if strings.TrimSpace(o.Name) == "" {
			v.add(path+".name", "required", "json_schema output requires a name")
		}
		validateJSONObject(v, path+".schema", o.Schema)
	} else if len(o.Schema) > 0 || o.Name != "" || o.Strict {
		v.add(path, "conflict", "schema fields require json_schema format")
	}
}

func (o ImageOutputSpec) validate(v *validator, path string) {
	if (o.Width == 0) != (o.Height == 0) {
		v.add(path, "conflict", "width and height must be set together")
	}
	if o.Width < 0 || o.Height < 0 {
		v.add(path, "out_of_range", "width and height cannot be negative")
	}
	if o.MediaType != "" {
		validateMediaType(v, path+".media_type", o.MediaType, "image/")
	}
}

func (o AudioOutputSpec) validate(v *validator, path string) {
	validateMediaType(v, path+".media_type", o.MediaType, "audio/")
	if o.SampleRate < 0 || o.Channels < 0 {
		v.add(path, "out_of_range", "sample rate and channels cannot be negative")
	}
}

func (o VideoOutputSpec) validate(v *validator, path string) {
	validateMediaType(v, path+".media_type", o.MediaType, "video/")
	if (o.Width == 0) != (o.Height == 0) {
		v.add(path, "conflict", "width and height must be set together")
	}
	if o.Width < 0 || o.Height < 0 || o.FPS < 0 {
		v.add(path, "out_of_range", "dimensions and fps cannot be negative")
	}
}

func (i Item) Validate() error {
	v := &validator{}
	i.validate(v, "item", false)
	return v.err()
}

func (i Item) validate(v *validator, path string, partial bool) {
	requireName(v, path+".id", i.ID)
	if !validItemType(i.Type) {
		v.add(path+".type", "invalid_enum", "unknown item type")
	}
	if i.Status != "" && !validItemStatus(i.Status) {
		v.add(path+".status", "invalid_enum", "unknown item status")
	}
	payloadCount := countNonNil(
		i.Message, i.FunctionCall, i.FunctionResult, i.MCPListTools,
		i.MCPApprovalRequest, i.MCPApprovalResponse, i.MCPCall,
		i.HostedToolCall, i.HostedToolResult, i.ComputerAction,
		i.ComputerResult, i.CodeExecution, i.CodeResult, i.ProviderExtension,
	)
	if payloadCount != 1 {
		v.add(path, "one_of", "exactly one item payload is required")
	}
	expected := map[ItemType]any{
		ItemTypeMessage: i.Message, ItemTypeFunctionCall: i.FunctionCall,
		ItemTypeFunctionResult: i.FunctionResult, ItemTypeMCPListTools: i.MCPListTools,
		ItemTypeMCPApprovalRequest: i.MCPApprovalRequest, ItemTypeMCPApprovalResponse: i.MCPApprovalResponse,
		ItemTypeMCPCall: i.MCPCall, ItemTypeHostedToolCall: i.HostedToolCall,
		ItemTypeHostedToolResult: i.HostedToolResult, ItemTypeComputerAction: i.ComputerAction,
		ItemTypeComputerResult: i.ComputerResult, ItemTypeCodeExecution: i.CodeExecution,
		ItemTypeCodeResult: i.CodeResult, ItemTypeProviderExtension: i.ProviderExtension,
	}
	if payload, exists := expected[i.Type]; exists && isNil(payload) {
		v.add(path, "type_mismatch", "item type does not match its payload")
	}
	if i.Message != nil {
		i.Message.validate(v, path+".message", partial)
	}
	if i.FunctionCall != nil {
		i.FunctionCall.validate(v, path+".function_call", partial)
	}
	if i.FunctionResult != nil {
		i.FunctionResult.validate(v, path+".function_result")
	}
	if i.MCPListTools != nil {
		i.MCPListTools.validate(v, path+".mcp_list_tools")
	}
	if i.MCPApprovalRequest != nil {
		i.MCPApprovalRequest.validate(v, path+".mcp_approval_request", partial)
	}
	if i.MCPApprovalResponse != nil {
		i.MCPApprovalResponse.validate(v, path+".mcp_approval_response")
	}
	if i.MCPCall != nil {
		i.MCPCall.validate(v, path+".mcp_call", partial)
	}
	if i.HostedToolCall != nil {
		i.HostedToolCall.validate(v, path+".hosted_tool_call", partial)
	}
	if i.HostedToolResult != nil {
		i.HostedToolResult.validate(v, path+".hosted_tool_result")
	}
	if i.ComputerAction != nil {
		i.ComputerAction.validate(v, path+".computer_action", partial)
	}
	if i.ComputerResult != nil {
		i.ComputerResult.validate(v, path+".computer_result")
	}
	if i.CodeExecution != nil {
		i.CodeExecution.validate(v, path+".code_execution")
	}
	if i.CodeResult != nil {
		i.CodeResult.validate(v, path+".code_result")
	}
	if i.ProviderExtension != nil {
		i.ProviderExtension.validate(v, path+".provider_extension")
	}
}

func (m Message) validate(v *validator, path string, partial bool) {
	if m.Role != RoleSystem && m.Role != RoleDeveloper && m.Role != RoleUser && m.Role != RoleAssistant {
		v.add(path+".role", "invalid_enum", "unknown message role")
	}
	if m.Content == nil {
		v.add(path+".content", "required", "content array is required")
	} else if len(m.Content) == 0 && !partial {
		v.add(path+".content", "required", "message content must not be empty")
	}
	for partPath, part := range each(v, path+".content", m.Content) {
		part.validate(v, partPath)
		if !partAllowedForRole(part.Type, m.Role) {
			v.add(partPath+".type", "role_mismatch", "content type is not valid for the message role")
		}
	}
}

func (p ContentPart) Validate() error {
	v := &validator{}
	p.validate(v, "content_part")
	return v.err()
}

func (p ContentPart) validate(v *validator, path string) {
	if !validContentType(p.Type) {
		v.add(path+".type", "invalid_enum", "unknown content type")
	}
	payloadCount := countNonNil(p.Text, p.Blob, p.Citation, p.Annotation, p.Safety, p.Extension)
	if payloadCount != 1 {
		v.add(path, "one_of", "exactly one content payload is required")
	}
	switch p.Type {
	case ContentTypeInputText, ContentTypeOutputText, ContentTypeRefusal, ContentTypeReasoningSummary:
		switch {
		case p.Text == nil:
			v.add(path+".text", "required", "text payload is required")
		case !utf8.ValidString(*p.Text):
			v.add(path+".text", "invalid_utf8", "text must contain valid UTF-8")
		case p.Type == ContentTypeInputText && *p.Text == "":
			v.add(path+".text", "required", "input text must not be empty")
		}
	case ContentTypeInputImage, ContentTypeOutputImage,
		ContentTypeInputAudio, ContentTypeOutputAudio,
		ContentTypeInputVideo, ContentTypeOutputVideo, ContentTypeInputFile:
		if p.Blob == nil {
			v.add(path+".blob", "required", "blob payload is required")
		}
	case ContentTypeCitation:
		if p.Citation == nil {
			v.add(path+".citation", "required", "citation payload is required")
		}
	case ContentTypeAnnotation:
		if p.Annotation == nil {
			v.add(path+".annotation", "required", "annotation payload is required")
		}
	case ContentTypeSafetyResult:
		if p.Safety == nil {
			v.add(path+".safety_result", "required", "safety payload is required")
		}
	case ContentTypeProviderExtension:
		if p.Extension == nil {
			v.add(path+".provider_extension", "required", "provider extension payload is required")
		}
	}
	if p.Blob != nil {
		p.Blob.validate(v, path+".blob")
	}
	if p.Citation != nil {
		p.Citation.validate(v, path+".citation")
	}
	if p.Annotation != nil {
		p.Annotation.validate(v, path+".annotation")
	}
	if p.Safety != nil {
		p.Safety.validate(v, path+".safety_result")
	}
	if p.Extension != nil {
		p.Extension.validate(v, path+".provider_extension")
	}
}

func (c Citation) validate(v *validator, path string) {
	if c.URI == "" && c.FileID == "" {
		v.add(path, "required", "uri or file_id is required")
	}
	if c.URI != "" {
		parsed, err := url.Parse(c.URI)
		if err != nil || !parsed.IsAbs() {
			v.add(path+".uri", "invalid_uri", "must be an absolute URI")
		}
	}
	if c.StartIndex != nil && *c.StartIndex < 0 {
		v.add(path+".start_index", "out_of_range", "cannot be negative")
	}
	if c.EndIndex != nil && *c.EndIndex < 0 {
		v.add(path+".end_index", "out_of_range", "cannot be negative")
	}
	if c.StartIndex != nil && c.EndIndex != nil && *c.EndIndex < *c.StartIndex {
		v.add(path, "invalid_range", "end index cannot precede start index")
	}
}

func (a Annotation) validate(v *validator, path string) {
	requireName(v, path+".kind", a.Kind)
	validateJSON(v, path+".data", a.Data)
}

func (s SafetyResult) validate(v *validator, path string) {
	requireName(v, path+".category", s.Category)
	requireName(v, path+".action", s.Action)
	if s.Score != nil && (*s.Score < 0 || *s.Score > 1) {
		v.add(path+".score", "out_of_range", "must be between 0 and 1")
	}
}

func (b BlobRef) Validate() error {
	v := &validator{}
	b.validate(v, "blob")
	return v.err()
}

func (b BlobRef) validate(v *validator, path string) {
	if b.Source != BlobSourceFile && b.Source != BlobSourceInline && b.Source != BlobSourceURL && b.Source != BlobSourceProviderFile {
		v.add(path+".source", "invalid_enum", "unknown blob source")
	}
	if b.SizeBytes != nil && *b.SizeBytes < 0 {
		v.add(path+".size_bytes", "out_of_range", "cannot be negative")
	}
	if b.SHA256 != "" {
		decoded, err := hex.DecodeString(b.SHA256)
		if err != nil || len(decoded) != 32 || b.SHA256 != strings.ToLower(b.SHA256) {
			v.add(path+".sha256", "invalid_sha256", "must be 64 lowercase hexadecimal characters")
		}
	}
	if b.MediaType != "" {
		validateMediaType(v, path+".media_type", b.MediaType, "")
	}
	switch b.Source {
	case BlobSourceFile:
		requireName(v, path+".file_id", b.FileID)
		if b.Data != "" || b.URL != "" || b.Provider != "" || b.ProviderFileID != "" {
			v.add(path, "one_of", "file source cannot contain another source payload")
		}
	case BlobSourceInline:
		if b.Data == "" {
			v.add(path+".data", "required", "inline source requires base64 data")
		} else if decoded, err := base64.StdEncoding.DecodeString(b.Data); err != nil {
			v.add(path+".data", "invalid_base64", "must use standard base64 encoding")
		} else {
			if b.SizeBytes != nil && int64(len(decoded)) != *b.SizeBytes {
				v.add(path+".size_bytes", "size_mismatch", "does not match decoded data length")
			}
			if digest := sha256.Sum256(decoded); b.SHA256 != "" && hex.EncodeToString(digest[:]) != strings.ToLower(b.SHA256) {
				v.add(path+".sha256", "digest_mismatch", "does not match the decoded data")
			}
		}
		if b.MediaType == "" {
			v.add(path+".media_type", "required", "inline source requires media type")
		}
		if b.FileID != "" || b.URL != "" || b.Provider != "" || b.ProviderFileID != "" {
			v.add(path, "one_of", "inline source cannot contain another source payload")
		}
	case BlobSourceURL:
		parsed, err := url.Parse(b.URL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			v.add(path+".url", "invalid_url", "must be an absolute HTTPS URL")
		}
		if b.FileID != "" || b.Data != "" || b.Provider != "" || b.ProviderFileID != "" {
			v.add(path, "one_of", "url source cannot contain another source payload")
		}
	case BlobSourceProviderFile:
		requireName(v, path+".provider", b.Provider)
		if strings.TrimSpace(b.ProviderFileID) == "" {
			v.add(path+".provider_file_id", "required", "provider file source requires provider file id")
		}
		if b.FileID != "" || b.Data != "" || b.URL != "" {
			v.add(path, "one_of", "provider file source cannot contain another source payload")
		}
	}
}

func (c Continuation) Validate() error {
	v := &validator{}
	c.validate(v, "continuation")
	return v.err()
}

func (c Continuation) validate(v *validator, path string) {
	if strings.TrimSpace(c.Token) == "" {
		v.add(path+".token", "required", "must not be empty")
	}
	requireName(v, path+".provider", c.Provider)
	if strings.TrimSpace(c.ResolvedModel) == "" {
		v.add(path+".resolved_model", "required", "must not be empty")
	}
	validateUniqueStrings(v, path+".required_for", c.RequiredFor)
}

func (w Warning) validate(v *validator, path string) {
	requireName(v, path+".code", w.Code)
	if strings.TrimSpace(w.Message) == "" {
		v.add(path+".message", "required", "must not be empty")
	}
}

func (e ProtocolError) validate(v *validator, path string) {
	requireName(v, path+".code", e.Code)
	if strings.TrimSpace(e.Message) == "" {
		v.add(path+".message", "required", "must not be empty")
	}
	if len(e.Details) > 0 {
		validateJSON(v, path+".details", e.Details)
	}
}

func (e ProviderExtension) validate(v *validator, path string) {
	requireName(v, path+".provider", e.Provider)
	requireName(v, path+".kind", e.Kind)
	validateJSON(v, path+".data", e.Data)
}

func validateMetadata(v *validator, path string, metadata map[string]string) {
	if len(metadata) > maxMetadataEntries {
		v.add(path, "too_many", fmt.Sprintf("must contain at most %d entries", maxMetadataEntries))
	}
	for _, key := range slices.Sorted(maps.Keys(metadata)) {
		value := metadata[key]
		if !extensionPattern.MatchString(key) {
			v.add(path+"."+key, "invalid_key", "metadata key has an invalid format")
		}
		if len(value) > maxMetadataValueLen {
			v.add(path+"."+key, "too_long", fmt.Sprintf("metadata value must be at most %d bytes", maxMetadataValueLen))
		}
	}
}

func validateExtensions(v *validator, path string, extensions map[string]json.RawMessage) {
	for _, namespace := range slices.Sorted(maps.Keys(extensions)) {
		data := extensions[namespace]
		if !extensionPattern.MatchString(namespace) {
			v.add(path+"."+namespace, "invalid_namespace", "extension namespace has an invalid format")
		}
		validateJSON(v, path+"."+namespace, data)
	}
}

func validateMediaType(v *validator, path, value, prefix string) {
	if strings.TrimSpace(value) == "" {
		v.add(path, "required", "media type is required")
		return
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil || (prefix != "" && !strings.HasPrefix(mediaType, prefix)) {
		v.add(path, "invalid_media_type", "media type is invalid")
	}
}

func validateJSON(v *validator, path string, data json.RawMessage) {
	var defect *jsonstrict.Error
	if !errors.As(jsonstrict.Check(data), &defect) {
		return
	}
	if defect.Problem == jsonstrict.Repeated {
		v.add(path, "duplicate_json_key", defect.Error())
	} else {
		v.add(path, "invalid_json", "must contain one valid JSON value")
	}
}

func validateJSONObject(v *validator, path string, data json.RawMessage) {
	validateJSON(v, path, data)
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] != '{' {
		v.add(path, "invalid_json_object", "must contain a JSON object")
	}
}

func validateUniqueStrings(v *validator, path string, values []string) {
	distinct := v.distinct("must be unique")
	for itemPath, value := range each(v, path, values) {
		if strings.TrimSpace(*value) == "" {
			v.add(itemPath, "required", "must not be empty")
		}
		distinct(itemPath, *value)
	}
}

func requireName(v *validator, path, value string) {
	if !namePattern.MatchString(value) {
		v.add(path, "invalid_identifier", "must be a non-empty protocol identifier")
	}
}

func requireToolName(v *validator, path, value string) {
	if !toolNamePattern.MatchString(value) {
		v.add(path, "invalid_identifier", "must be a valid tool identifier")
	}
}

func countNonNil(values ...any) int {
	count := 0
	for _, value := range values {
		if !isNil(value) {
			count++
		}
	}
	return count
}

func isNil(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}

func validInteractionStatus(status InteractionStatus) bool {
	switch status {
	case InteractionStatusCreated, InteractionStatusQueued, InteractionStatusInProgress,
		InteractionStatusRequiresAction, InteractionStatusCompleted, InteractionStatusIncomplete,
		InteractionStatusFailed, InteractionStatusCancelled:
		return true
	default:
		return false
	}
}

func validItemStatus(status ItemStatus) bool {
	switch status {
	case ItemStatusInProgress, ItemStatusCompleted, ItemStatusIncomplete, ItemStatusFailed:
		return true
	default:
		return false
	}
}

func validItemType(kind ItemType) bool {
	switch kind {
	case ItemTypeMessage, ItemTypeFunctionCall, ItemTypeFunctionResult, ItemTypeMCPListTools,
		ItemTypeMCPApprovalRequest, ItemTypeMCPApprovalResponse, ItemTypeMCPCall,
		ItemTypeHostedToolCall, ItemTypeHostedToolResult, ItemTypeComputerAction,
		ItemTypeComputerResult, ItemTypeCodeExecution, ItemTypeCodeResult, ItemTypeProviderExtension:
		return true
	default:
		return false
	}
}

func validContentType(kind ContentType) bool {
	switch kind {
	case ContentTypeInputText, ContentTypeOutputText, ContentTypeRefusal,
		ContentTypeInputImage, ContentTypeOutputImage, ContentTypeInputAudio,
		ContentTypeOutputAudio, ContentTypeInputVideo, ContentTypeOutputVideo,
		ContentTypeInputFile, ContentTypeReasoningSummary, ContentTypeCitation,
		ContentTypeAnnotation, ContentTypeSafetyResult, ContentTypeProviderExtension:
		return true
	default:
		return false
	}
}

func validOutputModality(modality OutputModality) bool {
	switch modality {
	case OutputModalityText, OutputModalityImage, OutputModalityAudio, OutputModalityVideo:
		return true
	default:
		return false
	}
}

func validReasoningEffort(effort ReasoningEffort) bool {
	switch effort {
	case ReasoningEffortMinimal, ReasoningEffortLow, ReasoningEffortMedium,
		ReasoningEffortHigh, ReasoningEffortXHigh, ReasoningEffortMax, ReasoningEffortAuto:
		return true
	default:
		return false
	}
}

func validReasoningSummary(summary ReasoningSummary) bool {
	switch summary {
	case ReasoningSummaryNone, ReasoningSummaryAuto, ReasoningSummaryConcise, ReasoningSummaryDetailed:
		return true
	default:
		return false
	}
}

func partAllowedForRole(kind ContentType, role Role) bool {
	switch role {
	case RoleUser:
		return kind == ContentTypeInputText || kind == ContentTypeInputImage ||
			kind == ContentTypeInputAudio || kind == ContentTypeInputVideo ||
			kind == ContentTypeInputFile || kind == ContentTypeProviderExtension
	case RoleSystem, RoleDeveloper:
		return kind == ContentTypeInputText || kind == ContentTypeInputFile || kind == ContentTypeProviderExtension
	case RoleAssistant:
		return kind == ContentTypeOutputText || kind == ContentTypeOutputImage ||
			kind == ContentTypeOutputAudio || kind == ContentTypeOutputVideo ||
			kind == ContentTypeRefusal || kind == ContentTypeReasoningSummary ||
			kind == ContentTypeCitation || kind == ContentTypeAnnotation ||
			kind == ContentTypeSafetyResult || kind == ContentTypeProviderExtension
	default:
		return false
	}
}
