package client

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The hand-written types and the contract schemas they stand for.
var requestTypes = map[string]any{
	"AudioClientEvent":                    AudioClientEvent{},
	"AudioSessionConfig":                  AudioSessionRequest{},
	"CachePurgeRequest":                   CachePurgeRequest{},
	"ChatCompletionRequest":               ChatCompletionRequest{},
	"CreateAPIKeyRequest":                 CreateKeyRequest{},
	"CreateBudgetRequest":                 CreateBudgetRequest{},
	"CreateHardBudgetRequest":             CreateHardBudgetRequest{},
	"CreateMCPBindingRequest":             CreateMCPBindingRequest{},
	"CreatePolicyRequest":                 CreatePolicyRequest{},
	"CreateProjectAPIKeyRequest":          CreateProjectAPIKeyRequest{},
	"CreateProjectRequest":                CreateProjectRequest{},
	"CreateServiceAccountRequest":         CreateServiceAccountRequest{},
	"CreateToolRequest":                   CreateToolRequest{},
	"CreateToolsetRequest":                CreateToolsetRequest{},
	"CreateVirtualKeyRequest":             CreateVirtualKeyRequest{},
	"EmbeddingRequest":                    EmbeddingRequest{},
	"ImageGenerationRequest":              ImageGenerationRequest{},
	"MessagesCompatibilityRequest":        MessagesRequest{},
	"UpdateHardBudgetRequest":             UpdateHardBudgetRequest{},
	"ResponsesCompatibilityRequest":       ResponsesRequest{},
	"SpeechRequest":                       SpeechRequest{},
	"StreamingTranscriptionClientEvent":   StreamingTranscriptionClientEvent{},
	"StreamingTranscriptionSessionConfig": StreamingTranscriptionSessionRequest{},
	"TokenCountRequest":                   TokenCountRequest{},
	"URLFileUpload":                       FileURLUploadRequest{},
	"VideoRequest":                        VideoGenerationRequest{},
}

var responseTypes = map[string]any{
	"APIKey":                            APIKey{},
	"AdminUsageReport":                  AdminUsageReport{},
	"AudioServerEvent":                  AudioServerEvent{},
	"AudioSessionDescriptor":            AudioSession{},
	"AuditEventList":                    AuditEventList{},
	"Budget":                            Budget{},
	"CachePurgeResponse":                CachePurgeResponse{},
	"ChatCompletionChunk":               ChatCompletionChunk{},
	"ChatCompletionResponse":            ChatCompletionResponse{},
	"CreatedProjectAPIKey":              CreatedProjectAPIKey{},
	"CurrentPrincipal":                  CurrentPrincipal{},
	"CurrentProject":                    CurrentProject{},
	"EmbeddingResponse":                 EmbeddingResponse{},
	"FileList":                          FileList{},
	"HardBudget":                        HardBudget{},
	"HardBudgetList":                    HardBudgetList{},
	"ImageResponse":                     ImageResponse{},
	"KeyUsageReport":                    UsageReport{},
	"MCPBinding":                        MCPBinding{},
	"MessagesCompatibilityResponse":     MessagesResponse{},
	"MessagesStreamEvent":               MessagesStreamEvent{},
	"ModelList":                         ModelList{},
	"Policy":                            Policy{},
	"Project":                           Project{},
	"ProjectAPIKeyList":                 ProjectAPIKeyList{},
	"ResponsesCompatibilityResponse":    ResponsesResponse{},
	"ResponsesStreamEvent":              ResponsesStreamEvent{},
	"ServiceAccountList":                ServiceAccountList{},
	"StreamingTranscriptionServerEvent": StreamingTranscriptionEvent{},
	"StreamingTranscriptionSessionDescriptor": StreamingTranscriptionSession{},
	"TokenCountResponse":                      TokenCountResponse{},
	"ToolDefinition":                          ToolDefinitionResponse{},
	"Toolset":                                 Toolset{},
	"TranscriptResponse":                      TranscriptionResponse{},
	"VideoJob":                                VideoJob{},
	"VideoStatus":                             VideoStatus{},
	"VirtualKey":                              VirtualKey{},
}

// The members of the contract that a type leaves out, and why.
var omitted = map[string]string{
	"ChatCompletionRequest.max_completion_tokens": "the same as max_tokens",
	"ChatCompletionRequest.reasoning_effort":      "the same as reasoning.effort",
	"ChatCompletionRequest.safety_identifier":     "the same as user",
	"ChatCompletionRequest.service_tier":          "accepts only names of the default",
	"ChatCompletionRequest.stream_options":        "could only take the usage out of the stream",
	"FilePart.file_data":                          "the same as data",
	"ToolDefinition.name":                         "notation of the Responses format",
	"ToolDefinition.description":                  "notation of the Responses format",
	"ToolDefinition.parameters":                   "notation of the Responses format",
	"ToolDefinition.strict":                       "notation of the Responses format",
	"Usage.prompt_tokens_details":                 "repeats cached_input_tokens",
	"Usage.completion_tokens_details":             "repeats reasoning_tokens",

	"ResponsesRequest.safety_identifier":  "the same as user",
	"ResponsesRequest.service_tier":       "accepts only names of the default",
	"ResponsesRequest.stream_options":     "could only make the stream longer",
	"ResponsesReasoning.generate_summary": "the same as summary",
	"ResponsesTool.function":              "notation of Chat Completions",
	"ResponsesTool.hosted":                "notation of Chat Completions",
	"ResponsesTextFormat.json_schema":     "notation of Chat Completions",
	"ResponsesResponse.store":             "always false",
	"ResponsesResponse.instructions":      "repeats the request",
	"ResponsesResponse.temperature":       "repeats the request",
	"ResponsesResponse.top_p":             "repeats the request",
	"ResponsesResponse.tools":             "repeats the request",
	"ResponsesResponse.tool_choice":       "repeats the request",
	"ResponsesContentItem.logprobs":       "always empty",
	"ResponsesStreamEvent.logprobs":       "always empty",
	"ResponsesStreamEvent.code":           "the stream returns an APIError",
	"ResponsesStreamEvent.message":        "the stream returns an APIError",
	"ResponsesStreamEvent.param":          "the stream returns an APIError",
	"ResponsesStreamEvent.error":          "the stream returns an APIError",
	"MessagesStreamEvent.error":           "the stream returns an APIError",

	"MessagesToolDefinition.allowed_callers": "accepts only the default",

	"AudioSessionChanges.model":                  "cannot change",
	"StreamingTranscriptionSessionChanges.model": "cannot change",
}

// TestTypesMatchTheContract compares the JSON members of the types with the
// contract, including nested objects. The gateway rejects unknown request
// members, so a request type must not have any that the contract lacks.
func TestTypesMatchTheContract(t *testing.T) {
	t.Parallel()
	contract := loadContract(t)
	compareAll := func(types map[string]any, strict bool) {
		for name, value := range types {
			schema := contract.schemas[name]
			if len(contract.properties(schema)) == 0 {
				t.Errorf("the contract has no schema %s with properties", name)
			}
			contract.compare(t, name, reflect.TypeOf(value), schema, strict)
		}
	}
	compareAll(requestTypes, true)
	compareAll(responseTypes, false)
	for member := range omitted {
		if !contract.left[member] {
			t.Errorf("%s is not left out", member)
		}
	}
}

type contract struct {
	schemas map[string]any
	left    map[string]bool // the omitted members that were looked for
}

func loadContract(t *testing.T) contract {
	t.Helper()
	schemas := map[string]any{}
	for _, name := range []string{"asyncapi", "openapi"} { // The first one repeats a schema of the second in short.
		data, err := os.ReadFile(filepath.Join("..", "..", "spec", name, "polaris.v1.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Components struct {
				Schemas map[string]any `yaml:"schemas"`
			} `yaml:"components"`
		}
		if err := yaml.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		maps.Copy(schemas, document.Components.Schemas)
	}
	return contract{schemas: schemas, left: map[string]bool{}}
}

func (c contract) compare(t *testing.T, path string, goType reflect.Type, schema any, strict bool) {
	t.Helper()
	for goType.Kind() == reflect.Pointer {
		goType = goType.Elem()
	}
	if goType == reflect.TypeFor[MessageContent]() {
		goType = reflect.TypeFor[[]ContentPart]()
	}
	if goType.Kind() == reflect.Slice && goType != reflect.TypeFor[json.RawMessage]() {
		c.compare(t, path+"[]", goType.Elem(), c.items(schema), strict)
		return
	}
	properties := c.properties(schema)
	if goType.Kind() != reflect.Struct || goType == reflect.TypeFor[time.Time]() || len(properties) == 0 {
		return
	}
	members := map[string]reflect.Type{}
	for field := range goType.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "-" && name != "" {
			members[name] = field.Type
		}
	}
	for name, property := range properties {
		member, ok := members[name]
		switch key := goType.Name() + "." + name; {
		case ok:
			c.compare(t, path+"."+name, member, property, strict)
		case omitted[key] != "":
			c.left[key] = true
		case strict && c.fixed(property): // nothing to choose
		default:
			t.Errorf("%s: %s has no member %q", path, goType.Name(), name)
		}
	}
	for name := range members {
		if _, ok := properties[name]; strict && !ok {
			t.Errorf("%s: the contract has no member %q of %s", path, name, goType.Name())
		}
	}
}

// resolve follows references to the schema itself.
func (c contract) resolve(schema any) map[string]any {
	object, _ := schema.(map[string]any)
	reference, ok := object["$ref"].(string)
	if !ok {
		return object
	}
	return c.resolve(c.schemas[reference[strings.LastIndex(reference, "/")+1:]])
}

// fixed reports whether a schema permits only one value.
func (c contract) fixed(schema any) bool {
	object := c.resolve(schema)
	_, constant := object["const"]
	return constant || object["maxItems"] == 0 || object["maxProperties"] == 0
}

func (c contract) items(schema any) any {
	for _, variant := range c.variants(schema) {
		if items, ok := variant["items"]; ok {
			return items
		}
	}
	return nil
}

func (c contract) properties(schema any) map[string]any {
	properties := map[string]any{}
	for _, variant := range c.variants(schema) {
		if own, ok := variant["properties"].(map[string]any); ok {
			maps.Copy(properties, own)
		}
	}
	return properties
}

// variants returns the schema and all parts it is combined from.
func (c contract) variants(schema any) []map[string]any {
	object := c.resolve(schema)
	variants := []map[string]any{object}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		parts, _ := object[keyword].([]any)
		for _, part := range parts {
			variants = slices.Concat(variants, c.variants(part))
		}
	}
	return variants
}
