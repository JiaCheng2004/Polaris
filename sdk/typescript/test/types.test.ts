import { describe, expect, expectTypeOf, it } from 'vitest';
import type * as Contract from '../src/generated/types.gen';
import { PROJECT_ACTIONS } from '../src/index';
import type { MessagesStreamEvent, PolarisClient, ResponsesStreamEvent } from '../src/index';
import type * as SDK from '../src/interactions';

// These are compile-time tests: `npm run typecheck` runs them.

/** The hand-written canonical types and what the OpenAPI contract says about them. */
interface CanonicalTypes {
  Annotation: [SDK.Annotation, Contract.CanonicalAnnotation];
  AnnotationContentPart: [SDK.AnnotationContentPart, Contract.AnnotationContentPart];
  AssistantContentPart: [SDK.AssistantContentPart, Contract.AssistantContentPart];
  AudioOutputSpec: [SDK.AudioOutputSpec, Contract.AudioOutputSpec];
  BlobDelta: [SDK.BlobDelta, Contract.BlobDelta];
  BlobRef: [SDK.BlobRef, Contract.BlobRef];
  Citation: [SDK.Citation, Contract.CanonicalCitation];
  CitationContentPart: [SDK.CitationContentPart, Contract.CitationContentPart];
  CodeExecution: [SDK.CodeExecution, Contract.CodeExecution];
  CodeExecutionItem: [SDK.CodeExecutionItem, Contract.CodeExecutionItem];
  CodeResult: [SDK.CodeResult, Contract.CodeResult];
  CodeResultItem: [SDK.CodeResultItem, Contract.CodeResultItem];
  ComputerAction: [SDK.ComputerAction, Contract.ComputerAction];
  ComputerActionItem: [SDK.ComputerActionItem, Contract.ComputerActionItem];
  ComputerResult: [SDK.ComputerResult, Contract.ComputerResult];
  ComputerResultItem: [SDK.ComputerResultItem, Contract.ComputerResultItem];
  ContentPart: [SDK.ContentPart, Contract.CanonicalContentPart];
  Continuation: [SDK.Continuation, Contract.Continuation];
  CostLineItem: [SDK.CostLineItem, Contract.CostLineItem];
  CostReport: [SDK.CostReport, Contract.CostReport];
  Event: [SDK.Event, Contract.CanonicalEvent];
  EventType: [SDK.EventType, Contract.CanonicalEventType];
  ExecutionPolicy: [SDK.ExecutionPolicy, Contract.ExecutionPolicy];
  FileBlobRef: [SDK.FileBlobRef, Contract.FileBlobRef];
  FunctionCall: [SDK.FunctionCall, Contract.FunctionCall];
  FunctionCallItem: [SDK.FunctionCallItem, Contract.FunctionCallItem];
  FunctionResult: [SDK.FunctionResult, Contract.FunctionResult];
  FunctionResultItem: [SDK.FunctionResultItem, Contract.FunctionResultItem];
  FunctionTool: [SDK.FunctionTool, Contract.FunctionTool['function']];
  FunctionToolDefinition: [SDK.FunctionToolDefinition, Contract.FunctionTool];
  GenerationOptions: [SDK.GenerationOptions, Contract.GenerationOptions];
  HostedToolCall: [SDK.HostedToolCall, Contract.HostedToolCall];
  HostedToolCallItem: [SDK.HostedToolCallItem, Contract.HostedToolCallItem];
  HostedToolResult: [SDK.HostedToolResult, Contract.HostedToolResult];
  HostedToolResultItem: [SDK.HostedToolResultItem, Contract.HostedToolResultItem];
  ImageOutputSpec: [SDK.ImageOutputSpec, Contract.ImageOutputSpec];
  IncompleteDetails: [SDK.IncompleteDetails, Contract.IncompleteDetails];
  InlineBlobRef: [SDK.InlineBlobRef, Contract.InlineBlobRef];
  InputAudioContentPart: [SDK.InputAudioContentPart, Contract.InputAudioContentPart];
  InputFileContentPart: [SDK.InputFileContentPart, Contract.InputFileContentPart];
  InputImageContentPart: [SDK.InputImageContentPart, Contract.InputImageContentPart];
  InputTextContentPart: [SDK.InputTextContentPart, Contract.InputTextContentPart];
  InputVideoContentPart: [SDK.InputVideoContentPart, Contract.InputVideoContentPart];
  InstructionContentPart: [SDK.InstructionContentPart, Contract.InstructionContentPart];
  InteractionRequest: [SDK.InteractionRequest, Contract.InteractionRequest];
  InteractionResponse: [SDK.InteractionResponse, Contract.InteractionResponse];
  InteractionState: [SDK.InteractionState, Contract.InteractionState];
  InteractionStatus: [SDK.InteractionStatus, Contract.InteractionStatus];
  Item: [SDK.Item, Contract.CanonicalItem];
  ItemStatus: [SDK.ItemStatus, Contract.ItemStatus];
  JsonValue: [SDK.JsonValue, Contract.JsonValue];
  LossPolicy: [SDK.LossPolicy, Contract.LossPolicy];
  MCPApprovalRequest: [SDK.MCPApprovalRequest, Contract.McpApprovalRequest];
  MCPApprovalRequestItem: [SDK.MCPApprovalRequestItem, Contract.McpApprovalRequestItem];
  MCPApprovalResponse: [SDK.MCPApprovalResponse, Contract.McpApprovalResponse];
  MCPApprovalResponseItem: [SDK.MCPApprovalResponseItem, Contract.McpApprovalResponseItem];
  MCPCall: [SDK.MCPCall, Contract.McpCall];
  MCPCallItem: [SDK.MCPCallItem, Contract.McpCallItem];
  MCPListTools: [SDK.MCPListTools, Contract.McpListTools];
  MCPListToolsItem: [SDK.MCPListToolsItem, Contract.McpListToolsItem];
  MCPTool: [SDK.MCPTool, Contract.McpTool['mcp']];
  MCPToolDefinition: [SDK.MCPToolDefinition, Contract.McpTool];
  Message: [SDK.Message, Contract.CanonicalMessage];
  MessageItem: [SDK.MessageItem, Contract.MessageItem];
  OutputAudioContentPart: [SDK.OutputAudioContentPart, Contract.OutputAudioContentPart];
  OutputImageContentPart: [SDK.OutputImageContentPart, Contract.OutputImageContentPart];
  OutputSpec: [SDK.OutputSpec, Contract.OutputSpec];
  OutputTextContentPart: [SDK.OutputTextContentPart, Contract.OutputTextContentPart];
  OutputVideoContentPart: [SDK.OutputVideoContentPart, Contract.OutputVideoContentPart];
  PartialItem: [SDK.PartialItem, Contract.CanonicalEventItem];
  PartialMCPCallItem: [SDK.PartialMCPCallItem, Contract.PartialMcpCallItem];
  ProjectionLoss: [SDK.ProjectionLoss, Contract.ProjectionLoss];
  ProtocolError: [SDK.ProtocolError, Contract.ProtocolError];
  ProviderExtension: [SDK.ProviderExtension, Contract.ProviderExtension];
  ProviderExtensionContentPart: [SDK.ProviderExtensionContentPart, Contract.ProviderExtensionContentPart];
  ProviderExtensionItem: [SDK.ProviderExtensionItem, Contract.ProviderExtensionItem];
  ProviderFileBlobRef: [SDK.ProviderFileBlobRef, Contract.ProviderFileBlobRef];
  ProviderTool: [SDK.ProviderTool, Contract.ProviderTool['provider']];
  ProviderToolDefinition: [SDK.ProviderToolDefinition, Contract.ProviderTool];
  ReasoningOptions: [SDK.ReasoningOptions, Contract.CanonicalReasoningOptions];
  ReasoningSummaryContentPart: [SDK.ReasoningSummaryContentPart, Contract.ReasoningSummaryContentPart];
  RefusalContentPart: [SDK.RefusalContentPart, Contract.RefusalContentPart];
  SafetyResult: [SDK.SafetyResult, Contract.SafetyResult];
  SafetyResultContentPart: [SDK.SafetyResultContentPart, Contract.SafetyResultContentPart];
  TextOutputSpec: [SDK.TextOutputSpec, Contract.TextOutputSpec];
  Tool: [SDK.Tool, Contract.CanonicalTool];
  ToolChoice: [SDK.ToolChoice, Contract.ToolChoice];
  ToolDescriptor: [SDK.ToolDescriptor, Contract.ToolDescriptor];
  ToolResultContentPart: [SDK.ToolResultContentPart, Contract.ToolResultContentPart];
  URLBlobRef: [SDK.URLBlobRef, Contract.UrlBlobRef];
  UsageRecord: [SDK.UsageRecord, Contract.UsageRecord];
  UsageReport: [SDK.UsageReport, Contract.CanonicalUsageReport];
  UserContentPart: [SDK.UserContentPart, Contract.UserContentPart];
  VideoOutputSpec: [SDK.VideoOutputSpec, Contract.VideoOutputSpec];
}

/** The members of a type, or of every type in a union. */
type Members<T> = T extends unknown ? keyof T : never;

/** Names of hand-written types that the contract does not accept, or that lack one of its members. */
type Outdated = {
  [Name in keyof CanonicalTypes]: CanonicalTypes[Name] extends [infer Own, infer Generated]
    ? [Own] extends [Generated]
      ? [Members<Generated>] extends [Members<Own>]
        ? never
        : Name
      : Name
    : Name;
}[keyof CanonicalTypes];

/** The body that an operation accepts and the answer that it gives. */
type Operation<Data, Responses> = [Data extends { body: infer Body } ? Body : never, Responses[keyof Responses]];

/** The operations behind those methods of the client that send or return JSON. */
interface Operations {
  createChatCompletion: Operation<
    Contract.CreateChatCompletionCompatibilityProjectionData,
    Contract.CreateChatCompletionCompatibilityProjectionResponses
  >;
  createResponse: Operation<
    Contract.CreateResponseCompatibilityProjectionData,
    Contract.CreateResponseCompatibilityProjectionResponses
  >;
  createMessage: Operation<
    Contract.CreateMessageCompatibilityProjectionData,
    Contract.CreateMessageCompatibilityProjectionResponses
  >;
  createInteraction: Operation<Contract.CreateInteractionData, Contract.CreateInteractionResponses>;
  countTokens: Operation<Contract.CountConversationTokensData, Contract.CountConversationTokensResponses>;
  createEmbedding: Operation<Contract.CreateEmbeddingsData, Contract.CreateEmbeddingsResponses>;
  createImageGeneration: Operation<Contract.GenerateImagesData, Contract.GenerateImagesResponses>;
  createImageEdit: Operation<Contract.EditImageData, Contract.EditImageResponses>;
  // The generator knows only one media type of a body or an answer.
  createTranscription: [Contract.TranscribeAudioData['body'], Contract.TranscribeAudioResponses[200] | string];
  createVideoGeneration: Operation<Contract.CreateVideoJobData, Contract.CreateVideoJobResponses>;
  getVideoGeneration: Operation<never, Contract.GetVideoJobResponses>;
  createRealtimeSession: Operation<Contract.CreateRealtimeSessionData, Contract.CreateRealtimeSessionResponses>;
  createStreamingTranscriptionSession: Operation<
    Contract.CreateStreamingTranscriptionSessionData,
    Contract.CreateStreamingTranscriptionSessionResponses
  >;
  uploadFile: [Contract.UploadFileData['body'] | Contract.MultipartFileUpload, Contract.UploadFileResponses[200]];
  listFiles: Operation<never, Contract.ListFilesResponses>;
  getFile: Operation<never, Contract.GetFileResponses>;
  listModels: Operation<never, Contract.ListModelsResponses>;
  listModelCapabilities: Operation<never, Contract.ListModelCapabilitiesResponses>;
  getUsage: Operation<never, Contract.GetKeyUsageResponses>;
  getCurrentProject: Operation<never, Contract.GetCurrentProjectResponses>;
  getCurrentPrincipal: Operation<never, Contract.GetCurrentPrincipalResponses>;
  createServiceAccount: Operation<Contract.CreateServiceAccountData, Contract.CreateServiceAccountResponses>;
  listServiceAccounts: Operation<never, Contract.ListServiceAccountsResponses>;
  createProjectApiKey: Operation<Contract.CreateProjectApiKeyData, Contract.CreateProjectApiKeyResponses>;
  listProjectApiKeys: Operation<never, Contract.ListProjectApiKeysResponses>;
  createHardBudget: Operation<Contract.CreateBudgetData, Contract.CreateBudgetResponses>;
  listHardBudgets: Operation<never, Contract.ListBudgetsResponses>;
  getAdminUsage: Operation<never, Contract.GetAdminUsageResponses>;
  listAuditEvents: Operation<never, Contract.ListAuditEventsResponses>;
  purgeSemanticCache: Operation<Contract.PurgeSemanticCacheData, Contract.PurgeSemanticCacheResponses>;
}

/** Names of methods that send or return something else than the contract says. */
type Deviating = {
  [Name in keyof Operations]: Awaited<ReturnType<PolarisClient[Name]>> extends Operations[Name][1]
    ? [Operations[Name][0]] extends [never]
      ? never
      : [NonNullable<Parameters<PolarisClient[Name]>[0]>] extends [Operations[Name][0]]
        ? never
        : Name
    : Name;
}[keyof Operations];

describe('public types', () => {
  it('follow the OpenAPI contract', () => {
    // A compile error here names the outdated types.
    const outdated: never[] = [] as Outdated[];
    const deviating: never[] = [] as Deviating[];
    expect([...outdated, ...deviating]).toEqual([]);
  });

  it('tell variants apart by their type', () => {
    const texts = (event: ResponsesStreamEvent | MessagesStreamEvent) => {
      if (event.type === 'response.output_text.delta') return event.delta;
      if (event.type === 'content_block_delta' && event.delta.type === 'text_delta') return event.delta.text;
      return '';
    };
    expectTypeOf(texts).returns.toEqualTypeOf<string>();

    const calls = ({ output }: Contract.ResponsesCompatibilityResponse, { content }: Contract.MessagesCompatibilityResponse) => [
      ...output.map((item) => (item.type === 'function_call' ? item.name : '')),
      ...content.map((block) => (block.type === 'tool_use' ? block.name : '')),
    ];
    expectTypeOf(calls).returns.toEqualTypeOf<string[]>();
  });

  it('name every project action', () => {
    expectTypeOf<(typeof PROJECT_ACTIONS)[number]>().toEqualTypeOf<Contract.ProjectAction>();
  });
});
