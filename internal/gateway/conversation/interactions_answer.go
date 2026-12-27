package conversation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// interactionsSurface answers in the canonical format.
type interactionsSurface struct {
	model  string                      // as the caller named it
	losses []protocolv1.ProjectionLoss // those that the caller has accepted
}

func (interactionsSurface) name() string { return "interactions" }

func (interactionsSurface) native(modality.ChatAdapter) *nativeMethods { return nil }

func (s interactionsSurface) render(a *answer) (any, error) {
	i := s.interaction(a)
	i.answer = transcribe(a.response)
	if len(i.answer.parts) == 0 {
		_ = i.answer.begin(new(part))
	}
	response := protocolv1.InteractionResponse{
		ProtocolVersion:   protocolv1.Version,
		ID:                i.id(),
		CreatedAt:         time.Now().UTC(),
		RequestedModel:    s.model,
		ResolvedProvider:  a.model.Provider,
		ResolvedModel:     a.model.ID,
		Usage:             usageReport(a.usage, a.model, true),
		Warnings:          i.accepted(),
		ProviderRequestID: a.issuedID,
	}
	response.Status, response.Incomplete = i.status()
	for _, p := range i.answer.parts {
		response.Output = append(response.Output, i.item(p))
	}
	response.Warnings = append(response.Warnings, i.omitted()...)
	if err := response.Validate(); err != nil {
		return nil, unrepresentable("The provider response could not be represented by the canonical interaction protocol.", err)
	}
	return response, nil
}

func (s interactionsSurface) stream(a *answer, out *sink) streamWriter {
	w := &interactionWriter{interaction: s.interaction(a), out: out}
	w.answer = &transcript{listener: w}
	return w
}

// unrepresentable reports an answer that the protocol has no form for.
func unrepresentable(message string, cause error) error {
	return apierror.NewError(http.StatusBadGateway, "provider_error", "provider_contract_invalid", "", message).
		WithDetails(map[string]string{"cause": cause.Error()})
}

// interaction expresses an answer in the terms of the protocol. A streamed and a
// complete answer use the same functions, so that the events of the one add up to the
// document of the other.
type interaction struct {
	surface  interactionsSurface
	model    provider.Model
	answerID string
	answer   *transcript
}

func (s interactionsSurface) interaction(a *answer) *interaction {
	return &interaction{surface: s, model: a.model, answerID: a.id}
}

func (i *interaction) id() string { return "int_" + i.answerID }

// itemID returns an ID that no other interaction uses either, because the items of
// several of them are the input of the next one.
func (i *interaction) itemID(p *part) string { return fmt.Sprintf("item_%s_%d", i.answerID, p.index) }

func (i *interaction) status() (protocolv1.InteractionStatus, *protocolv1.IncompleteDetails) {
	reason := i.answer.incomplete()
	broken := func(call *part) bool { return !i.answer.whole(call) }
	if reason == "" && slices.ContainsFunc(i.answer.calls, broken) {
		reason = "invalid_function_call"
	}
	if reason != "" {
		return protocolv1.InteractionStatusIncomplete, &protocolv1.IncompleteDetails{Reason: reason}
	}
	if len(i.answer.calls) > 0 {
		return protocolv1.InteractionStatusRequiresAction, nil
	}
	return protocolv1.InteractionStatusCompleted, nil
}

// item returns a part that has ended.
func (i *interaction) item(p *part) protocolv1.Item {
	item := protocolv1.Item{ID: i.itemID(p), Status: protocolv1.ItemStatusCompleted}
	if !i.answer.whole(p) {
		item.Status = protocolv1.ItemStatusIncomplete
	}
	if p.kind != callPart {
		item.Type = protocolv1.ItemTypeMessage
		item.Message = &protocolv1.Message{Role: protocolv1.RoleAssistant, Content: i.content(p)}
		return item
	}
	item.Type = protocolv1.ItemTypeFunctionCall
	item.FunctionCall = i.call(p)
	if item.Status == protocolv1.ItemStatusCompleted {
		item.FunctionCall.Arguments = json.RawMessage(p.text.String())
	}
	return item
}

func (i *interaction) call(p *part) *protocolv1.FunctionCall {
	return &protocolv1.FunctionCall{CallID: p.id, Index: p.call, Name: p.name, ProviderState: p.state}
}

// content returns a text or a refusal as the content of its message. The sources of an
// answer follow its last text, because providers do not say which words they belong to.
func (i *interaction) content(p *part) []protocolv1.ContentPart {
	text := p.text.String()
	content := []protocolv1.ContentPart{{Type: contentType(p), Text: &text}}
	if i.answer.isLastText(p) {
		for _, citation := range i.answer.citations {
			if source, ok := citationPart(citation); ok {
				content = append(content, source)
			}
		}
	}
	return content
}

func contentType(p *part) protocolv1.ContentType {
	if p.kind == refusalPart {
		return protocolv1.ContentTypeRefusal
	}
	return protocolv1.ContentTypeOutputText
}

// citationPart returns false for a source that has neither an address nor an ID.
func citationPart(citation modality.Citation) (protocolv1.ContentPart, bool) {
	source := &protocolv1.Citation{URI: citation.URL, Title: citation.Title}
	if source.URI == "" {
		source.FileID = citation.SourceID
	}
	if at := citation.Locator; at != nil && at.EndChar > 0 {
		source.StartIndex, source.EndIndex = &at.StartChar, &at.EndChar
	}
	part := protocolv1.ContentPart{Type: protocolv1.ContentTypeCitation, Citation: source}
	return part, part.Validate() == nil
}

// accepted returns a warning for every loss that the caller has accepted.
func (i *interaction) accepted() []protocolv1.Warning {
	var warnings []protocolv1.Warning
	for _, loss := range i.surface.losses {
		warnings = append(warnings, protocolv1.Warning{Code: loss.Code, Message: loss.Message, Path: loss.Path})
	}
	return warnings
}

// omitted returns a warning for every source that the answer does not name.
func (i *interaction) omitted() []protocolv1.Warning {
	var warnings []protocolv1.Warning
	for _, citation := range i.answer.citations {
		if _, ok := citationPart(citation); !ok {
			warnings = append(warnings, protocolv1.Warning{
				Code: "citation_unrepresentable", Message: "A provider citation lacked a canonical URI or file identifier.", Path: "response.output",
			})
		}
	}
	return warnings
}

// usageReport states the tokens of an answer in records that do not overlap. An answer
// that broke off has cost more than its provider reported up to then.
func usageReport(usage modality.Usage, model provider.Model, final bool) protocolv1.UsageReport {
	usage = usage.Normalized()
	report := protocolv1.UsageReport{Completeness: protocolv1.UsageCompletenessComplete}
	if !final {
		report.Completeness = protocolv1.UsageCompletenessPartial
		report.Missing = []string{protocolv1.UsageDimensionOutputTextTokens}
	}
	source := protocolv1.UsageSourceProviderReported
	switch usage.Source {
	case modality.TokenCountSourceProviderReported:
	case modality.TokenCountSourceEstimated:
		source = protocolv1.UsageSourceEstimated
	default:
		return protocolv1.UsageReport{
			Completeness: protocolv1.UsageCompletenessUnknown,
			Missing:      []string{protocolv1.UsageDimensionInputTextTokens, protocolv1.UsageDimensionOutputTextTokens},
		}
	}
	add := func(dimension, scope string, tokens int) {
		report.Records = append(report.Records, protocolv1.UsageRecord{
			Dimension: dimension, Scope: scope, Quantity: strconv.Itoa(max(0, tokens)), Unit: protocolv1.UsageUnitToken,
			Billable: true, Source: source, Provider: model.Provider, Model: model.ID,
		})
	}
	add(protocolv1.UsageDimensionInputTextTokens, "", usage.PromptTokens-usage.CachedInputTokens-usage.CacheWrite5mTokens-usage.CacheWrite1hTokens)
	add(protocolv1.UsageDimensionOutputTextTokens, "", usage.CompletionTokens-usage.ReasoningTokens)
	if usage.CachedInputTokens > 0 {
		add(protocolv1.UsageDimensionCacheReadTokens, "", usage.CachedInputTokens)
	}
	if usage.CacheWrite5mTokens > 0 {
		add(protocolv1.UsageDimensionCacheWriteTokens, "5m", usage.CacheWrite5mTokens)
	}
	if usage.CacheWrite1hTokens > 0 {
		add(protocolv1.UsageDimensionCacheWriteTokens, "1h", usage.CacheWrite1hTokens)
	}
	if usage.ReasoningTokens > 0 {
		add(protocolv1.UsageDimensionReasoningTokens, "", usage.ReasoningTokens)
	}
	return report
}
