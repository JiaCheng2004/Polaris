package contract_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

var openAPIMethods = map[string]struct{}{
	http.MethodGet:     {},
	http.MethodPost:    {},
	http.MethodPut:     {},
	http.MethodPatch:   {},
	http.MethodDelete:  {},
	http.MethodHead:    {},
	http.MethodOptions: {},
	http.MethodTrace:   {},
}

type openAPIDocument struct {
	OpenAPI    string                    `yaml:"openapi"`
	Info       map[string]any            `yaml:"info"`
	Paths      map[string]map[string]any `yaml:"paths"`
	Security   []map[string][]string     `yaml:"security"`
	Components openAPIComponents         `yaml:"components"`
}

type openAPIComponents struct {
	Schemas         map[string]any `yaml:"schemas"`
	SecuritySchemes map[string]any `yaml:"securitySchemes"`
}

type asyncAPIDocument struct {
	AsyncAPI   string                    `yaml:"asyncapi"`
	Channels   map[string]map[string]any `yaml:"channels"`
	Operations map[string]map[string]any `yaml:"operations"`
	Components map[string]any            `yaml:"components"`
}

type contractEngine struct {
	engine  *gin.Engine
	handler http.Handler // the engine, held against the OpenAPI document
	store   store.Store
}

type contractOptions struct {
	openAIBaseURL       string
	authMode            config.AuthMode
	bootstrapAdminKey   string
	controlPlaneEnabled bool
}

type contractProjectAuthenticator struct{}

func (contractProjectAuthenticator) Authenticate(context.Context, string) (identity.Principal, error) {
	return identity.Principal{
		ID:             "contract-principal",
		OrganizationID: "contract-organization",
		ProjectID:      "contract-project",
		CredentialID:   "contract-credential",
		Kind:           identity.PrincipalServiceAccount,
		TokenSource:    "api_key",
		Actions:        identity.AllActions(),
	}, nil
}

func (contractProjectAuthenticator) RecordCredentialUsed(context.Context, identity.Principal) error {
	return nil
}

func init() {
	gin.SetMode(gin.ReleaseMode)
}

func TestOpenAPIContractParsesAndDefinesSharedSchemas(t *testing.T) {
	doc := loadOpenAPI(t)
	if !strings.HasPrefix(doc.OpenAPI, "3.1.") {
		t.Fatalf("expected OpenAPI 3.1.x, got %q", doc.OpenAPI)
	}
	if len(doc.Paths) == 0 {
		t.Fatal("expected OpenAPI paths")
	}

	requiredSchemas := []string{
		"ErrorEnvelope",
		"InteractionRequest",
		"InteractionResponse",
		"CanonicalEvent",
		"CanonicalItem",
		"CanonicalContentPart",
		"CanonicalUsageReport",
		"TranslationPlan",
		"RoutingOptions",
		"ChatCompletionResponse",
		"VideoJob",
		"AudioSessionDescriptor",
		"CurrentProject",
		"CreateServiceAccountRequest",
		"ServiceAccount",
		"CreateProjectAPIKeyRequest",
		"CreatedProjectAPIKey",
		"ProjectAPIKey",
		"CreateHardBudgetRequest",
		"HardBudget",
		"Project",
		"ChatCompletionRequest",
		"EmbeddingRequest",
		"EmbeddingResponse",
		"TokenCountRequest",
		"TokenCountResponse",
		"ImageGenerationRequest",
		"ImageResponse",
		"SpeechRequest",
		"VideoRequest",
	}
	for _, schema := range requiredSchemas {
		if _, ok := doc.Components.Schemas[schema]; !ok {
			t.Fatalf("missing OpenAPI schema %q", schema)
		}
	}
}

func TestOpenAPIContractCoreEndpointsAreTyped(t *testing.T) {
	doc := loadOpenAPI(t)

	if _, ok := doc.Components.SecuritySchemes["apiKeyBearer"]; !ok {
		t.Fatal("missing securitySchemes.apiKeyBearer")
	}
	if len(doc.Security) == 0 {
		t.Fatal("missing top-level security requirement")
	}

	// operationId -> the concrete request-body schema it must reference.
	typedRequests := map[string]string{
		"createInteraction":                           "InteractionRequest",
		"createChatCompletionCompatibilityProjection": "ChatCompletionRequest",
		"createEmbeddings":                            "EmbeddingRequest",
		"countConversationTokens":                     "TokenCountRequest",
		"generateImages":                              "ImageGenerationRequest",
		"synthesizeSpeech":                            "SpeechRequest",
		"createVideoJob":                              "VideoRequest",
	}
	found := map[string]bool{}
	for _, methods := range doc.Paths {
		for _, op := range methods {
			opMap, ok := op.(map[string]any)
			if !ok {
				continue
			}
			id, _ := opMap["operationId"].(string)
			want, tracked := typedRequests[id]
			if !tracked {
				continue
			}
			found[id] = true
			ref := requestBodySchemaRef(opMap)
			if ref == "" {
				t.Errorf("operation %q has no request-body schema $ref (still a generic placeholder?)", id)
				continue
			}
			if !strings.HasSuffix(ref, "/schemas/"+want) {
				t.Errorf("operation %q request body = %q, want a $ref to schemas/%s", id, ref, want)
			}
		}
	}
	for id := range typedRequests {
		if !found[id] {
			t.Errorf("operation %q not found in the spec", id)
		}
	}
}

func TestOpenAPICanonicalSchemasMatchProtocolJSONFields(t *testing.T) {
	doc := loadOpenAPI(t)
	types := map[string]reflect.Type{
		"InteractionRequest":        reflect.TypeFor[protocolv1.InteractionRequest](),
		"InteractionResponse":       reflect.TypeFor[protocolv1.InteractionResponse](),
		"IncompleteDetails":         reflect.TypeFor[protocolv1.IncompleteDetails](),
		"ExecutionPolicy":           reflect.TypeFor[protocolv1.ExecutionPolicy](),
		"LossPolicy":                reflect.TypeFor[protocolv1.LossPolicy](),
		"GenerationOptions":         reflect.TypeFor[protocolv1.GenerationOptions](),
		"CanonicalReasoningOptions": reflect.TypeFor[protocolv1.ReasoningOptions](),
		"OutputSpec":                reflect.TypeFor[protocolv1.OutputSpec](),
		"TextOutputSpec":            reflect.TypeFor[protocolv1.TextOutputSpec](),
		"ImageOutputSpec":           reflect.TypeFor[protocolv1.ImageOutputSpec](),
		"AudioOutputSpec":           reflect.TypeFor[protocolv1.AudioOutputSpec](),
		"VideoOutputSpec":           reflect.TypeFor[protocolv1.VideoOutputSpec](),
		"CanonicalItem":             reflect.TypeFor[protocolv1.Item](),
		"CanonicalMessage":          reflect.TypeFor[protocolv1.Message](),
		"CanonicalContentPart":      reflect.TypeFor[protocolv1.ContentPart](),
		"BlobRef":                   reflect.TypeFor[protocolv1.BlobRef](),
		"FunctionCall":              reflect.TypeFor[protocolv1.FunctionCall](),
		"FunctionResult":            reflect.TypeFor[protocolv1.FunctionResult](),
		"ToolDescriptor":            reflect.TypeFor[protocolv1.ToolDescriptor](),
		"MCPListTools":              reflect.TypeFor[protocolv1.MCPListTools](),
		"MCPApprovalRequest":        reflect.TypeFor[protocolv1.MCPApprovalRequest](),
		"MCPApprovalResponse":       reflect.TypeFor[protocolv1.MCPApprovalResponse](),
		"MCPCall":                   reflect.TypeFor[protocolv1.MCPCall](),
		"HostedToolCall":            reflect.TypeFor[protocolv1.HostedToolCall](),
		"HostedToolResult":          reflect.TypeFor[protocolv1.HostedToolResult](),
		"ComputerAction":            reflect.TypeFor[protocolv1.ComputerAction](),
		"ComputerResult":            reflect.TypeFor[protocolv1.ComputerResult](),
		"CodeExecution":             reflect.TypeFor[protocolv1.CodeExecution](),
		"CodeResult":                reflect.TypeFor[protocolv1.CodeResult](),
		"ProviderExtension":         reflect.TypeFor[protocolv1.ProviderExtension](),
		"CanonicalTool":             reflect.TypeFor[protocolv1.Tool](),
		"ToolChoice":                reflect.TypeFor[protocolv1.ToolChoice](),
		"Continuation":              reflect.TypeFor[protocolv1.Continuation](),
		"ProtocolWarning":           reflect.TypeFor[protocolv1.Warning](),
		"ProtocolError":             reflect.TypeFor[protocolv1.ProtocolError](),
		"CanonicalUsageReport":      reflect.TypeFor[protocolv1.UsageReport](),
		"UsageRecord":               reflect.TypeFor[protocolv1.UsageRecord](),
		"CostReport":                reflect.TypeFor[protocolv1.CostReport](),
		"CostLineItem":              reflect.TypeFor[protocolv1.CostLineItem](),
		"CanonicalEvent":            reflect.TypeFor[protocolv1.Event](),
		"InteractionState":          reflect.TypeFor[protocolv1.InteractionState](),
		"BlobDelta":                 reflect.TypeFor[protocolv1.BlobDelta](),
		"UnsupportedFeature":        reflect.TypeFor[protocolv1.UnsupportedFeature](),
		"ProjectionLoss":            reflect.TypeFor[protocolv1.ProjectionLoss](),
		"TranslationPlan":           reflect.TypeFor[protocolv1.TranslationPlan](),
	}
	for schema, goType := range types {
		got := schemaPropertyNames(t, doc, schema)
		want := jsonFieldNames(goType)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("schema %s fields = %v, protocol %s fields = %v", schema, got, goType.Name(), want)
		}
	}
}

func TestOpenAPICanonicalEnumsMatchProtocol(t *testing.T) {
	doc := loadOpenAPI(t)
	assertSchemaEnum(t, doc, "InteractionStatus", []string{
		string(protocolv1.InteractionStatusCreated), string(protocolv1.InteractionStatusQueued),
		string(protocolv1.InteractionStatusInProgress), string(protocolv1.InteractionStatusRequiresAction),
		string(protocolv1.InteractionStatusCompleted), string(protocolv1.InteractionStatusIncomplete),
		string(protocolv1.InteractionStatusFailed), string(protocolv1.InteractionStatusCancelled),
	})
	assertSchemaEnum(t, doc, "CanonicalEventType", canonicalEventTypes())
	assertOpenAPIDiscriminatorValues(t, doc, "CanonicalItem", "type", []string{
		string(protocolv1.ItemTypeMessage), string(protocolv1.ItemTypeFunctionCall),
		string(protocolv1.ItemTypeFunctionResult), string(protocolv1.ItemTypeMCPListTools),
		string(protocolv1.ItemTypeMCPApprovalRequest), string(protocolv1.ItemTypeMCPApprovalResponse),
		string(protocolv1.ItemTypeMCPCall), string(protocolv1.ItemTypeHostedToolCall),
		string(protocolv1.ItemTypeHostedToolResult), string(protocolv1.ItemTypeComputerAction),
		string(protocolv1.ItemTypeComputerResult), string(protocolv1.ItemTypeCodeExecution),
		string(protocolv1.ItemTypeCodeResult), string(protocolv1.ItemTypeProviderExtension),
	})
	assertOpenAPIDiscriminatorValues(t, doc, "CanonicalContentPart", "type", []string{
		string(protocolv1.ContentTypeInputText), string(protocolv1.ContentTypeOutputText),
		string(protocolv1.ContentTypeRefusal), string(protocolv1.ContentTypeInputImage),
		string(protocolv1.ContentTypeOutputImage), string(protocolv1.ContentTypeInputAudio),
		string(protocolv1.ContentTypeOutputAudio), string(protocolv1.ContentTypeInputVideo),
		string(protocolv1.ContentTypeOutputVideo), string(protocolv1.ContentTypeInputFile),
		string(protocolv1.ContentTypeReasoningSummary), string(protocolv1.ContentTypeCitation),
		string(protocolv1.ContentTypeAnnotation), string(protocolv1.ContentTypeSafetyResult),
		string(protocolv1.ContentTypeProviderExtension),
	})
	assertOpenAPIDiscriminatorValues(t, doc, "BlobRef", "source", []string{
		string(protocolv1.BlobSourceFile), string(protocolv1.BlobSourceInline),
		string(protocolv1.BlobSourceURL), string(protocolv1.BlobSourceProviderFile),
	})
	assertOpenAPIDiscriminatorValues(t, doc, "CanonicalTool", "type", []string{
		string(protocolv1.ToolTypeFunction), string(protocolv1.ToolTypeMCP), string(protocolv1.ToolTypeProvider),
	})
}

func TestOpenAPIModalitySchemasMatchRuntimeJSONFields(t *testing.T) {
	doc := loadOpenAPI(t)
	types := map[string]reflect.Type{
		"RoutingOptions":                          reflect.TypeFor[modality.RoutingOptions](),
		"ChatCompletionResponse":                  reflect.TypeFor[modality.ChatResponse](),
		"ChatCompletionChunk":                     reflect.TypeFor[modality.ChatChunk](),
		"EmbeddingRequest":                        reflect.TypeFor[modality.EmbedRequest](),
		"EmbeddingResponse":                       reflect.TypeFor[modality.EmbedResponse](),
		"ImageGenerationRequest":                  reflect.TypeFor[modality.ImageRequest](),
		"ImageResponse":                           reflect.TypeFor[modality.ImageResponse](),
		"VideoRequest":                            reflect.TypeFor[modality.VideoRequest](),
		"VideoJob":                                reflect.TypeFor[modality.VideoJob](),
		"VideoStatus":                             reflect.TypeFor[modality.VideoStatus](),
		"SpeechRequest":                           reflect.TypeFor[modality.TTSRequest](),
		"TranscriptResponse":                      reflect.TypeFor[modality.TranscriptResponse](),
		"AudioSessionConfig":                      reflect.TypeFor[modality.AudioSessionConfig](),
		"AudioSessionDescriptor":                  reflect.TypeFor[modality.AudioSessionDescriptor](),
		"StreamingTranscriptionSessionConfig":     reflect.TypeFor[modality.StreamingTranscriptionSessionConfig](),
		"StreamingTranscriptionSessionDescriptor": reflect.TypeFor[modality.StreamingTranscriptionSessionDescriptor](),
		"TokenCountResponse":                      reflect.TypeFor[modality.TokenCountResponse](),
	}
	for schema, goType := range types {
		got := schemaPropertyNames(t, doc, schema)
		want := jsonFieldNames(goType)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("schema %s fields = %v, runtime %s fields = %v", schema, got, goType.Name(), want)
		}
	}
}

func canonicalEventTypes() []string {
	return []string{
		string(protocolv1.EventInteractionCreated), string(protocolv1.EventInteractionQueued),
		string(protocolv1.EventInteractionInProgress), string(protocolv1.EventInteractionRequiresAction),
		string(protocolv1.EventInteractionCompleted), string(protocolv1.EventInteractionIncomplete),
		string(protocolv1.EventInteractionFailed), string(protocolv1.EventInteractionCancelled),
		string(protocolv1.EventOutputItemAdded), string(protocolv1.EventOutputItemCompleted),
		string(protocolv1.EventContentPartAdded), string(protocolv1.EventContentPartCompleted),
		string(protocolv1.EventTextDelta), string(protocolv1.EventRefusalDelta),
		string(protocolv1.EventReasoningSummaryDelta), string(protocolv1.EventFunctionArgumentsDelta),
		string(protocolv1.EventAudioDelta), string(protocolv1.EventMCPToolsListed),
		string(protocolv1.EventMCPApprovalRequested), string(protocolv1.EventMCPApprovalResolved),
		string(protocolv1.EventMCPCallStarted), string(protocolv1.EventMCPCallCompleted),
		string(protocolv1.EventMCPCallFailed), string(protocolv1.EventContinuationUpdated),
		string(protocolv1.EventUsageDelta), string(protocolv1.EventUsageFinal),
		string(protocolv1.EventWarning), string(protocolv1.EventProviderExtension), string(protocolv1.EventError),
	}
}

func TestAsyncAPIContractAndWebSocketEnums(t *testing.T) {
	doc := loadAsyncAPI(t)
	if !strings.HasPrefix(doc.AsyncAPI, "3.") {
		t.Fatalf("expected AsyncAPI 3.x, got %q", doc.AsyncAPI)
	}
	for _, channel := range []string{"canonicalInteractionEvents", "realtimeAudioSession", "streamingTranscriptionSession"} {
		if _, ok := doc.Channels[channel]; !ok {
			t.Errorf("missing AsyncAPI channel %q", channel)
		}
	}
	if len(doc.Operations) != 5 {
		t.Errorf("AsyncAPI operations = %d, want 5", len(doc.Operations))
	}
	schemas, ok := doc.Components["schemas"].(map[string]any)
	if !ok {
		t.Fatal("AsyncAPI components.schemas is missing")
	}
	eventSchema, ok := schemas["CanonicalEvent"].(map[string]any)
	if !ok {
		t.Fatal("AsyncAPI CanonicalEvent schema is missing")
	}
	eventProperties, ok := eventSchema["properties"].(map[string]any)
	if !ok {
		t.Fatal("AsyncAPI CanonicalEvent properties are missing")
	}
	gotFields := make([]string, 0, len(eventProperties))
	for name := range eventProperties {
		gotFields = append(gotFields, name)
	}
	sort.Strings(gotFields)
	if want := jsonFieldNames(reflect.TypeFor[protocolv1.Event]()); !reflect.DeepEqual(gotFields, want) {
		t.Errorf("AsyncAPI CanonicalEvent fields = %v, protocol fields = %v", gotFields, want)
	}
	assertNestedEnum(t, doc.Components, []string{"schemas", "CanonicalEvent", "properties", "type", "enum"}, canonicalEventTypes())
	assertAsyncDiscriminatorValues(t, doc, "AudioClientEvent", []string{
		modality.AudioClientEventSessionUpdate, modality.AudioClientEventInputAudioAppend,
		modality.AudioClientEventInputAudioCommit, modality.AudioClientEventInputText,
		modality.AudioClientEventResponseCreate, modality.AudioClientEventResponseCancel,
		modality.AudioClientEventSessionClose,
	})
	assertAsyncDiscriminatorValues(t, doc, "AudioServerEvent", []string{
		modality.AudioServerEventSessionCreated, modality.AudioServerEventSessionUpdated,
		modality.AudioServerEventInputAudioCommitted, modality.AudioServerEventResponseAudioDelta,
		modality.AudioServerEventResponseAudioDone, modality.AudioServerEventResponseTranscriptDelta,
		modality.AudioServerEventResponseTranscriptDone, modality.AudioServerEventResponseTextDelta,
		modality.AudioServerEventResponseTextDone, modality.AudioServerEventResponseCreated,
		modality.AudioServerEventResponseCompleted,
		modality.AudioServerEventError,
	})
	assertAsyncDiscriminatorValues(t, doc, "StreamingTranscriptionServerEvent", []string{
		modality.StreamingTranscriptionServerEventSessionCreated,
		modality.StreamingTranscriptionServerEventSessionUpdated,
		modality.StreamingTranscriptionServerEventInputAudioCommitted,
		modality.StreamingTranscriptionServerEventTranscriptDelta,
		modality.StreamingTranscriptionServerEventTranscriptSegment,
		modality.StreamingTranscriptionServerEventTranscriptCompleted,
		modality.StreamingTranscriptionServerEventError,
	})
	assertAsyncDiscriminatorValues(t, doc, "StreamingTranscriptionClientEvent", []string{
		modality.StreamingTranscriptionClientEventSessionUpdate,
		modality.StreamingTranscriptionClientEventInputAudioAppend,
		modality.StreamingTranscriptionClientEventInputAudioCommit,
		modality.StreamingTranscriptionClientEventSessionClose,
	})
	asyncTypes := map[string]reflect.Type{
		"AudioResponseConfig":               reflect.TypeFor[modality.AudioResponseConfig](),
		"AudioClientEvent":                  reflect.TypeFor[modality.AudioClientEvent](),
		"AudioServerEvent":                  reflect.TypeFor[modality.AudioServerEvent](),
		"AudioUsage":                        reflect.TypeFor[modality.AudioUsage](),
		"AudioError":                        reflect.TypeFor[modality.AudioError](),
		"StreamingTranscriptionClientEvent": reflect.TypeFor[modality.StreamingTranscriptionClientEvent](),
		"StreamingTranscriptionServerEvent": reflect.TypeFor[modality.StreamingTranscriptionServerEvent](),
		"StreamingTranscriptSegment":        reflect.TypeFor[modality.TranscriptSegment](),
	}
	for schema, goType := range asyncTypes {
		got := asyncSchemaPropertyNames(t, doc, schema)
		want := jsonFieldNames(goType)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("AsyncAPI schema %s fields = %v, runtime %s fields = %v", schema, got, goType.Name(), want)
		}
	}
}

func TestContractReferencesResolve(t *testing.T) {
	root := repoRoot(t)
	openAPIPath := filepath.Join(root, "spec", "openapi", "polaris.v1.yaml")
	asyncAPIPath := filepath.Join(root, "spec", "asyncapi", "polaris.v1.yaml")
	for _, path := range []string{openAPIPath, asyncAPIPath} {
		doc := loadYAMLMap(t, path)
		validateRefs(t, path, doc, map[string]map[string]any{path: doc})
	}
}

func TestCompatibilityOperationsAreExplicitlyDeprecated(t *testing.T) {
	doc := loadOpenAPI(t)
	requestSchemas := map[string]string{
		"/v1/chat/completions": "ChatCompletionRequest",
		"/v1/responses":        "ResponsesCompatibilityRequest",
		"/v1/messages":         "MessagesCompatibilityRequest",
	}
	for path, requestSchema := range requestSchemas {
		op, ok := doc.Paths[path]["post"].(map[string]any)
		if !ok {
			t.Fatalf("missing POST %s", path)
		}
		if deprecated, _ := op["deprecated"].(bool); !deprecated {
			t.Errorf("POST %s is not marked deprecated", path)
		}
		if projection, _ := op["x-polaris-projection"].(string); projection == "" {
			t.Errorf("POST %s lacks x-polaris-projection", path)
		}
		responses, _ := op["responses"].(map[string]any)
		projectionResponse, _ := responses["422"].(map[string]any)
		if ref, _ := projectionResponse["$ref"].(string); ref != "#/components/responses/CompatibilityProjectionRejected" {
			t.Errorf("POST %s 422 response = %q, want CompatibilityProjectionRejected", path, ref)
		}
		schema, _ := doc.Components.Schemas[requestSchema].(map[string]any)
		if additional, exists := schema["additionalProperties"]; !exists || additional != false {
			t.Errorf("compatibility request schema %s must reject unknown top-level fields", requestSchema)
		}
	}
}

func TestCompatibilityProjectionErrorsAreMachineReadable(t *testing.T) {
	contract := newContractEngine(t, contractOptions{})
	tests := []struct {
		path   string
		source string
		body   string
	}{
		{
			path:   "/v1/chat/completions",
			source: "openai.chat.completions",
			body:   `{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"hello"}],"max_tokens":256,"unsupported_contract_field":true}`,
		},
		{
			path:   "/v1/responses",
			source: "openai.responses",
			body:   `{"model":"openai/gpt-6.2-sol","input":"hello","unsupported_contract_field":true}`,
		},
		{
			path:   "/v1/messages",
			source: "anthropic.messages",
			body:   `{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"hello"}],"max_tokens":256,"unsupported_contract_field":true}`,
		},
	}
	for _, test := range tests {
		t.Run(test.source, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			contract.handler.ServeHTTP(res, req)
			assertStatus(t, res, http.StatusUnprocessableEntity)

			var envelope struct {
				Error struct {
					Code    string `json:"code"`
					Details struct {
						TranslationPlan struct {
							Source   string                          `json:"source"`
							Target   string                          `json:"target"`
							Rejected []protocolv1.UnsupportedFeature `json:"rejected"`
						} `json:"translation_plan"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode compatibility projection error: %v", err)
			}
			if envelope.Error.Code != "compatibility_projection_not_supported" {
				t.Errorf("error code = %q", envelope.Error.Code)
			}
			plan := envelope.Error.Details.TranslationPlan
			if plan.Source != test.source || plan.Target != "polaris.interactions.v1" {
				t.Errorf("translation plan = %s -> %s", plan.Source, plan.Target)
			}
			if len(plan.Rejected) != 1 || plan.Rejected[0].Path != "request.unsupported_contract_field" {
				t.Errorf("translation plan rejected features = %#v", plan.Rejected)
			}
		})
	}
}

func TestCanonicalProjectionErrorsUseStableProtocolIdentifiers(t *testing.T) {
	contract := newContractEngine(t, contractOptions{})
	body := `{
		"protocol_version":"v1",
		"model":"openai/gpt-6.2-sol",
		"input":[{
			"id":"msg_contract",
			"type":"message",
			"message":{"role":"user","content":[{"type":"input_text","text":"hello"}]}
		}],
		"output":{"modalities":["text"]},
		"execution":{"allow_experimental":true}
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	contract.handler.ServeHTTP(res, req)
	assertStatus(t, res, http.StatusUnprocessableEntity)

	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				TranslationPlan protocolv1.TranslationPlan `json:"translation_plan"`
				LossPolicy      protocolv1.LossPolicy      `json:"loss_policy"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode canonical projection error: %v", err)
	}
	if envelope.Error.Code != "interaction_projection_not_supported" {
		t.Errorf("error code = %q", envelope.Error.Code)
	}
	plan := envelope.Error.Details.TranslationPlan
	if plan.Source != "polaris.interactions.v1" || plan.Target != "polaris.chat.normalized.v1" {
		t.Errorf("translation plan = %s -> %s", plan.Source, plan.Target)
	}
	if len(plan.Rejected) != 1 || plan.Rejected[0].Code != "experimental_admission_unavailable" {
		t.Errorf("translation plan rejected features = %#v", plan.Rejected)
	}
}

func TestControlPlaneProfilesAreExplicit(t *testing.T) {
	doc := loadOpenAPI(t)
	for _, path := range []string{"/v1/project", "/v1/service-accounts", "/v1/service-accounts/{id}", "/v1/api-keys", "/v1/api-keys/{id}"} {
		pathItem := doc.Paths[path]
		for method, raw := range pathItem {
			if _, isMethod := openAPIMethods[strings.ToUpper(method)]; !isMethod {
				continue
			}
			op, _ := raw.(map[string]any)
			if profile, _ := op["x-polaris-profile"].(string); profile != "production" {
				t.Errorf("%s %s profile = %q, want production", strings.ToUpper(method), path, profile)
			}
		}
	}
	for _, path := range []string{"/v1/keys", "/v1/keys/{id}", "/v1/projects", "/v1/virtual_keys", "/v1/virtual_keys/{id}", "/v1/policies", "/v1/tools", "/v1/toolsets", "/v1/mcp/bindings"} {
		pathItem := doc.Paths[path]
		if profile, _ := pathItem["x-polaris-profile"].(string); profile != "evaluation" {
			t.Errorf("path %s profile = %q, want evaluation", path, profile)
		}
		for method, raw := range pathItem {
			if _, isMethod := openAPIMethods[strings.ToUpper(method)]; !isMethod {
				continue
			}
			op, _ := raw.(map[string]any)
			if deprecated, _ := op["deprecated"].(bool); !deprecated {
				t.Errorf("evaluation operation %s %s is not deprecated", strings.ToUpper(method), path)
			}
		}
	}
	budget := doc.Paths["/v1/budgets"]
	variants, ok := budget["x-polaris-profile-variants"].([]any)
	if !ok || !reflect.DeepEqual(stringValues(variants), []string{"production", "evaluation"}) {
		t.Errorf("/v1/budgets profile variants = %v", variants)
	}
}

func TestExcludedSurfacesAreAbsentFromContracts(t *testing.T) {
	doc := loadOpenAPI(t)
	for path := range doc.Paths {
		for _, excluded := range []string{"batch", "translation", "music", "podcast", "notes", "interpreting", "materialize", "/voices"} {
			if strings.Contains(path, excluded) {
				t.Errorf("excluded surface %q remains in OpenAPI path %q", excluded, path)
			}
		}
	}
}

// requestBodySchemaRef returns the application/json request-body schema $ref for
// an operation, or "" if absent or inlined.
func requestBodySchemaRef(op map[string]any) string {
	body, ok := op["requestBody"].(map[string]any)
	if !ok {
		return ""
	}
	content, ok := body["content"].(map[string]any)
	if !ok {
		return ""
	}
	appJSON, ok := content["application/json"].(map[string]any)
	if !ok {
		return ""
	}
	schema, ok := appJSON["schema"].(map[string]any)
	if !ok {
		return ""
	}
	ref, _ := schema["$ref"].(string)
	return ref
}

func jsonFieldNames(typ reflect.Type) []string {
	names := make([]string, 0, typ.NumField())
	for field := range typ.Fields() {
		tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		names = append(names, tag)
	}
	sort.Strings(names)
	return names
}

func schemaPropertyNames(t *testing.T, doc openAPIDocument, schema string) []string {
	t.Helper()
	value, ok := doc.Components.Schemas[schema]
	if !ok {
		t.Fatalf("missing schema %q", schema)
	}
	names := map[string]struct{}{}
	var collect func(any)
	collect = func(raw any) {
		node, ok := raw.(map[string]any)
		if !ok {
			return
		}
		if ref, _ := node["$ref"].(string); strings.HasPrefix(ref, "#/components/schemas/") {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			collect(doc.Components.Schemas[name])
			return
		}
		if properties, ok := node["properties"].(map[string]any); ok {
			for name := range properties {
				names[name] = struct{}{}
			}
		}
		for _, keyword := range []string{"oneOf", "allOf", "anyOf"} {
			variants, _ := node[keyword].([]any)
			for _, variant := range variants {
				collect(variant)
			}
		}
	}
	collect(value)
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func assertSchemaEnum(t *testing.T, doc openAPIDocument, schema string, want []string) {
	t.Helper()
	node, ok := doc.Components.Schemas[schema].(map[string]any)
	if !ok {
		t.Fatalf("schema %q is not an object", schema)
	}
	raw, ok := node["enum"].([]any)
	if !ok {
		t.Fatalf("schema %q has no enum", schema)
	}
	got := stringValues(raw)
	sort.Strings(got)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("schema %s enum = %v, want %v", schema, got, want)
	}
}

func assertOpenAPIDiscriminatorValues(t *testing.T, doc openAPIDocument, schemaName, property string, want []string) {
	t.Helper()
	schema, ok := doc.Components.Schemas[schemaName].(map[string]any)
	if !ok {
		t.Fatalf("OpenAPI schema %q is missing", schemaName)
	}
	variants, ok := schema["oneOf"].([]any)
	if !ok {
		t.Fatalf("OpenAPI schema %q has no oneOf", schemaName)
	}
	got := make([]string, 0, len(variants))
	for _, raw := range variants {
		variant, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		resolved := resolveOpenAPISchema(t, doc, variant)
		properties, _ := resolved["properties"].(map[string]any)
		discriminator, _ := properties[property].(map[string]any)
		value, _ := discriminator["const"].(string)
		if value == "" {
			t.Errorf("OpenAPI schema %s variant has no string const for %s", schemaName, property)
			continue
		}
		got = append(got, value)
	}
	sort.Strings(got)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("OpenAPI schema %s discriminator values = %v, want %v", schemaName, got, want)
	}
}

func resolveOpenAPISchema(t *testing.T, doc openAPIDocument, schema map[string]any) map[string]any {
	t.Helper()
	seen := map[string]struct{}{}
	for {
		ref, _ := schema["$ref"].(string)
		if !strings.HasPrefix(ref, "#/components/schemas/") {
			return schema
		}
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if _, duplicate := seen[name]; duplicate {
			t.Fatalf("cycle while resolving OpenAPI schema %q", name)
		}
		seen[name] = struct{}{}
		resolved, ok := doc.Components.Schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("OpenAPI schema reference %q is missing", name)
		}
		schema = resolved
	}
}

func assertNestedEnum(t *testing.T, root map[string]any, path []string, want []string) {
	t.Helper()
	var current any = root
	for _, segment := range path {
		node, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("AsyncAPI path %s is not an object", strings.Join(path, "."))
		}
		current, ok = node[segment]
		if !ok {
			t.Fatalf("AsyncAPI path %s is missing %q", strings.Join(path, "."), segment)
		}
	}
	raw, ok := current.([]any)
	if !ok {
		t.Fatalf("AsyncAPI path %s is not an array", strings.Join(path, "."))
	}
	got := stringValues(raw)
	sort.Strings(got)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AsyncAPI path %s = %v, want %v", strings.Join(path, "."), got, want)
	}
}

func assertAsyncDiscriminatorValues(t *testing.T, doc asyncAPIDocument, schemaName string, want []string) {
	t.Helper()
	schemas, ok := doc.Components["schemas"].(map[string]any)
	if !ok {
		t.Fatal("AsyncAPI components.schemas is missing")
	}
	schema, ok := schemas[schemaName].(map[string]any)
	if !ok {
		t.Fatalf("AsyncAPI schema %q is missing", schemaName)
	}
	variants, ok := schema["oneOf"].([]any)
	if !ok {
		t.Fatalf("AsyncAPI schema %q has no oneOf", schemaName)
	}
	got := make([]string, 0, len(variants))
	for _, raw := range variants {
		variant, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := variant["$ref"].(string)
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		resolved, ok := schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("AsyncAPI schema %q references missing schema %q", schemaName, name)
		}
		properties, _ := resolved["properties"].(map[string]any)
		typeSchema, _ := properties["type"].(map[string]any)
		value, _ := typeSchema["const"].(string)
		if value != "" {
			got = append(got, value)
		}
	}
	sort.Strings(got)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AsyncAPI schema %s discriminator values = %v, want %v", schemaName, got, want)
	}
}

func asyncSchemaPropertyNames(t *testing.T, doc asyncAPIDocument, schemaName string) []string {
	t.Helper()
	schemas, ok := doc.Components["schemas"].(map[string]any)
	if !ok {
		t.Fatal("AsyncAPI components.schemas is missing")
	}
	names := map[string]struct{}{}
	seen := map[string]struct{}{}
	var collect func(any)
	collect = func(raw any) {
		node, ok := raw.(map[string]any)
		if !ok {
			return
		}
		if ref, _ := node["$ref"].(string); strings.HasPrefix(ref, "#/components/schemas/") {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			if _, visited := seen[name]; visited {
				return
			}
			seen[name] = struct{}{}
			collect(schemas[name])
			return
		}
		if properties, ok := node["properties"].(map[string]any); ok {
			for name := range properties {
				names[name] = struct{}{}
			}
		}
		for _, keyword := range []string{"oneOf", "allOf", "anyOf"} {
			variants, _ := node[keyword].([]any)
			for _, variant := range variants {
				collect(variant)
			}
		}
	}
	collect(schemas[schemaName])
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func stringValues(values []any) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func TestRegisteredRoutesMatchOpenAPIContract(t *testing.T) {
	doc := loadOpenAPI(t)

	specRoutes := map[string]struct{}{}
	for path, pathItem := range doc.Paths {
		for method := range pathItem {
			upper := strings.ToUpper(method)
			if _, ok := openAPIMethods[upper]; ok {
				specRoutes[upper+" "+path] = struct{}{}
			}
		}
	}

	actualRoutes := map[string]struct{}{}
	for _, options := range []contractOptions{{}, {authMode: config.AuthModeProject}} {
		for _, route := range newContractEngine(t, options).engine.Routes() {
			actualRoutes[route.Method+" "+normalizeGinPath(route.Path)] = struct{}{}
		}
	}

	if missing := missingRoutes(actualRoutes, specRoutes); len(missing) > 0 {
		t.Fatalf("registered routes missing from OpenAPI contract:\n%s", strings.Join(missing, "\n"))
	}
	if missing := missingRoutes(specRoutes, actualRoutes); len(missing) > 0 {
		t.Fatalf("OpenAPI routes not registered by gateway:\n%s", strings.Join(missing, "\n"))
	}
}

func TestGoldenHTTPContracts(t *testing.T) {
	openAI := newFakeOpenAI(t)

	chatContract := newContractEngine(t, contractOptions{
		openAIBaseURL: openAI.URL + "/v1",
	})
	chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{
		"model":"openai/gpt-6.2-sol",
		"messages":[{"role":"user","content":"contract"}]
	}`))
	chatReq.Header.Set("Content-Type", "application/json")
	chatRes := httptest.NewRecorder()
	chatContract.handler.ServeHTTP(chatRes, chatReq)
	assertStatus(t, chatRes, http.StatusOK)
	assertJSONFixture(t, chatRes.Body.Bytes(), "chat_completion.json")

	disabledContract := newContractEngine(t, contractOptions{
		authMode:            config.AuthModeVirtualKeys,
		bootstrapAdminKey:   "bootstrap-secret",
		controlPlaneEnabled: false,
	})
	disabledReq := httptest.NewRequest(http.MethodPost, "/v1/projects", bytes.NewBufferString(`{"name":"Acme"}`))
	disabledReq.Header.Set("Authorization", "Bearer bootstrap-secret")
	disabledReq.Header.Set("Content-Type", "application/json")
	disabledRes := httptest.NewRecorder()
	disabledContract.handler.ServeHTTP(disabledRes, disabledReq)
	assertStatus(t, disabledRes, http.StatusNotFound)
	assertJSONFixture(t, disabledRes.Body.Bytes(), "control_plane_disabled.json")

	budgetContract := newContractEngine(t, contractOptions{
		authMode:            config.AuthModeVirtualKeys,
		bootstrapAdminKey:   "bootstrap-secret",
		controlPlaneEnabled: true,
	})
	budgetKey := seedHardBudget(t, budgetContract.store)
	budgetReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	budgetReq.Header.Set("Authorization", "Bearer "+budgetKey)
	budgetRes := httptest.NewRecorder()
	budgetContract.handler.ServeHTTP(budgetRes, budgetReq)
	assertStatus(t, budgetRes, http.StatusTooManyRequests)
	assertJSONFixture(t, budgetRes.Body.Bytes(), "budget_exceeded.json")
}

func TestStreamingContractFixture(t *testing.T) {
	openAI := newFakeOpenAI(t)
	contract := newContractEngine(t, contractOptions{
		openAIBaseURL: openAI.URL + "/v1",
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{
		"model":"openai/gpt-6.2-sol",
		"stream":true,
		"messages":[{"role":"user","content":"contract"}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	contract.handler.ServeHTTP(res, req)
	assertStatus(t, res, http.StatusOK)

	actual := normalizeSSE(res.Body.String())
	expected := normalizeSSE(loadFixture(t, "chat_stream.sse"))
	if actual != expected {
		t.Fatalf("stream fixture mismatch\nactual:\n%s\nexpected:\n%s", actual, expected)
	}
}

func newContractEngine(t *testing.T, opts contractOptions) contractEngine {
	t.Helper()

	cfg := config.Default()
	cfg.Server.Host = "0.0.0.0" // requests of httptest name the host example.com
	cfg.Server.Port = 0
	if opts.authMode != "" {
		cfg.Auth.Mode = opts.authMode
	}
	cfg.Cache.RateLimit.Enabled = false
	cfg.Cache.ResponseCache.Enabled = false
	cfg.ControlPlane.Enabled = opts.controlPlaneEnabled
	cfg.MCP.Enabled = true
	cfg.MCP.Auth = []string{"api_key", "oauth"}
	cfg.MCP.OAuth.ResourceURI = "https://gateway.example/mcp"
	cfg.MCP.OAuth.AuthorizationServers = []string{"https://authorization.example"}
	cfg.Observability.Logging.Level = "error"
	cfg.Observability.Logging.Format = "json"
	cfg.Observability.Metrics.Path = "/metrics"
	cfg.Store.DSN = filepath.Join(t.TempDir(), "polaris.db")
	cfg.Providers = map[string]config.ProviderConfig{}
	cfg.Routing.Aliases = map[string]string{}

	if opts.bootstrapAdminKey != "" {
		cfg.Auth.BootstrapAdminKeyHash = middleware.HashAPIKey(opts.bootstrapAdminKey)
	}
	if opts.openAIBaseURL != "" {
		cfg.Providers["openai"] = config.ProviderConfig{
			APIKey:  "sk-contract",
			BaseURL: opts.openAIBaseURL,
			Timeout: 5 * time.Second,
			Models: map[string]config.ModelConfig{
				"gpt-6.2-sol": {
					Modality:        modality.ModalityChat,
					Capabilities:    []modality.Capability{modality.CapabilityStreaming, modality.CapabilityJSONMode},
					ContextWindow:   128000,
					MaxOutputTokens: 4096,
				},
			},
		}
	}

	appStore := newSQLiteStore(t, cfg.Store)
	registry, warnings, err := provider.New(&cfg)
	if err != nil {
		t.Fatalf("provider.New() error = %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no provider warnings, got %v", warnings)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dependencies := gateway.Dependencies{
		Config:      &cfg,
		Logger:      logger,
		Persistence: gateway.NewEvaluationPersistence(appStore),
		Cache:       cache.NewMemory(),
		Registry:    registry,
	}
	if cfg.Auth.Mode == config.AuthModeProject {
		dependencies.Durable.Authenticator = contractProjectAuthenticator{}
	}
	engine, err := gateway.NewEngine(dependencies)
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	return contractEngine{engine: engine, handler: contracttest.Handler(t, engine), store: appStore}
}

func newSQLiteStore(t *testing.T, cfg config.StoreConfig) store.Store {
	t.Helper()

	cfg.Driver = "sqlite"
	cfg.MaxConnections = 1
	cfg.LogRetentionDays = 30
	cfg.LogBufferSize = 100
	cfg.LogFlushInterval = time.Second
	appStore, err := sqlite.New(cfg)
	if err != nil {
		t.Fatalf("sqlite.New() error = %v", err)
	}
	if err := appStore.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	t.Cleanup(func() {
		_ = appStore.Close()
	})
	return appStore
}

func newFakeOpenAI(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-contract" {
			t.Fatalf("unexpected OpenAI authorization header %q", got)
		}

		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode fake OpenAI request: %v", err)
		}
		if req.Model != "gpt-6.2-sol" {
			t.Fatalf("expected provider model gpt-6.2-sol, got %q", req.Model)
		}

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.ReplaceAll(loadFixture(t, "chat_stream.sse"), `"model":"openai/gpt-6.2-sol"`, `"model":"gpt-6.2-sol"`))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, strings.ReplaceAll(loadFixture(t, "chat_completion.json"), `"model": "openai/gpt-6.2-sol"`, `"model": "gpt-6.2-sol"`))
	}))
	t.Cleanup(server.Close)
	return server
}

func seedHardBudget(t *testing.T, appStore store.Store) string {
	t.Helper()

	ctx := context.Background()
	project := store.Project{
		ID:        "proj_contract_budget",
		Name:      "Contract Budget",
		CreatedAt: time.Now().UTC(),
	}
	if err := appStore.CreateProject(ctx, project); err != nil {
		t.Fatalf("CreateProject() error = %v", err)
	}

	rawKey := "vk-contract-budget"
	key := store.VirtualKey{
		ID:            "vk_contract_budget",
		ProjectID:     project.ID,
		Name:          "budget-key",
		KeyHash:       middleware.HashAPIKey(rawKey),
		KeyPrefix:     "polaris-",
		AllowedModels: []string{"*"},
		CreatedAt:     time.Now().UTC(),
	}
	if err := appStore.CreateVirtualKey(ctx, key); err != nil {
		t.Fatalf("CreateVirtualKey() error = %v", err)
	}
	if err := appStore.CreateBudget(ctx, store.Budget{
		ID:            "bud_contract_budget",
		ProjectID:     project.ID,
		Name:          "hard-cap",
		Mode:          store.BudgetModeHard,
		LimitRequests: 1,
		Window:        "monthly",
		CreatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateBudget() error = %v", err)
	}
	if err := appStore.LogRequestBatch(ctx, []store.RequestLog{{
		RequestID:  "req_contract_budget",
		KeyID:      key.ID,
		ProjectID:  project.ID,
		Model:      "openai/gpt-6.2-sol",
		Modality:   modality.ModalityChat,
		StatusCode: http.StatusOK,
		CreatedAt:  time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("LogRequestBatch() error = %v", err)
	}
	return rawKey
}

func loadOpenAPI(t *testing.T) openAPIDocument {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "spec", "openapi", "polaris.v1.yaml"))
	if err != nil {
		t.Fatalf("read OpenAPI contract: %v", err)
	}
	var doc openAPIDocument
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode OpenAPI contract: %v", err)
	}
	return doc
}

func loadAsyncAPI(t *testing.T) asyncAPIDocument {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "spec", "asyncapi", "polaris.v1.yaml"))
	if err != nil {
		t.Fatalf("read AsyncAPI contract: %v", err)
	}
	var doc asyncAPIDocument
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode AsyncAPI contract: %v", err)
	}
	return doc
}

func loadYAMLMap(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return doc
}

func validateRefs(t *testing.T, documentPath string, value any, cache map[string]map[string]any) {
	t.Helper()
	var walk func(any)
	walk = func(current any) {
		switch typed := current.(type) {
		case map[string]any:
			if ref, ok := typed["$ref"].(string); ok {
				targetPath, fragment := splitReference(documentPath, ref)
				target, ok := cache[targetPath]
				if !ok {
					target = loadYAMLMap(t, targetPath)
					cache[targetPath] = target
				}
				if _, ok := resolveJSONPointer(target, fragment); !ok {
					t.Errorf("unresolved $ref %q in %s", ref, documentPath)
				}
			}
			for _, child := range typed {
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(value)
}

func splitReference(documentPath, ref string) (string, string) {
	parts := strings.SplitN(ref, "#", 2)
	target := documentPath
	if parts[0] != "" {
		target = filepath.Clean(filepath.Join(filepath.Dir(documentPath), parts[0]))
	}
	fragment := ""
	if len(parts) == 2 {
		fragment = parts[1]
	}
	return target, fragment
}

func resolveJSONPointer(document map[string]any, pointer string) (any, bool) {
	if pointer == "" {
		return document, true
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false
	}
	var current any = document
	for raw := range strings.SplitSeq(strings.TrimPrefix(pointer, "/"), "/") {
		segment := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		node, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = node[segment]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func loadFixture(t *testing.T, name string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "tests", "contract", "fixtures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(raw)
}

func assertJSONFixture(t *testing.T, actual []byte, fixture string) {
	t.Helper()

	actualJSON := canonicalJSON(t, actual)
	expectedJSON := canonicalJSON(t, []byte(loadFixture(t, fixture)))
	if actualJSON != expectedJSON {
		t.Fatalf("JSON fixture %s mismatch\nactual:\n%s\nexpected:\n%s", fixture, actualJSON, expectedJSON)
	}
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()

	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode JSON: %v\nbody=%s", err, string(raw))
	}
	encoded, err := json.MarshalIndent(decoded, "", "  ")
	if err != nil {
		t.Fatalf("encode canonical JSON: %v", err)
	}
	return string(encoded)
}

func assertStatus(t *testing.T, res *httptest.ResponseRecorder, expected int) {
	t.Helper()

	if res.Code != expected {
		t.Fatalf("expected HTTP %d, got %d body=%s", expected, res.Code, res.Body.String())
	}
}

func normalizeSSE(value string) string {
	lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
	var kept []string
	for _, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "" && (len(kept) == 0 || kept[len(kept)-1] == "") {
			continue
		}
		kept = append(kept, trimmed)
	}
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	return strings.Join(kept, "\n")
}

func normalizeGinPath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		switch {
		case strings.HasPrefix(part, ":"):
			parts[i] = "{" + strings.TrimPrefix(part, ":") + "}"
		case strings.HasPrefix(part, "*"):
			parts[i] = "{" + strings.TrimPrefix(part, "*") + "}"
		}
	}
	return strings.Join(parts, "/")
}

func missingRoutes(left, right map[string]struct{}) []string {
	var missing []string
	for route := range left {
		if _, ok := right[route]; !ok {
			missing = append(missing, route)
		}
	}
	sort.Strings(missing)
	return missing
}

func repoRoot(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
