package chattools

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// ChoiceMode says how much freedom tool_choice leaves the model.
type ChoiceMode int

const (
	ChoiceDefault  ChoiceMode = iota // the request says nothing
	ChoiceAuto                       // the model decides
	ChoiceNone                       // the model must not call a tool
	ChoiceRequired                   // the model must call some tool
	ChoiceNamed                      // the model must call Choice.Name
)

// Choice is a parsed tool_choice.
type Choice struct {
	Mode ChoiceMode
	Name string
}

// Forced reports whether the model has to call a tool.
func (c Choice) Forced() bool { return c.Mode == ChoiceRequired || c.Mode == ChoiceNamed }

// ParseChoice reads a tool_choice value: a mode, or an object naming a function.
func ParseChoice(raw json.RawMessage) (Choice, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return Choice{}, nil
	}
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		switch mode {
		case "auto":
			return Choice{Mode: ChoiceAuto}, nil
		case "none":
			return Choice{Mode: ChoiceNone}, nil
		case "required":
			return Choice{Mode: ChoiceRequired}, nil
		}
		return Choice{}, invalidChoice("tool_choice must be auto, none, required, or a function selector.")
	}
	var selector struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &selector) != nil || selector.Type != "function" || strings.TrimSpace(selector.Function.Name) == "" {
		return Choice{}, invalidChoice("A tool_choice object must have type function and a function.name.")
	}
	return Choice{Mode: ChoiceNamed, Name: selector.Function.Name}, nil
}

func invalidChoice(message string) error {
	return apierror.InvalidRequest("invalid_tool_choice", "tool_choice", message)
}

// UnsupportedHostedTool rejects a hosted tool that the provider cannot run.
func UnsupportedHostedTool(providerName string, tool modality.ToolDefinition) error {
	message := providerName + " does not support the requested hosted tool."
	if tool.Hosted != nil && tool.Hosted.Name != "" {
		message = providerName + " does not support the hosted tool " + tool.Hosted.Name + "."
	}
	return apierror.NewError(http.StatusBadRequest, "capability_not_supported", "hosted_tool_not_supported", "tools", message)
}

// RefuseStrict rejects functions with guaranteed arguments, for a provider that does
// not give this guarantee.
func RefuseStrict(providerName string, tools []modality.ToolDefinition) error {
	for _, tool := range tools {
		if tool.Function.Strict {
			return apierror.InvalidRequest("strict_tools_not_supported", "tools.function.strict", providerName+" cannot guarantee that the arguments of a function match its schema.")
		}
	}
	return nil
}

// RefuseCitations rejects a file whose passages the answer should cite, for a provider
// that has no such feature.
func RefuseCitations(providerName string, file *modality.FilePart) error {
	if file.Citations != nil && *file.Citations {
		return apierror.InvalidRequest("citations_not_supported", "messages.content.file.citations", providerName+" cannot cite the passages of a file.")
	}
	return nil
}

// PlainText returns the content of a message that a provider accepts only as
// text, such as a system prompt.
func PlainText(content modality.MessageContent) (string, error) {
	if content.Text != nil {
		return *content.Text, nil
	}
	parts := make([]string, 0, len(content.Parts))
	for _, part := range content.Parts {
		if part.Type != "text" {
			return "", apierror.InvalidRequest("invalid_system_content", "messages.content", "System and tool messages must use text content.")
		}
		parts = append(parts, part.Text)
	}
	return strings.Join(parts, "\n"), nil
}
