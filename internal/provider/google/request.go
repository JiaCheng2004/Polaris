package google

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

type generateRequest struct {
	// Model is set only when this request is a member of another one. By itself
	// it names its model in the path.
	Model             string           `json:"model,omitempty"`
	SystemInstruction *content         `json:"systemInstruction,omitempty"`
	Contents          []content        `json:"contents"`
	Tools             []tool           `json:"tools,omitempty"`
	ToolConfig        *toolConfig      `json:"toolConfig,omitempty"`
	GenerationConfig  generationConfig `json:"generationConfig,omitzero"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

// part holds one kind of content.
type part struct {
	Text string `json:"text,omitempty"`
	// Thought marks a part that belongs to the model's reasoning, not to the answer.
	Thought          bool              `json:"thought,omitempty"`
	ThoughtSignature string            `json:"thoughtSignature,omitempty"`
	InlineData       *inlineData       `json:"inlineData,omitempty"`
	FileData         *fileData         `json:"fileData,omitempty"`
	ImageMetadata    *imageMetadata    `json:"imageMetadata,omitempty"`
	FunctionCall     *functionCall     `json:"functionCall,omitempty"`
	FunctionResponse *functionResponse `json:"functionResponse,omitempty"`
}

type functionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type functionResponse struct {
	ID       string            `json:"id,omitempty"`
	Name     string            `json:"name"`
	Response map[string]string `json:"response"`
}

// tool has one member: the function declarations, or a tool that Google runs,
// with its settings.
type tool map[string]any

type functionDeclaration struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Parameters is a JSON Schema. The older member "parameters" takes only a
	// subset, without additionalProperties and $ref, which strict schemas need.
	Parameters json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

type toolConfig struct {
	FunctionCalling struct {
		Mode    string   `json:"mode"`
		Allowed []string `json:"allowedFunctionNames,omitempty"`
	} `json:"functionCallingConfig"`
}

type generationConfig struct {
	Temperature       *float64        `json:"temperature,omitempty"`
	TopP              *float64        `json:"topP,omitempty"`
	MaxOutputTokens   int             `json:"maxOutputTokens,omitempty"`
	StopSequences     []string        `json:"stopSequences,omitempty"`
	ResponseMediaType string          `json:"responseMimeType,omitempty"`
	ResponseSchema    json.RawMessage `json:"responseJsonSchema,omitempty"`
	Thinking          *thinkingConfig `json:"thinkingConfig,omitempty"`
	Modalities        []string        `json:"responseModalities,omitempty"`
	Image             *imageConfig    `json:"imageConfig,omitempty"`
}

func translateRequest(model string, req *modality.ChatRequest) (*generateRequest, error) {
	thinking, err := newThinkingConfig(model, req.Reasoning)
	if err != nil {
		return nil, err
	}
	payload := &generateRequest{GenerationConfig: generationConfig{
		Temperature:     req.Temperature,
		TopP:            req.TopP,
		MaxOutputTokens: req.MaxTokens,
		StopSequences:   req.Stop,
		Thinking:        thinking,
	}}
	if err := payload.setMessages(req.Messages, !takesThinkingBudget(model)); err != nil {
		return nil, err
	}
	if err := payload.setTools(req.Tools, req.ToolChoice); err != nil {
		return nil, err
	}
	if err := payload.GenerationConfig.setResponseFormat(req.ResponseFormat); err != nil {
		return nil, err
	}
	return payload, nil
}

func (r *generateRequest) setMessages(messages []modality.ChatMessage, checksSignatures bool) error {
	functionNames := map[string]string{} // by call ID
	for _, message := range messages {
		switch message.Role {
		case "system":
			text, err := chattools.PlainText(message.Content)
			if err != nil {
				return err
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			if r.SystemInstruction == nil {
				r.SystemInstruction = &content{}
			}
			r.SystemInstruction.Parts = append(r.SystemInstruction.Parts, part{Text: text})
		case "user", "assistant":
			parts, err := translateParts(message.Content)
			if err != nil {
				return err
			}
			for _, call := range message.ToolCalls {
				functionNames[call.ID] = call.Function.Name
			}
			parts = append(parts, functionCallParts(message.ToolCalls, checksSignatures)...)
			role := "user"
			if message.Role == "assistant" {
				role = "model"
			}
			// The API refuses a turn without parts.
			if len(parts) > 0 {
				r.Contents = append(r.Contents, content{Role: role, Parts: parts})
			}
		case "tool":
			name := core.FirstNonEmpty(functionNames[message.ToolCallID], message.Name)
			if name == "" {
				return apierror.InvalidRequest("missing_tool_name", "messages.name", "A tool message must answer an earlier tool call or have a name.")
			}
			text, err := chattools.PlainText(message.Content)
			if err != nil {
				return err
			}
			r.addFunctionResponse(functionResponse{ID: message.ToolCallID, Name: name, Response: map[string]string{"output": text}})
		default:
			return apierror.InvalidRequest("invalid_role", "messages.role", "Unsupported message role.")
		}
	}
	return nil
}

// addFunctionResponse puts the responses to parallel calls into one turn, as the
// API requires.
func (r *generateRequest) addFunctionResponse(response functionResponse) {
	added := part{FunctionResponse: &response}
	if last := len(r.Contents) - 1; last >= 0 && r.Contents[last].Parts[0].FunctionResponse != nil {
		r.Contents[last].Parts = append(r.Contents[last].Parts, added)
		return
	}
	r.Contents = append(r.Contents, content{Role: "user", Parts: []part{added}})
}

func functionCallParts(calls []modality.ToolCall, checksSignatures bool) []part {
	parts := make([]part, 0, len(calls))
	for position, call := range calls {
		signature := thoughtSignature(call)
		// Of the calls that a model makes at once, only the first has a signature.
		if signature == "" && position == 0 && checksSignatures {
			signature = unverifiedSignature
		}
		parts = append(parts, part{ThoughtSignature: signature, FunctionCall: &functionCall{
			ID:   call.ID,
			Name: call.Function.Name,
			Args: chattools.ArgumentsObject(call.Function.Arguments),
		}})
	}
	return parts
}

func (r *generateRequest) setTools(definitions []modality.ToolDefinition, rawChoice json.RawMessage) error {
	choice, err := chattools.ParseChoice(rawChoice)
	if err != nil {
		return err
	}
	var functions []functionDeclaration
	for _, definition := range definitions {
		if definition.Type != "hosted" {
			functions = append(functions, functionDeclaration{
				Name:        definition.Function.Name,
				Description: definition.Function.Description,
				Parameters:  definition.Function.Parameters,
			})
			continue
		}
		hosted, err := hostedTool(definition)
		if err != nil {
			return err
		}
		// The function calling mode does not apply to hosted tools, so a request
		// that forbids tools has to leave them out.
		if choice.Mode != chattools.ChoiceNone {
			r.Tools = append(r.Tools, hosted)
		}
	}
	if len(functions) == 0 {
		return nil
	}
	r.Tools = append(r.Tools, tool{"functionDeclarations": functions})
	r.ToolConfig = newToolConfig(choice, slices.ContainsFunc(definitions, func(definition modality.ToolDefinition) bool { return definition.Function.Strict }))
	return nil
}

// newToolConfig translates how free the model is. Arguments that match the schema
// are guaranteed only by the modes ANY and VALIDATED, and for all functions at once.
func newToolConfig(choice chattools.Choice, strict bool) *toolConfig {
	if strict && choice.Mode == chattools.ChoiceDefault {
		choice.Mode = chattools.ChoiceAuto
	}
	config := &toolConfig{}
	switch choice.Mode {
	case chattools.ChoiceAuto:
		config.FunctionCalling.Mode = "AUTO"
		if strict {
			config.FunctionCalling.Mode = "VALIDATED"
		}
	case chattools.ChoiceNone:
		config.FunctionCalling.Mode = "NONE"
	case chattools.ChoiceRequired:
		config.FunctionCalling.Mode = "ANY"
	case chattools.ChoiceNamed:
		config.FunctionCalling.Mode = "ANY"
		config.FunctionCalling.Allowed = []string{choice.Name}
	default:
		return nil
	}
	return config
}

func hostedTool(definition modality.ToolDefinition) (tool, error) {
	var name string
	if definition.Hosted != nil {
		name = map[string]string{
			"web_search":       "googleSearch",
			"code_interpreter": "codeExecution",
			"url_context":      "urlContext",
		}[definition.Hosted.Name]
	}
	if name == "" {
		return nil, chattools.UnsupportedHostedTool(providerName, definition)
	}
	settings := map[string]any{}
	maps.Copy(settings, definition.Hosted.Config)
	return tool{name: settings}, nil
}

func (c *generationConfig) setResponseFormat(format *modality.ResponseFormat) error {
	if format == nil {
		return nil
	}
	c.ResponseMediaType = "application/json"
	if format.Type != "json_schema" {
		return nil
	}
	if format.JSONSchema == nil || len(format.JSONSchema.Schema) == 0 {
		return apierror.InvalidRequest("missing_json_schema", "response_format", "A json_schema response format must include json_schema.schema.")
	}
	c.ResponseSchema = format.JSONSchema.Schema
	return nil
}
