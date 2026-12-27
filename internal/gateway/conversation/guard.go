package conversation

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/guardrails"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// guard applies the guardrail policies to one request and its answer. A policy
// matches the name that the caller used or the model behind it: neither an alias nor
// a fallback is a way around it.
type guard struct {
	policies  *guardrails.Set
	original  *modality.ChatRequest // never changed
	requestID string

	mu      sync.Mutex // attempts can run at the same time
	checked map[string]checkedRequest
}

type checkedRequest struct {
	request *modality.ChatRequest
	err     error
}

func newGuard(policies *guardrails.Set, request *modality.ChatRequest, requestID string) *guard {
	return &guard{policies: policies, original: request, requestID: requestID, checked: map[string]checkedRequest{}}
}

// concerns reports whether there is a policy for requests to a model or for its
// answers.
func (g *guard) concerns(model provider.Model) bool {
	return g.policies.Select(guardrails.PhaseRequest, g.original.Model, model.ID) != nil ||
		g.policies.Select(guardrails.PhaseResponse, g.original.Model, model.ID) != nil
}

// request returns the request as it may go to a model. Every model gets the original
// under its own policies, and targets with the same policies share the result.
func (g *guard) request(ctx context.Context, model provider.Model) (*modality.ChatRequest, error) {
	policies := g.policies.Select(guardrails.PhaseRequest, g.original.Model, model.ID)
	if policies == nil {
		return g.original, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	known, ok := g.checked[policies.Key()]
	if !ok {
		known.request, known.err = g.check(ctx, policies)
		g.checked[policies.Key()] = known
	}
	return known.request, known.err
}

func (g *guard) check(ctx context.Context, policies *guardrails.Selection) (*modality.ChatRequest, error) {
	request := g.original
	if policies.Enforces() {
		request = cloneRequest(request)
	}
	var found texts
	found.inRequest(request)
	return request, g.judge(ctx, guardrails.PhaseRequest, policies, &found)
}

// response applies the policies to a complete answer, in place.
func (g *guard) response(ctx context.Context, model provider.Model, response *modality.ChatResponse) error {
	policies := g.policies.Select(guardrails.PhaseResponse, g.original.Model, model.ID)
	if policies == nil {
		return nil
	}
	var found texts
	for i := range response.Choices {
		choice := &response.Choices[i]
		found.inMessage(&choice.Message)
		found.inCitations(choice.Citations, policies.Enforces())
	}
	return g.judge(ctx, guardrails.PhaseResponse, policies, &found)
}

// judge evaluates texts and replaces those that have to be redacted.
func (g *guard) judge(ctx context.Context, phase guardrails.Phase, policies *guardrails.Selection, found *texts) error {
	if len(found.contents) == 0 {
		return nil
	}
	verdict := policies.Evaluate(ctx, found.contents)
	g.log(ctx, phase, verdict)
	switch {
	case verdict.Blocked():
		return blocked(phase)
	case verdict.Action == guardrails.ActionRedact:
		for i, redacted := range verdict.Texts {
			if redacted != found.contents[i].Text {
				found.replace[i](redacted)
			}
		}
	}
	return nil
}

func (g *guard) log(ctx context.Context, phase guardrails.Phase, verdict guardrails.Verdict) {
	if verdict.FindingCount == 0 && len(verdict.Failures) == 0 {
		return
	}
	slog.WarnContext(ctx, "guardrail finding", "request_id", g.requestID, "phase", string(phase), "verdict", verdict)
}

const guardrailBlocked = "guardrail_blocked"

func blocked(phase guardrails.Phase) *apierror.APIError {
	return apierror.InvalidRequest(guardrailBlocked, "", fmt.Sprintf("Content was blocked by a guardrail policy (%s phase).", phase))
}

// texts lists what guardrails inspect in a conversation, and how to replace it.
type texts struct {
	contents []guardrails.Content
	replace  []func(redacted string)
}

func (t *texts) add(content guardrails.Content, replace func(redacted string)) {
	if content.Text != "" {
		t.contents = append(t.contents, content)
		t.replace = append(t.replace, replace)
	}
}

func (t *texts) addText(place *string) {
	t.add(guardrails.Content{Text: *place}, func(redacted string) { *place = redacted })
}

func (t *texts) addArguments(place *string) {
	t.add(guardrails.Content{Text: *place, JSON: true}, func(redacted string) { *place = redacted })
}

func (t *texts) inRequest(request *modality.ChatRequest) {
	for i := range request.Messages {
		t.inMessage(&request.Messages[i])
	}
	// The rest of the metadata stays here.
	t.add(guardrails.Content{Text: request.Metadata[userID]}, func(redacted string) { request.Metadata[userID] = redacted })
}

func (t *texts) inMessage(message *modality.ChatMessage) {
	t.addText(&message.Name)
	if message.Content.Text != nil {
		t.addText(message.Content.Text)
	}
	for i := range message.Content.Parts {
		part := &message.Content.Parts[i]
		t.addText(&part.Text)
		if file := part.Attachment(); file != nil {
			t.inFile(file)
		}
	}
	t.addText(&message.Refusal)
	for i := range message.ToolCalls {
		t.addArguments(&message.ToolCalls[i].Function.Arguments)
	}
}

// inFile lists the name of an attached file and, if that is text, its content.
func (t *texts) inFile(file *modality.FilePart) {
	t.addText(&file.Filename)
	content, err := base64.StdEncoding.DecodeString(file.Data)
	if err != nil {
		return // the request is refused for it
	}
	if !strings.HasPrefix(file.MimeType, "text/") && !strings.HasPrefix(http.DetectContentType(content), "text/") {
		return
	}
	t.add(guardrails.Content{Text: utf8Text(content)}, func(redacted string) {
		file.Data = base64.StdEncoding.EncodeToString([]byte(redacted))
		file.MimeType, _, _ = strings.Cut(file.MimeType, ";") // it can name the former encoding
	})
}

// utf8Text converts the text of a file to UTF-8. Other files are UTF-16, which a mark at
// their beginning tells, or in an encoding with one byte for a character, of which
// Windows-1252 is the commonest.
func utf8Text(content []byte) string {
	if utf8.Valid(content) {
		return string(content)
	}
	// This cannot fail: what is invalid becomes a replacement character.
	text, _, _ := transform.Bytes(unicode.BOMOverride(charmap.Windows1252.NewDecoder()), content)
	return string(text)
}

// inCitations lists the quoted texts. If they may have to change, the provider's own
// form of the citation goes, because it repeats them.
func (t *texts) inCitations(citations []modality.Citation, enforced bool) {
	for i := range citations {
		t.addText(&citations[i].Title)
		t.addText(&citations[i].CitedText)
		if enforced {
			citations[i].RawMeta = nil
		}
	}
}

// cloneRequest copies a request as deep as redaction changes it.
func cloneRequest(request *modality.ChatRequest) *modality.ChatRequest {
	clone := *request
	clone.Metadata = maps.Clone(request.Metadata)
	clone.Messages = slices.Clone(request.Messages)
	for i := range clone.Messages {
		message := &clone.Messages[i]
		if message.Content.Text != nil {
			message.Content = modality.NewTextContent(*message.Content.Text)
		}
		message.Content.Parts = slices.Clone(message.Content.Parts)
		for j := range message.Content.Parts {
			part := &message.Content.Parts[j]
			if part.File != nil {
				part.File = new(*part.File)
			}
			if part.Document != nil {
				part.Document = new(*part.Document)
			}
		}
		message.ToolCalls = slices.Clone(message.ToolCalls)
	}
	return &clone
}

// streamGuard applies the response policies to an answer that arrives in pieces. It
// takes a chunk and gives one back, with less text if some of it has to wait and
// more if some of it did. A nil streamGuard changes nothing.
type streamGuard struct {
	guard    *guard
	ctx      context.Context
	policies *guardrails.Selection
	choices  map[int]*guardedChoice
}

type guardedChoice struct {
	content, refusal *guardrails.Stream
	arguments        []*strings.Builder // of the calls so far
}

func (g *guard) stream(ctx context.Context, model provider.Model) *streamGuard {
	policies := g.policies.Select(guardrails.PhaseResponse, g.original.Model, model.ID)
	if policies == nil {
		return nil
	}
	return &streamGuard{guard: g, ctx: ctx, policies: policies, choices: map[int]*guardedChoice{}}
}

func (g *streamGuard) chunk(chunk *modality.ChatChunk) error {
	if g == nil {
		return nil
	}
	kept := chunk.Choices[:0]
	for _, choice := range chunk.Choices {
		if err := g.choice(&choice); err != nil {
			return err
		}
		// If everything in it has to wait, there is nothing to send.
		delta := choice.Delta
		if delta.Role != "" || delta.Content != "" || delta.Refusal != "" || len(delta.ToolCalls) > 0 || choice.FinishReason != nil {
			kept = append(kept, choice)
		}
	}
	chunk.Choices = kept
	return nil
}

func (g *streamGuard) choice(choice *modality.ChatChunkChoice) error {
	state := g.choices[choice.Index]
	if state == nil {
		state = &guardedChoice{content: g.policies.Stream(g.ctx), refusal: g.policies.Stream(g.ctx)}
		g.choices[choice.Index] = state
	}
	delta := &choice.Delta
	finished := choice.FinishReason != nil
	// What waits must not end up behind a call that the model made after it.
	flush := finished || slices.ContainsFunc(delta.ToolCalls, func(call modality.ToolCallDelta) bool { return call.ID != "" })
	if !pass(state.content, &delta.Content, flush) || !pass(state.refusal, &delta.Refusal, flush) {
		return blocked(guardrails.PhaseResponse)
	}
	g.calls(state, delta)
	if finished {
		return g.finish(state, choice)
	}
	return nil
}

// pass runs a piece of text through a stream and reports whether it may go on.
func pass(stream *guardrails.Stream, piece *string, flush bool) bool {
	text, stopped := stream.Write(*piece)
	if flush && !stopped {
		var rest string
		rest, stopped = stream.Flush()
		text += rest
	}
	*piece = text
	return !stopped
}

// calls collects the arguments of tool calls, which can be judged only as a whole.
// If they may have to change, the caller gets them at the end.
func (g *streamGuard) calls(state *guardedChoice, delta *modality.ChatDelta) {
	kept := delta.ToolCalls[:0]
	for _, call := range delta.ToolCalls {
		if call.Index == len(state.arguments) {
			state.arguments = append(state.arguments, &strings.Builder{})
		}
		_, _ = state.arguments[call.Index].WriteString(call.Function.Arguments)
		if g.policies.Enforces() {
			call.Function.Arguments = ""
			if call.ID == "" {
				continue
			}
		}
		kept = append(kept, call)
	}
	delta.ToolCalls = kept
}

// finish judges what is complete only with the choice.
func (g *streamGuard) finish(state *guardedChoice, choice *modality.ChatChunkChoice) error {
	arguments := make([]string, len(state.arguments))
	var found texts
	for i, collected := range state.arguments {
		arguments[i] = collected.String()
		found.addArguments(&arguments[i])
	}
	found.inCitations(choice.Citations, g.policies.Enforces())
	if err := g.guard.judge(g.ctx, guardrails.PhaseResponse, g.policies, &found); err != nil {
		return err
	}
	if g.policies.Enforces() {
		for i := range arguments {
			choice.Delta.ToolCalls = append(choice.Delta.ToolCalls, modality.ToolCallDelta{Index: i, Function: modality.ToolCallFunctionDelta{Arguments: arguments[i]}})
		}
	}
	return nil
}

// report logs what was found in the text of the answer, however it ended.
func (g *streamGuard) report() {
	if g == nil {
		return
	}
	for _, state := range g.choices {
		g.guard.log(g.ctx, guardrails.PhaseResponse, state.content.Verdict())
		g.guard.log(g.ctx, guardrails.PhaseResponse, state.refusal.Verdict())
	}
}
