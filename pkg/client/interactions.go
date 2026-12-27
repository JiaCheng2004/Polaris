package client

import (
	"context"
	"fmt"
	"net/http"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

// CanonicalProtocolVersion is the interaction wire protocol emitted by this
// client version.
const CanonicalProtocolVersion = protocolv1.Version

// Canonical interaction wire types are aliases so SDK users construct exactly
// the same discriminated unions that the gateway validates. The compatibility
// endpoints have types of their own.

// InteractionRequest is the canonical request accepted by /v1/interactions.
type InteractionRequest = protocolv1.InteractionRequest

// InteractionResponse is the canonical unary response and reduced stream state.
type InteractionResponse = protocolv1.InteractionResponse

// InteractionStatus identifies an interaction lifecycle state.
type InteractionStatus = protocolv1.InteractionStatus

// InteractionState carries the authoritative lifecycle state in an event.
type InteractionState = protocolv1.InteractionState

// IncompleteDetails explains why an interaction ended without completing.
type IncompleteDetails = protocolv1.IncompleteDetails

// ExecutionPolicy controls provider selection and execution behavior.
type ExecutionPolicy = protocolv1.ExecutionPolicy

// GenerationOptions controls model generation behavior.
type GenerationOptions = protocolv1.GenerationOptions

// ReasoningMode controls whether reasoning is requested.
type ReasoningMode = protocolv1.ReasoningMode

// ReasoningEffort selects the requested reasoning effort.
type ReasoningEffort = protocolv1.ReasoningEffort

// ReasoningSummary selects the requested reasoning-summary detail.
type ReasoningSummary = protocolv1.ReasoningSummary

// ReasoningOptions groups canonical reasoning controls.
type ReasoningOptions = protocolv1.ReasoningOptions

// OutputModality identifies a requested output medium.
type OutputModality = protocolv1.OutputModality

// OutputSpec describes the requested output modalities and formats.
type OutputSpec = protocolv1.OutputSpec

// TextFormat identifies the requested text representation.
type TextFormat = protocolv1.TextFormat

// TextOutputSpec describes canonical text output.
type TextOutputSpec = protocolv1.TextOutputSpec

// ImageOutputSpec describes canonical image output.
type ImageOutputSpec = protocolv1.ImageOutputSpec

// AudioOutputSpec describes canonical audio output.
type AudioOutputSpec = protocolv1.AudioOutputSpec

// VideoOutputSpec describes canonical video output.
type VideoOutputSpec = protocolv1.VideoOutputSpec

// InteractionItem is one discriminated canonical input or output item.
type InteractionItem = protocolv1.Item

// InteractionItemType identifies an interaction item variant.
type InteractionItemType = protocolv1.ItemType

// InteractionItemStatus identifies an interaction item's lifecycle state.
type InteractionItemStatus = protocolv1.ItemStatus

// InteractionMessage carries role-scoped multimodal message content.
type InteractionMessage = protocolv1.Message

// InteractionRole identifies a message author's canonical role.
type InteractionRole = protocolv1.Role

// InteractionContentPart is one discriminated multimodal content part.
type InteractionContentPart = protocolv1.ContentPart

// InteractionContentType identifies a content-part variant.
type InteractionContentType = protocolv1.ContentType

// InteractionCitation identifies a source cited by generated content.
type InteractionCitation = protocolv1.Citation

// InteractionAnnotation carries structured output metadata.
type InteractionAnnotation = protocolv1.Annotation

// SafetyResult carries a structured safety-classification result.
type SafetyResult = protocolv1.SafetyResult

// BlobRef identifies inline, uploaded, remote, or provider-managed bytes.
type BlobRef = protocolv1.BlobRef

// BlobSource identifies how a referenced blob is materialized.
type BlobSource = protocolv1.BlobSource

// FunctionCall describes a model-requested function invocation.
type FunctionCall = protocolv1.FunctionCall

// FunctionResult carries the result of a function invocation.
type FunctionResult = protocolv1.FunctionResult

// ToolDescriptor describes a tool exposed through MCP discovery.
type ToolDescriptor = protocolv1.ToolDescriptor

// MCPListTools carries an MCP tool-discovery result.
type MCPListTools = protocolv1.MCPListTools

// MCPApprovalRequest asks a caller to authorize an MCP operation.
type MCPApprovalRequest = protocolv1.MCPApprovalRequest

// MCPApprovalResponse records the caller's MCP authorization decision.
type MCPApprovalResponse = protocolv1.MCPApprovalResponse

// MCPCall describes an MCP tool invocation.
type MCPCall = protocolv1.MCPCall

// HostedToolCall describes a gateway-hosted tool invocation.
type HostedToolCall = protocolv1.HostedToolCall

// HostedToolResult carries a gateway-hosted tool result.
type HostedToolResult = protocolv1.HostedToolResult

// ComputerAction describes a requested computer-control action.
type ComputerAction = protocolv1.ComputerAction

// ComputerResult carries the outcome of a computer-control action.
type ComputerResult = protocolv1.ComputerResult

// CodeExecution describes a requested code-execution action.
type CodeExecution = protocolv1.CodeExecution

// CodeResult carries the outcome of code execution.
type CodeResult = protocolv1.CodeResult

// ProviderExtension preserves explicitly allowed provider-native semantics.
type ProviderExtension = protocolv1.ProviderExtension

// InteractionTool is one discriminated canonical tool definition.
type InteractionTool = protocolv1.Tool

// InteractionToolType identifies a canonical tool variant.
type InteractionToolType = protocolv1.ToolType

// FunctionTool describes a callable function tool.
type FunctionTool = protocolv1.FunctionTool

// MCPTool describes a tool served through Model Context Protocol.
type MCPTool = protocolv1.MCPTool

// MCPExecutionMode selects gateway-side or provider-side MCP execution.
type MCPExecutionMode = protocolv1.MCPExecutionMode

// ApprovalPolicy controls when an MCP invocation requires caller approval.
type ApprovalPolicy = protocolv1.ApprovalPolicy

// ProviderTool describes an explicitly requested provider-native tool.
type ProviderTool = protocolv1.ProviderTool

// InteractionToolChoice controls canonical tool selection.
type InteractionToolChoice = protocolv1.ToolChoice

// InteractionToolChoiceMode identifies a tool-selection mode.
type InteractionToolChoiceMode = protocolv1.ToolChoiceMode

// Continuation carries provider-neutral resumability state.
type Continuation = protocolv1.Continuation

// Warning carries a non-fatal canonical protocol warning.
type Warning = protocolv1.Warning

// ProtocolError carries a structured canonical protocol error.
type ProtocolError = protocolv1.ProtocolError

// InteractionEvent is one validated event in a canonical interaction stream.
type InteractionEvent = protocolv1.Event

// InteractionEventType identifies a canonical stream-event variant.
type InteractionEventType = protocolv1.EventType

// BlobDelta carries an incremental binary-output fragment.
type BlobDelta = protocolv1.BlobDelta

// UsageCompleteness identifies whether usage accounting is complete.
type UsageCompleteness = protocolv1.UsageCompleteness

// UsageSource identifies how usage was obtained.
type UsageSource = protocolv1.UsageSource

// UsageUnit identifies the unit measured by a usage record.
type UsageUnit = protocolv1.UsageUnit

// UsageRecord carries one typed usage measurement.
type UsageRecord = protocolv1.UsageRecord

// InteractionUsageReport carries canonical aggregate usage.
type InteractionUsageReport = protocolv1.UsageReport

// CostCompleteness identifies whether cost accounting is complete.
type CostCompleteness = protocolv1.CostCompleteness

// CostLineItem carries one integer nano-USD cost component.
type CostLineItem = protocolv1.CostLineItem

// CostReport carries canonical aggregate cost accounting.
type CostReport = protocolv1.CostReport

// LossPolicyMode selects strict or explicitly allow-listed projection loss.
type LossPolicyMode = protocolv1.LossPolicyMode

// LossPolicy controls compatibility-projection loss handling.
type LossPolicy = protocolv1.LossPolicy

// UnsupportedFeature records an unrepresentable compatibility feature.
type UnsupportedFeature = protocolv1.UnsupportedFeature

// ProjectionLoss describes semantics lost by a compatibility projection.
type ProjectionLoss = protocolv1.ProjectionLoss

// TranslationPlan describes compatibility-to-canonical translation behavior.
type TranslationPlan = protocolv1.TranslationPlan

// ValidationIssue identifies one canonical contract violation.
type ValidationIssue = protocolv1.ValidationIssue

// ValidationError groups canonical request or response validation issues.
type ValidationError = protocolv1.ValidationError

// InteractionEventCreated and the constants in this block expose canonical
// discriminators without requiring SDK callers to import an internal package.
const (
	InteractionEventCreated        = protocolv1.EventInteractionCreated
	InteractionEventQueued         = protocolv1.EventInteractionQueued
	InteractionEventInProgress     = protocolv1.EventInteractionInProgress
	InteractionEventRequiresAction = protocolv1.EventInteractionRequiresAction
	InteractionEventCompleted      = protocolv1.EventInteractionCompleted
	InteractionEventIncomplete     = protocolv1.EventInteractionIncomplete
	InteractionEventFailed         = protocolv1.EventInteractionFailed
	InteractionEventCancelled      = protocolv1.EventInteractionCancelled

	InteractionEventOutputItemAdded      = protocolv1.EventOutputItemAdded
	InteractionEventOutputItemCompleted  = protocolv1.EventOutputItemCompleted
	InteractionEventContentPartAdded     = protocolv1.EventContentPartAdded
	InteractionEventContentPartCompleted = protocolv1.EventContentPartCompleted

	InteractionEventTextDelta              = protocolv1.EventTextDelta
	InteractionEventRefusalDelta           = protocolv1.EventRefusalDelta
	InteractionEventReasoningSummaryDelta  = protocolv1.EventReasoningSummaryDelta
	InteractionEventFunctionArgumentsDelta = protocolv1.EventFunctionArgumentsDelta
	InteractionEventAudioDelta             = protocolv1.EventAudioDelta

	InteractionEventMCPToolsListed       = protocolv1.EventMCPToolsListed
	InteractionEventMCPApprovalRequested = protocolv1.EventMCPApprovalRequested
	InteractionEventMCPApprovalResolved  = protocolv1.EventMCPApprovalResolved
	InteractionEventMCPCallStarted       = protocolv1.EventMCPCallStarted
	InteractionEventMCPCallCompleted     = protocolv1.EventMCPCallCompleted
	InteractionEventMCPCallFailed        = protocolv1.EventMCPCallFailed

	InteractionEventContinuationUpdated = protocolv1.EventContinuationUpdated
	InteractionEventUsageDelta          = protocolv1.EventUsageDelta
	InteractionEventUsageFinal          = protocolv1.EventUsageFinal
	InteractionEventWarning             = protocolv1.EventWarning
	InteractionEventProviderExtension   = protocolv1.EventProviderExtension
	InteractionEventError               = protocolv1.EventError

	InteractionStatusCreated        = protocolv1.InteractionStatusCreated
	InteractionStatusQueued         = protocolv1.InteractionStatusQueued
	InteractionStatusInProgress     = protocolv1.InteractionStatusInProgress
	InteractionStatusRequiresAction = protocolv1.InteractionStatusRequiresAction
	InteractionStatusCompleted      = protocolv1.InteractionStatusCompleted
	InteractionStatusIncomplete     = protocolv1.InteractionStatusIncomplete
	InteractionStatusFailed         = protocolv1.InteractionStatusFailed
	InteractionStatusCancelled      = protocolv1.InteractionStatusCancelled

	ReasoningModeDisabled = protocolv1.ReasoningModeDisabled
	ReasoningModeEnabled  = protocolv1.ReasoningModeEnabled
	ReasoningModeAuto     = protocolv1.ReasoningModeAuto

	ReasoningEffortMinimal = protocolv1.ReasoningEffortMinimal
	ReasoningEffortLow     = protocolv1.ReasoningEffortLow
	ReasoningEffortMedium  = protocolv1.ReasoningEffortMedium
	ReasoningEffortHigh    = protocolv1.ReasoningEffortHigh
	ReasoningEffortXHigh   = protocolv1.ReasoningEffortXHigh
	ReasoningEffortMax     = protocolv1.ReasoningEffortMax
	ReasoningEffortAuto    = protocolv1.ReasoningEffortAuto

	ReasoningSummaryNone     = protocolv1.ReasoningSummaryNone
	ReasoningSummaryAuto     = protocolv1.ReasoningSummaryAuto
	ReasoningSummaryConcise  = protocolv1.ReasoningSummaryConcise
	ReasoningSummaryDetailed = protocolv1.ReasoningSummaryDetailed

	OutputModalityText  = protocolv1.OutputModalityText
	OutputModalityImage = protocolv1.OutputModalityImage
	OutputModalityAudio = protocolv1.OutputModalityAudio
	OutputModalityVideo = protocolv1.OutputModalityVideo

	TextFormatText       = protocolv1.TextFormatText
	TextFormatJSONObject = protocolv1.TextFormatJSONObject
	TextFormatJSONSchema = protocolv1.TextFormatJSONSchema

	InteractionItemTypeMessage             = protocolv1.ItemTypeMessage
	InteractionItemTypeFunctionCall        = protocolv1.ItemTypeFunctionCall
	InteractionItemTypeFunctionResult      = protocolv1.ItemTypeFunctionResult
	InteractionItemTypeMCPListTools        = protocolv1.ItemTypeMCPListTools
	InteractionItemTypeMCPApprovalRequest  = protocolv1.ItemTypeMCPApprovalRequest
	InteractionItemTypeMCPApprovalResponse = protocolv1.ItemTypeMCPApprovalResponse
	InteractionItemTypeMCPCall             = protocolv1.ItemTypeMCPCall
	InteractionItemTypeHostedToolCall      = protocolv1.ItemTypeHostedToolCall
	InteractionItemTypeHostedToolResult    = protocolv1.ItemTypeHostedToolResult
	InteractionItemTypeComputerAction      = protocolv1.ItemTypeComputerAction
	InteractionItemTypeComputerResult      = protocolv1.ItemTypeComputerResult
	InteractionItemTypeCodeExecution       = protocolv1.ItemTypeCodeExecution
	InteractionItemTypeCodeResult          = protocolv1.ItemTypeCodeResult
	InteractionItemTypeProviderExtension   = protocolv1.ItemTypeProviderExtension

	InteractionItemStatusInProgress = protocolv1.ItemStatusInProgress
	InteractionItemStatusCompleted  = protocolv1.ItemStatusCompleted
	InteractionItemStatusIncomplete = protocolv1.ItemStatusIncomplete
	InteractionItemStatusFailed     = protocolv1.ItemStatusFailed

	InteractionRoleSystem    = protocolv1.RoleSystem
	InteractionRoleDeveloper = protocolv1.RoleDeveloper
	InteractionRoleUser      = protocolv1.RoleUser
	InteractionRoleAssistant = protocolv1.RoleAssistant

	InteractionContentTypeInputText         = protocolv1.ContentTypeInputText
	InteractionContentTypeOutputText        = protocolv1.ContentTypeOutputText
	InteractionContentTypeRefusal           = protocolv1.ContentTypeRefusal
	InteractionContentTypeInputImage        = protocolv1.ContentTypeInputImage
	InteractionContentTypeOutputImage       = protocolv1.ContentTypeOutputImage
	InteractionContentTypeInputAudio        = protocolv1.ContentTypeInputAudio
	InteractionContentTypeOutputAudio       = protocolv1.ContentTypeOutputAudio
	InteractionContentTypeInputVideo        = protocolv1.ContentTypeInputVideo
	InteractionContentTypeOutputVideo       = protocolv1.ContentTypeOutputVideo
	InteractionContentTypeInputFile         = protocolv1.ContentTypeInputFile
	InteractionContentTypeReasoningSummary  = protocolv1.ContentTypeReasoningSummary
	InteractionContentTypeCitation          = protocolv1.ContentTypeCitation
	InteractionContentTypeAnnotation        = protocolv1.ContentTypeAnnotation
	InteractionContentTypeSafetyResult      = protocolv1.ContentTypeSafetyResult
	InteractionContentTypeProviderExtension = protocolv1.ContentTypeProviderExtension

	BlobSourceFile         = protocolv1.BlobSourceFile
	BlobSourceInline       = protocolv1.BlobSourceInline
	BlobSourceURL          = protocolv1.BlobSourceURL
	BlobSourceProviderFile = protocolv1.BlobSourceProviderFile

	InteractionToolTypeFunction = protocolv1.ToolTypeFunction
	InteractionToolTypeMCP      = protocolv1.ToolTypeMCP
	InteractionToolTypeProvider = protocolv1.ToolTypeProvider

	MCPExecutionGateway   = protocolv1.MCPExecutionGateway
	MCPExecutionProvider  = protocolv1.MCPExecutionProvider
	ApprovalPolicyAlways  = protocolv1.ApprovalPolicyAlways
	ApprovalPolicyNever   = protocolv1.ApprovalPolicyNever
	ApprovalPolicyPerTool = protocolv1.ApprovalPolicyPerTool

	InteractionToolChoiceAuto     = protocolv1.ToolChoiceAuto
	InteractionToolChoiceNone     = protocolv1.ToolChoiceNone
	InteractionToolChoiceRequired = protocolv1.ToolChoiceRequired
	InteractionToolChoiceNamed    = protocolv1.ToolChoiceNamed

	LossPolicyError       = protocolv1.LossPolicyError
	LossPolicyAllowListed = protocolv1.LossPolicyAllowListed

	UsageCompletenessComplete   = protocolv1.UsageCompletenessComplete
	UsageCompletenessPartial    = protocolv1.UsageCompletenessPartial
	UsageCompletenessUnknown    = protocolv1.UsageCompletenessUnknown
	UsageSourceProviderReported = protocolv1.UsageSourceProviderReported
	UsageSourceMeasured         = protocolv1.UsageSourceMeasured
	UsageSourceEstimated        = protocolv1.UsageSourceEstimated
	UsageUnitToken              = protocolv1.UsageUnitToken
	UsageUnitSecond             = protocolv1.UsageUnitSecond
	UsageUnitImage              = protocolv1.UsageUnitImage
	UsageUnitPixel              = protocolv1.UsageUnitPixel
	UsageUnitByte               = protocolv1.UsageUnitByte
	UsageUnitByteHour           = protocolv1.UsageUnitByteHour
	UsageUnitCall               = protocolv1.UsageUnitCall
	UsageUnitRequest            = protocolv1.UsageUnitRequest
	UsageUnitCharacter          = protocolv1.UsageUnitCharacter

	UsageDimensionInputTextTokens    = protocolv1.UsageDimensionInputTextTokens
	UsageDimensionOutputTextTokens   = protocolv1.UsageDimensionOutputTextTokens
	UsageDimensionCacheReadTokens    = protocolv1.UsageDimensionCacheReadTokens
	UsageDimensionCacheWriteTokens   = protocolv1.UsageDimensionCacheWriteTokens
	UsageDimensionReasoningTokens    = protocolv1.UsageDimensionReasoningTokens
	UsageDimensionInputAudioTokens   = protocolv1.UsageDimensionInputAudioTokens
	UsageDimensionOutputAudioTokens  = protocolv1.UsageDimensionOutputAudioTokens
	UsageDimensionInputAudioSeconds  = protocolv1.UsageDimensionInputAudioSeconds
	UsageDimensionOutputAudioSeconds = protocolv1.UsageDimensionOutputAudioSeconds
	UsageDimensionInputImages        = protocolv1.UsageDimensionInputImages
	UsageDimensionOutputImages       = protocolv1.UsageDimensionOutputImages
	UsageDimensionInputPixels        = protocolv1.UsageDimensionInputPixels
	UsageDimensionOutputPixels       = protocolv1.UsageDimensionOutputPixels
	UsageDimensionInputVideoSeconds  = protocolv1.UsageDimensionInputVideoSeconds
	UsageDimensionOutputVideoSeconds = protocolv1.UsageDimensionOutputVideoSeconds
	UsageDimensionToolCalls          = protocolv1.UsageDimensionToolCalls
	UsageDimensionMCPCalls           = protocolv1.UsageDimensionMCPCalls
	UsageDimensionStorageByteHours   = protocolv1.UsageDimensionStorageByteHours
	UsageDimensionRequests           = protocolv1.UsageDimensionRequests

	CostCompletenessComplete = protocolv1.CostCompletenessComplete
	CostCompletenessPartial  = protocolv1.CostCompletenessPartial
	CostCompletenessUnknown  = protocolv1.CostCompletenessUnknown
)

// CreateInteraction executes a canonical interaction as a unary request.
func (c *Client) CreateInteraction(ctx context.Context, request *InteractionRequest) (*InteractionResponse, error) {
	if err := validateInteractionRequest(request); err != nil {
		return nil, err
	}
	var response lenientInteractionResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/interactions", nil, request, &response); err != nil {
		return nil, err
	}
	return &response.InteractionResponse, nil
}

func validateInteractionRequest(request *InteractionRequest) error {
	if request == nil {
		return fmt.Errorf("request is required")
	}
	if err := request.Validate(); err != nil {
		return fmt.Errorf("validate interaction request: %w", err)
	}
	return nil
}

// lenientInteractionResponse accepts what a newer gateway may add.
type lenientInteractionResponse struct{ InteractionResponse }

// UnmarshalJSON unmarshals the value from its JSON wire form.
func (r *lenientInteractionResponse) UnmarshalJSON(data []byte) error {
	response, err := protocolv1.DecodeLenient[InteractionResponse](data)
	r.InteractionResponse = response
	return err
}

// StreamInteraction opens a canonical typed-event stream. Streaming is
// negotiated with Accept rather than a request-body flag.
func (c *Client) StreamInteraction(ctx context.Context, request *InteractionRequest) (*InteractionStream, error) {
	if err := validateInteractionRequest(request); err != nil {
		return nil, err
	}
	events, err := c.openEventStream(ctx, "/v1/interactions", request)
	if err != nil {
		return nil, err
	}
	return newInteractionStream(events), nil
}

// InteractionStream checks the order of canonical events while iterating, and
// builds the complete response from them. Events, items, and content of types
// that this client does not know are passed on.
//
// A failed interaction is not an error of the stream. Its interaction.failed
// event is available through Event, and its error through Result.
type InteractionStream struct {
	eventStream
	reducer *protocolv1.Reducer
	event   InteractionEvent
}

func newInteractionStream(events eventStream) *InteractionStream {
	return &InteractionStream{eventStream: events, reducer: protocolv1.NewReducer()}
}

// Next advances to the next event, returning false at end of stream or on error.
func (s *InteractionStream) Next() bool {
	data, ok := s.read()
	if !ok {
		return false
	}
	event, err := protocolv1.DecodeLenient[InteractionEvent](data)
	if err != nil {
		if apiErr := decodeStreamError(s.resp, data); apiErr != nil {
			return s.fail(apiErr)
		}
		return s.fail(err)
	}
	if err := s.reducer.ApplyLenient(event); err != nil {
		return s.fail(err)
	}
	_, s.ended = s.reducer.LenientResult()
	s.event = event
	return true
}

// Event returns the current event.
func (s *InteractionStream) Event() InteractionEvent { return s.event }

// Result returns the response built from the events. It reports false until the
// final event has been read.
func (s *InteractionStream) Result() (*InteractionResponse, bool) {
	return s.reducer.LenientResult()
}
