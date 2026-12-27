/**
 * TypeScript SDK for the Polaris AI gateway.
 *
 * @packageDocumentation
 */
export { PolarisClient } from './client';
export type {
  AdminUsageQuery,
  AuditEventQuery,
  IdempotentRequestOptions,
  ListFilesOptions,
  ListProjectApiKeysOptions,
  ListServiceAccountsOptions,
  ModelListOptions,
  PolarisClientOptions,
  RequestOptions,
  UsageQuery,
  VideoContentStream,
} from './client';
export { APIError, RequestError } from './errors';
export type { APIErrorFields, RequestErrorCode } from './errors';
export {
  INTERACTION_EVENT_TYPES,
  INTERACTION_PROTOCOL_VERSION,
  USAGE_DIMENSIONS,
  isInteractionEventType,
} from './interactions';
export { paginate } from './pagination';
export type { Page } from './pagination';
export type { Stream } from './streaming';
export type {
  ChatCompletionChunkChoice,
  ChatCompletionChunkDelta,
  MessagesStreamEvent,
  ResponsesStreamEvent,
} from './types';
export { PROJECT_ACTIONS } from './validation';

// The types of interactions, and those of all other requests and answers.
export type * from './interactions';
export type * from './generated/types.gen';

// The contract has types of the same names. They are wider, so the client would not accept
// them.
export type {
  AnnotationContentPart,
  AssistantContentPart,
  AudioOutputSpec,
  BlobDelta,
  BlobRef,
  CitationContentPart,
  CodeExecution,
  CodeExecutionItem,
  CodeResult,
  CodeResultItem,
  ComputerAction,
  ComputerActionItem,
  ComputerResult,
  ComputerResultItem,
  Continuation,
  CostLineItem,
  CostReport,
  ExecutionPolicy,
  FileBlobRef,
  FunctionCall,
  FunctionCallItem,
  FunctionResult,
  FunctionResultItem,
  FunctionTool,
  GenerationOptions,
  HostedToolCall,
  HostedToolCallItem,
  HostedToolResult,
  HostedToolResultItem,
  ImageOutputSpec,
  IncompleteDetails,
  InlineBlobRef,
  InputAudioContentPart,
  InputFileContentPart,
  InputImageContentPart,
  InputTextContentPart,
  InputVideoContentPart,
  InstructionContentPart,
  InteractionRequest,
  InteractionResponse,
  InteractionState,
  InteractionStatus,
  ItemStatus,
  JsonValue,
  LossPolicy,
  MessageItem,
  OutputAudioContentPart,
  OutputImageContentPart,
  OutputSpec,
  OutputTextContentPart,
  OutputVideoContentPart,
  ProjectionLoss,
  ProtocolError,
  ProviderExtension,
  ProviderExtensionContentPart,
  ProviderExtensionItem,
  ProviderFileBlobRef,
  ProviderTool,
  ReasoningSummaryContentPart,
  RefusalContentPart,
  SafetyResult,
  SafetyResultContentPart,
  TextOutputSpec,
  ToolChoice,
  ToolDescriptor,
  ToolResultContentPart,
  UsageRecord,
  UserContentPart,
  VideoOutputSpec,
} from './interactions';

// These names mean something else in Chat Completions.
export type { Citation, ReasoningEffort } from './generated/types.gen';
export type {
  Citation as InteractionCitation,
  ReasoningEffort as InteractionReasoningEffort,
} from './interactions';
