package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/pkg/client"
)

// word is what models are asked to say. They would hardly say it by accident.
const word = "lighthouse"

// chatChecks use the abilities of a chat model that the catalog states.
var chatChecks = []struct {
	name    string
	ability modality.Capability // empty if every model has it
	run     func(ctx context.Context, g *liveGateway, model string) error
}{
	{"text", "", answers},
	{"stream", modality.CapabilityStreaming, streams},
	{"function", modality.CapabilityFunctionCalling, callsFunction},
	{"json", modality.CapabilityJSONMode, writesJSON},
	{"reasoning", modality.CapabilityReasoning, reasons},
	{"image", modality.CapabilityVision, seesImage},
	{"pdf", modality.CapabilityPDFInput, readsPDF},
	{"document", modality.CapabilityDocumentInput, readsDocument},
}

func question(model, text string, attached ...client.ContentPart) *client.ChatCompletionRequest {
	content := client.NewTextContent(text)
	if len(attached) > 0 {
		content = client.NewPartContent(append([]client.ContentPart{{Type: "text", Text: text}}, attached...)...)
	}
	return &client.ChatCompletionRequest{Model: model, Messages: []client.ChatMessage{{Role: "user", Content: content}}}
}

// chat returns the message of an answer.
func (g *liveGateway) chat(ctx context.Context, request *client.ChatCompletionRequest) (client.ChatMessage, error) {
	answer, err := g.CreateChatCompletion(ctx, request)
	if err != nil {
		return client.ChatMessage{}, err
	}
	if len(answer.Choices) != 1 || answer.Usage.CompletionTokens == 0 {
		return client.ChatMessage{}, fmt.Errorf("the answer lacks a choice or its usage: %+v", answer)
	}
	return answer.Choices[0].Message, nil
}

// expect asks a question and looks for a text in the answer.
func (g *liveGateway) expect(ctx context.Context, want string, request *client.ChatCompletionRequest) error {
	message, err := g.chat(ctx, request)
	if err != nil {
		return err
	}
	return contains(textOf(message), want)
}

func textOf(message client.ChatMessage) string {
	if message.Content.Text == nil {
		return ""
	}
	return *message.Content.Text
}

// contains ignores the case and what a model says besides.
func contains(text, want string) error {
	if !strings.Contains(strings.ToLower(text), want) {
		return fmt.Errorf("%q does not contain %q", text, want)
	}
	return nil
}

func answers(ctx context.Context, g *liveGateway, model string) error {
	return g.expect(ctx, word, question(model, "Reply with the word "+word+" only."))
}

func streams(ctx context.Context, g *liveGateway, model string) error {
	stream, err := g.StreamChatCompletion(ctx, question(model, "Reply with the word "+word+" only."))
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	var text, reason string
	var usage *client.Usage
	for stream.Next() {
		chunk := stream.Chunk()
		for _, choice := range chunk.Choices {
			text += choice.Delta.Content
			if choice.FinishReason != nil {
				reason = *choice.FinishReason
			}
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
	}
	if err := stream.Err(); err != nil {
		return err
	}
	if reason != "stop" || usage == nil || usage.CompletionTokens == 0 {
		return fmt.Errorf("the stream ends with the reason %q and the usage %+v", reason, usage)
	}
	return contains(text, word)
}

// callsFunction also sends the result back, for which some providers want more than the call.
func callsFunction(ctx context.Context, g *liveGateway, model string) error {
	request := question(model, "What is the weather like in Paris? Call the function first, then answer in one sentence.")
	request.Tools = []client.ToolDefinition{{Type: "function", Function: client.FunctionDefinition{
		Name:        "weather",
		Description: "Tells the present weather in a city.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"],"additionalProperties":false}`),
	}}}
	message, err := g.chat(ctx, request)
	if err != nil {
		return err
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].Function.Name != "weather" {
		return fmt.Errorf("the model does not call the function: %+v", message)
	}
	call := message.ToolCalls[0]
	var arguments struct {
		City string `json:"city"`
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &arguments); err != nil {
		return fmt.Errorf("arguments %s: %w", call.Function.Arguments, err)
	}
	if err := contains(arguments.City, "paris"); err != nil {
		return err
	}
	request.Messages = append(request.Messages, message, client.ChatMessage{
		Role: "tool", ToolCallID: call.ID, Content: client.NewTextContent("There is dense fog."),
	})
	return g.expect(ctx, "fog", request)
}

func writesJSON(ctx context.Context, g *liveGateway, model string) error {
	request := question(model, `Reply with the JSON object {"answer": "`+word+`"} only.`)
	request.ResponseFormat = &client.ResponseFormat{Type: "json_schema", JSONSchema: &client.JSONSchemaWrapper{
		Name:   "answer",
		Schema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`),
		Strict: true,
	}}
	message, err := g.chat(ctx, request)
	// Some providers can only promise that an answer is JSON.
	if refused, ok := errors.AsType[*client.APIError](err); ok && refused.Code == "response_format_not_supported" {
		request.ResponseFormat = &client.ResponseFormat{Type: "json_object"}
		message, err = g.chat(ctx, request)
	}
	if err != nil {
		return err
	}
	var value struct {
		Answer string `json:"answer"`
	}
	if err := json.Unmarshal([]byte(textOf(message)), &value); err != nil {
		return fmt.Errorf("answer %q: %w", textOf(message), err)
	}
	return contains(value.Answer, word)
}

func reasons(ctx context.Context, g *liveGateway, model string) error {
	request := question(model, "How much is 17 times 23? Reply with the number only.")
	request.Reasoning = &client.ChatReasoningOptions{Effort: "low"}
	return g.expect(ctx, "391", request)
}

func seesImage(ctx context.Context, g *liveGateway, model string) error {
	picture := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(picture, picture.Bounds(), image.NewUniform(color.RGBA{R: 230, A: 255}), image.Point{}, draw.Src)
	var file bytes.Buffer
	if err := png.Encode(&file, picture); err != nil {
		return err
	}
	return g.expect(ctx, "red", question(model, "Which color does the image have? Reply with one word.", client.ContentPart{
		Type:     "image_url",
		ImageURL: &client.ImageURLPart{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(file.Bytes())},
	}))
}

func readsPDF(ctx context.Context, g *liveGateway, model string) error {
	return g.expect(ctx, word, attach(model, "note.pdf", "application/pdf", pdfFile("The code word is "+word+".")))
}

func readsDocument(ctx context.Context, g *liveGateway, model string) error {
	return g.expect(ctx, word, attach(model, "note.txt", "text/plain", []byte("The code word is "+word+".")))
}

func attach(model, name, mediaType string, content []byte) *client.ChatCompletionRequest {
	return question(model, "Which code word does the file contain? Reply with the word only.", client.ContentPart{
		Type: "file",
		File: &client.FilePart{Filename: name, MimeType: mediaType, Data: base64.StdEncoding.EncodeToString(content)},
	})
}

// pdfFile returns a document with one line of text.
func pdfFile(line string) []byte {
	text := "BT /F1 24 Tf 72 700 Td (" + line + ") Tj ET"
	var file bytes.Buffer
	_, _ = file.WriteString("%PDF-1.4\n")
	var positions []int
	for _, object := range []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(text), text),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	} {
		positions = append(positions, file.Len())
		_, _ = fmt.Fprintf(&file, "%d 0 obj\n%s\nendobj\n", len(positions), object)
	}
	table := file.Len()
	_, _ = fmt.Fprintf(&file, "xref\n0 %d\n0000000000 65535 f \n", len(positions)+1)
	for _, position := range positions {
		_, _ = fmt.Fprintf(&file, "%010d 00000 n \n", position)
	}
	_, _ = fmt.Fprintf(&file, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(positions)+1, table)
	return file.Bytes()
}
