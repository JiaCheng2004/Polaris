/** Canonical wire version for the lossless interactions protocol. */
export const INTERACTION_PROTOCOL_VERSION = 'v1' as const;

/** A JSON value that can be represented without custom serialization. */
export type JsonValue =
  | null
  | boolean
  | number
  | string
  | JsonValue[]
  | { [key: string]: JsonValue };

/** A JSON object. Canonical tool schemas, arguments, actions, and config use this shape. */
export interface JsonObject {
  [key: string]: JsonValue;
}

/** RFC 3339 timestamp serialized by Go's time.Time JSON codec. */
export type Timestamp = string;

/** Exact non-negative decimal serialized as a string; never coerce this to number. */
export type DecimalString = string;

export type InteractionStatus =
  | 'created'
  | 'queued'
  | 'in_progress'
  | 'requires_action'
  | 'completed'
  | 'incomplete'
  | 'failed'
  | 'cancelled';

export interface IncompleteDetails {
  reason: string;
  detail?: string;
}

/** Strict loss handling is the default when mode is omitted. */
export type LossPolicy =
  | { mode?: 'error'; accepted_codes?: never }
  | { mode: 'allow_listed'; accepted_codes: string[] };

export interface ProjectionLoss {
  path: string;
  code: string;
  message: string;
  recoverable?: boolean;
}

export interface ExecutionPolicy {
  allow_experimental?: boolean;
  allow_emulation?: boolean;
  loss?: LossPolicy;
}

export interface GenerationOptions {
  temperature?: number;
  top_p?: number;
  max_output_tokens?: number;
  /** Go int64 on the wire; callers should keep this within JavaScript's safe integer range. */
  seed?: number;
  stop?: string[];
  presence_penalty?: number;
  frequency_penalty?: number;
}

export type ReasoningMode = 'disabled' | 'enabled' | 'auto';
export type ReasoningEffort = 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'auto';
export type ReasoningSummary = 'none' | 'auto' | 'concise' | 'detailed';

export interface ReasoningOptions {
  mode: ReasoningMode;
  effort?: ReasoningEffort;
  budget_tokens?: number;
  summary?: ReasoningSummary;
}

export type OutputModality = 'text' | 'image' | 'audio' | 'video';
export type TextFormat = 'text' | 'json_object' | 'json_schema';

export interface TextOutputSpec {
  format: TextFormat;
  name?: string;
  schema?: JsonObject;
  strict?: boolean;
}

export interface ImageOutputSpec {
  media_type?: string;
  width?: number;
  height?: number;
  quality?: string;
  background?: string;
}

export interface AudioOutputSpec {
  voice?: string;
  media_type: string;
  sample_rate?: number;
  channels?: number;
}

export interface VideoOutputSpec {
  media_type: string;
  width?: number;
  height?: number;
  fps?: number;
}

export interface OutputSpec {
  modalities: OutputModality[];
  text?: TextOutputSpec;
  image?: ImageOutputSpec;
  audio?: AudioOutputSpec;
  video?: VideoOutputSpec;
}

export interface Citation {
  uri?: string;
  title?: string;
  start_index?: number;
  end_index?: number;
  file_id?: string;
}

export interface Annotation {
  kind: string;
  data: JsonValue;
}

export interface SafetyResult {
  category: string;
  action: string;
  score?: number;
  detail?: string;
}

export interface ProviderExtension {
  provider: string;
  kind: string;
  data: JsonValue;
  sensitive?: boolean;
}

export interface BlobMetadata {
  media_type?: string;
  filename?: string;
  /** Go int64 on the wire; callers should keep this within JavaScript's safe integer range. */
  size_bytes?: number;
  sha256?: string;
  expires_at?: Timestamp;
}

export type FileBlobRef = BlobMetadata & {
  source: 'file';
  file_id: string;
  data?: never;
  url?: never;
  provider?: never;
  provider_file_id?: never;
};

export type InlineBlobRef = BlobMetadata & {
  source: 'inline';
  data: string;
  media_type: string;
  file_id?: never;
  url?: never;
  provider?: never;
  provider_file_id?: never;
};

export type URLBlobRef = BlobMetadata & {
  source: 'url';
  url: string;
  file_id?: never;
  data?: never;
  provider?: never;
  provider_file_id?: never;
};

export type ProviderFileBlobRef = BlobMetadata & {
  source: 'provider_file';
  provider: string;
  provider_file_id: string;
  file_id?: never;
  data?: never;
  url?: never;
};

export type BlobRef = FileBlobRef | InlineBlobRef | URLBlobRef | ProviderFileBlobRef;

export type TextContentType = 'input_text' | 'output_text' | 'refusal' | 'reasoning_summary';
export type BlobContentType =
  | 'input_image'
  | 'output_image'
  | 'input_audio'
  | 'output_audio'
  | 'input_video'
  | 'output_video'
  | 'input_file';

export interface InputTextContentPart {
  type: 'input_text';
  text: string;
}

export interface OutputTextContentPart {
  type: 'output_text';
  text: string;
}

export interface RefusalContentPart {
  type: 'refusal';
  text: string;
}

export interface ReasoningSummaryContentPart {
  type: 'reasoning_summary';
  text: string;
}

export interface InputImageContentPart {
  type: 'input_image';
  blob: BlobRef;
}

export interface OutputImageContentPart {
  type: 'output_image';
  blob: BlobRef;
}

export interface InputAudioContentPart {
  type: 'input_audio';
  blob: BlobRef;
}

export interface OutputAudioContentPart {
  type: 'output_audio';
  blob: BlobRef;
}

export interface InputVideoContentPart {
  type: 'input_video';
  blob: BlobRef;
}

export interface OutputVideoContentPart {
  type: 'output_video';
  blob: BlobRef;
}

export interface InputFileContentPart {
  type: 'input_file';
  blob: BlobRef;
}

export interface CitationContentPart {
  type: 'citation';
  citation: Citation;
}

export interface AnnotationContentPart {
  type: 'annotation';
  annotation: Annotation;
}

export interface SafetyResultContentPart {
  type: 'safety_result';
  safety_result: SafetyResult;
}

export interface ProviderExtensionContentPart {
  type: 'provider_extension';
  provider_extension: ProviderExtension;
}

export type ContentType =
  | TextContentType
  | BlobContentType
  | 'citation'
  | 'annotation'
  | 'safety_result'
  | 'provider_extension';

export type ContentPart =
  | InputTextContentPart
  | OutputTextContentPart
  | RefusalContentPart
  | ReasoningSummaryContentPart
  | InputImageContentPart
  | OutputImageContentPart
  | InputAudioContentPart
  | OutputAudioContentPart
  | InputVideoContentPart
  | OutputVideoContentPart
  | InputFileContentPart
  | CitationContentPart
  | AnnotationContentPart
  | SafetyResultContentPart
  | ProviderExtensionContentPart;

export type UserContentPart =
  | InputTextContentPart
  | InputImageContentPart
  | InputAudioContentPart
  | InputVideoContentPart
  | InputFileContentPart
  | ProviderExtensionContentPart;

export type InstructionContentPart =
  | InputTextContentPart
  | InputFileContentPart
  | ProviderExtensionContentPart;

export type AssistantContentPart =
  | OutputTextContentPart
  | OutputImageContentPart
  | OutputAudioContentPart
  | OutputVideoContentPart
  | RefusalContentPart
  | ReasoningSummaryContentPart
  | CitationContentPart
  | AnnotationContentPart
  | SafetyResultContentPart
  | ProviderExtensionContentPart;

export type ToolResultContentPart =
  | InputTextContentPart
  | InputImageContentPart
  | InputAudioContentPart
  | InputVideoContentPart
  | InputFileContentPart
  | ProviderExtensionContentPart;

export type Message =
  | { role: 'system' | 'developer'; content: InstructionContentPart[] }
  | { role: 'user'; content: UserContentPart[] }
  | { role: 'assistant'; content: AssistantContentPart[] };

export interface FunctionCall {
  call_id: string;
  index: number;
  name: string;
  arguments: JsonObject;
  /** What the provider needs to go on after the call. Send it back as it is. */
  provider_state?: JsonObject;
}

export interface FunctionResult {
  call_id: string;
  content: ToolResultContentPart[];
  is_error?: boolean;
}

export interface ToolDescriptor {
  name: string;
  description?: string;
  input_schema: JsonObject;
}

export interface MCPListTools {
  server_label: string;
  tools: ToolDescriptor[];
}

export interface MCPApprovalRequest {
  approval_id: string;
  server_label: string;
  tool_name: string;
  arguments: JsonObject;
}

export interface MCPApprovalResponse {
  approval_id: string;
  approved: boolean;
  reason?: string;
}

export interface MCPCall {
  call_id: string;
  server_label: string;
  tool_name: string;
  arguments: JsonObject;
  output?: ToolResultContentPart[];
  error?: ProtocolError;
}

export interface HostedToolCall {
  call_id: string;
  tool_name: string;
  arguments: JsonObject;
}

export interface HostedToolResult {
  call_id: string;
  content: ToolResultContentPart[];
  is_error?: boolean;
}

export interface ComputerAction {
  call_id: string;
  action: JsonObject;
}

export interface ComputerResult {
  call_id: string;
  content: ToolResultContentPart[];
  is_error?: boolean;
}

export interface CodeExecution {
  call_id: string;
  language: string;
  code: string;
}

export interface CodeResult {
  call_id: string;
  exit_code?: number;
  stdout?: string;
  stderr?: string;
  assets?: BlobRef[];
}

export type ItemStatus = 'in_progress' | 'completed' | 'incomplete' | 'failed';
export type ItemType =
  | 'message'
  | 'function_call'
  | 'function_result'
  | 'mcp_list_tools'
  | 'mcp_approval_request'
  | 'mcp_approval_response'
  | 'mcp_call'
  | 'hosted_tool_call'
  | 'hosted_tool_result'
  | 'computer_action'
  | 'computer_result'
  | 'code_execution'
  | 'code_result'
  | 'provider_extension';

export interface ItemEnvelope {
  id: string;
  status?: ItemStatus;
}

export type MessageItem = ItemEnvelope & {
  type: 'message';
  message: Message;
};

/**
 * A call with the status `incomplete` was cut off, for example by the limit on
 * output tokens. It has no arguments and must not be executed.
 */
export type FunctionCallItem = Omit<ItemEnvelope, 'status'> & {
  type: 'function_call';
} & (
    | { status?: Exclude<ItemStatus, 'incomplete'>; function_call: FunctionCall }
    | { status: 'incomplete'; function_call: Omit<FunctionCall, 'arguments'> & { arguments: null } }
  );

export type FunctionResultItem = ItemEnvelope & {
  type: 'function_result';
  function_result: FunctionResult;
};

export type MCPListToolsItem = ItemEnvelope & {
  type: 'mcp_list_tools';
  mcp_list_tools: MCPListTools;
};

export type MCPApprovalRequestItem = ItemEnvelope & {
  type: 'mcp_approval_request';
  mcp_approval_request: MCPApprovalRequest;
};

export type MCPApprovalResponseItem = ItemEnvelope & {
  type: 'mcp_approval_response';
  mcp_approval_response: MCPApprovalResponse;
};

export type MCPCallItem = ItemEnvelope & {
  type: 'mcp_call';
  mcp_call: MCPCall;
};

export type HostedToolCallItem = ItemEnvelope & {
  type: 'hosted_tool_call';
  hosted_tool_call: HostedToolCall;
};

export type HostedToolResultItem = ItemEnvelope & {
  type: 'hosted_tool_result';
  hosted_tool_result: HostedToolResult;
};

export type ComputerActionItem = ItemEnvelope & {
  type: 'computer_action';
  computer_action: ComputerAction;
};

export type ComputerResultItem = ItemEnvelope & {
  type: 'computer_result';
  computer_result: ComputerResult;
};

export type CodeExecutionItem = ItemEnvelope & {
  type: 'code_execution';
  code_execution: CodeExecution;
};

export type CodeResultItem = ItemEnvelope & {
  type: 'code_result';
  code_result: CodeResult;
};

export type ProviderExtensionItem = ItemEnvelope & {
  type: 'provider_extension';
  provider_extension: ProviderExtension;
};

export type Item =
  | MessageItem
  | FunctionCallItem
  | FunctionResultItem
  | MCPListToolsItem
  | MCPApprovalRequestItem
  | MCPApprovalResponseItem
  | MCPCallItem
  | HostedToolCallItem
  | HostedToolResultItem
  | ComputerActionItem
  | ComputerResultItem
  | CodeExecutionItem
  | CodeResultItem
  | ProviderExtensionItem;

/** An item that has just begun. Its arguments are null, or its message has no content yet. */
export type PartialItem =
  | MessageItem
  | (ItemEnvelope & {
      type: 'function_call';
      function_call: Omit<FunctionCall, 'arguments'> & { arguments: JsonObject | null };
    })
  | FunctionResultItem
  | MCPListToolsItem
  | (Omit<MCPApprovalRequestItem, 'mcp_approval_request'> & {
      mcp_approval_request: Omit<MCPApprovalRequest, 'arguments'> & { arguments: JsonObject | null };
    })
  | MCPApprovalResponseItem
  | PartialMCPCallItem
  | (Omit<HostedToolCallItem, 'hosted_tool_call'> & {
      hosted_tool_call: Omit<HostedToolCall, 'arguments'> & { arguments: JsonObject | null };
    })
  | HostedToolResultItem
  | (Omit<ComputerActionItem, 'computer_action'> & {
      computer_action: Omit<ComputerAction, 'action'> & { action: JsonObject | null };
    })
  | ComputerResultItem
  | CodeExecutionItem
  | CodeResultItem
  | ProviderExtensionItem;

export type PartialMCPCallItem = Omit<MCPCallItem, 'mcp_call'> & {
  mcp_call: Omit<MCPCall, 'arguments'> & { arguments: JsonObject | null };
};

export type ToolType = 'function' | 'mcp' | 'provider';

export interface FunctionTool {
  name: string;
  description?: string;
  input_schema: JsonObject;
  strict?: boolean;
}

export type ApprovalPolicy = 'always' | 'never' | 'per_tool';

export interface MCPToolOptions {
  server_label: string;
  auth_ref?: string;
  allowed_tools?: string[];
  denied_tools?: string[];
  approval: ApprovalPolicy;
}

export type MCPTool = MCPToolOptions &
  (
    | ({ execution: 'gateway' } & (
        | { server_url: string; binding_id?: never }
        | { binding_id: string; server_url?: never }
      ))
    | { execution: 'provider'; server_url: string; binding_id?: never }
  );

export interface ProviderTool {
  provider: string;
  name: string;
  config?: JsonObject;
}

export type FunctionToolDefinition = {
  type: 'function';
  function: FunctionTool;
};

export type MCPToolDefinition = {
  type: 'mcp';
  mcp: MCPTool;
};

export type ProviderToolDefinition = {
  type: 'provider';
  provider: ProviderTool;
};

export type Tool = FunctionToolDefinition | MCPToolDefinition | ProviderToolDefinition;

export type ToolChoice =
  | { mode: 'auto' | 'none' | 'required'; type?: never; name?: never }
  | { mode: 'named'; type: ToolType; name: string };

export interface Continuation {
  token: string;
  provider: string;
  resolved_model: string;
  expires_at?: Timestamp;
  required_for?: string[];
}

export interface Warning {
  code: string;
  message: string;
  path?: string;
}

export interface ProtocolError {
  code: string;
  message: string;
  path?: string;
  retryable?: boolean;
  provider?: string;
  provider_request_id?: string;
  details?: JsonValue;
}

export interface InteractionRequest {
  protocol_version: typeof INTERACTION_PROTOCOL_VERSION;
  model: string;
  instructions?: InputTextContentPart[];
  input?: Item[];
  tools?: Tool[];
  tool_choice?: ToolChoice;
  output: OutputSpec;
  generation?: GenerationOptions;
  reasoning?: ReasoningOptions;
  continuation?: Continuation;
  execution?: ExecutionPolicy;
  metadata?: Record<string, string>;
  extensions?: Record<string, JsonValue>;
}

export type UsageCompleteness = 'complete' | 'partial' | 'unknown';
export type UsageSource = 'provider_reported' | 'measured' | 'estimated';
export type UsageUnit =
  | 'token'
  | 'second'
  | 'image'
  | 'pixel'
  | 'byte'
  | 'byte_hour'
  | 'call'
  | 'request'
  | 'character';

export const USAGE_DIMENSIONS = {
  inputTextTokens: 'tokens.input.text',
  outputTextTokens: 'tokens.output.text',
  cacheReadTokens: 'tokens.cache.read',
  cacheWriteTokens: 'tokens.cache.write',
  reasoningTokens: 'tokens.reasoning',
  inputAudioTokens: 'tokens.audio.input',
  outputAudioTokens: 'tokens.audio.output',
  inputAudioSeconds: 'seconds.audio.input',
  outputAudioSeconds: 'seconds.audio.output',
  inputImages: 'images.input',
  outputImages: 'images.output',
  inputPixels: 'pixels.input',
  outputPixels: 'pixels.output',
  inputVideoSeconds: 'seconds.video.input',
  outputVideoSeconds: 'seconds.video.output',
  toolCalls: 'tool.calls',
  mcpCalls: 'mcp.calls',
  storageByteHours: 'storage.byte_hours',
  requests: 'requests',
} as const;

export type CanonicalUsageDimension = (typeof USAGE_DIMENSIONS)[keyof typeof USAGE_DIMENSIONS];

export interface UsageRecord {
  dimension: CanonicalUsageDimension | (string & {});
  quantity: DecimalString;
  unit: UsageUnit;
  scope?: string;
  billable: boolean;
  source: UsageSource;
  provider?: string;
  model?: string;
  service_tier?: string;
}

export interface UsageReport {
  records?: UsageRecord[];
  completeness: UsageCompleteness;
  missing?: string[];
  provider_raw?: JsonValue;
}

export type CostCompleteness = 'complete' | 'partial' | 'unknown';

export interface CostLineItem {
  dimension: string;
  quantity: DecimalString;
  unit: string;
  rate: DecimalString;
  rate_unit: string;
  amount: DecimalString;
  rate_card_id: string;
}

export interface CostReport {
  currency: string;
  total?: DecimalString;
  completeness: CostCompleteness;
  missing?: string[];
  rate_card_id?: string;
  line_items?: CostLineItem[];
}

export interface InteractionResponse {
  protocol_version: typeof INTERACTION_PROTOCOL_VERSION;
  id: string;
  status: InteractionStatus;
  created_at: Timestamp;
  requested_model: string;
  resolved_provider: string;
  resolved_model: string;
  output: Item[];
  continuation?: Continuation;
  usage: UsageReport;
  cost?: CostReport;
  capabilities_used?: string[];
  warnings?: Warning[];
  extensions?: ProviderExtension[];
  transport_extensions?: Record<string, JsonValue>;
  incomplete_details?: IncompleteDetails;
  error?: ProtocolError;
  provider_request_id?: string;
}

export interface CreatedInteractionState {
  status: 'created';
  requested_model: string;
  resolved_provider: string;
  resolved_model: string;
  created_at: Timestamp;
  incomplete_details?: never;
}

export interface QueuedInteractionState {
  status: 'queued';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details?: never;
}

export interface InProgressInteractionState {
  status: 'in_progress';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details?: never;
}

export interface RequiresActionInteractionState {
  status: 'requires_action';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details?: never;
}

export interface CompletedInteractionState {
  status: 'completed';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details?: never;
}

export interface IncompleteInteractionState {
  status: 'incomplete';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details: IncompleteDetails;
}

export interface FailedInteractionState {
  status: 'failed';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details?: never;
}

export interface CancelledInteractionState {
  status: 'cancelled';
  requested_model?: string;
  resolved_provider?: string;
  resolved_model?: string;
  created_at?: Timestamp;
  incomplete_details?: never;
}

export type InteractionState =
  | CreatedInteractionState
  | QueuedInteractionState
  | InProgressInteractionState
  | RequiresActionInteractionState
  | CompletedInteractionState
  | IncompleteInteractionState
  | FailedInteractionState
  | CancelledInteractionState;

export interface BlobDelta {
  sequence: number;
  /** Standard-base64 bytes emitted by Go's []byte JSON codec. */
  data: string;
  media_type?: string;
}

export const INTERACTION_EVENT_TYPES = [
  'interaction.created',
  'interaction.queued',
  'interaction.in_progress',
  'interaction.requires_action',
  'interaction.completed',
  'interaction.incomplete',
  'interaction.failed',
  'interaction.cancelled',
  'output_item.added',
  'output_item.completed',
  'content_part.added',
  'content_part.completed',
  'text.delta',
  'refusal.delta',
  'reasoning_summary.delta',
  'function_arguments.delta',
  'audio.delta',
  'mcp.tools.listed',
  'mcp.approval.requested',
  'mcp.approval.resolved',
  'mcp.call.started',
  'mcp.call.completed',
  'mcp.call.failed',
  'continuation.updated',
  'usage.delta',
  'usage.final',
  'warning',
  'provider_extension',
  'error',
] as const;

export type EventType = (typeof INTERACTION_EVENT_TYPES)[number];

const interactionEventTypeSet: ReadonlySet<string> = new Set(INTERACTION_EVENT_TYPES);

export function isInteractionEventType(value: unknown): value is EventType {
  return typeof value === 'string' && interactionEventTypeSet.has(value);
}

/** Fields shared by every canonical interaction event. */
export interface EventBase<TType extends EventType = EventType> {
  protocol_version: typeof INTERACTION_PROTOCOL_VERSION;
  id: string;
  sequence: number;
  type: TType;
  timestamp: Timestamp;
  interaction_id: string;
  step_id?: string;
  provider?: string;
  model?: string;
}

/** The item that an event is about, and its position in the output. */
export interface ItemPosition {
  item_id: string;
  output_index: number;
}

/** The content part of a message that an event is about. */
export interface PartPosition extends ItemPosition {
  content_index: number;
}

/** The function call that an event is about, with its `index`. */
export interface CallPosition extends ItemPosition {
  tool_call_index: number;
}

/** Generic event envelope used to build the exhaustive discriminated Event union. */
export type EventEnvelope<TType extends EventType, TPayload extends object> = EventBase<TType> & TPayload;

export type InteractionCreatedEvent = EventEnvelope<
  'interaction.created',
  { state: CreatedInteractionState }
>;

export type InteractionQueuedEvent = EventEnvelope<
  'interaction.queued',
  { state: QueuedInteractionState }
>;

export type InteractionInProgressEvent = EventEnvelope<
  'interaction.in_progress',
  { state: InProgressInteractionState }
>;

export type InteractionRequiresActionEvent = EventEnvelope<
  'interaction.requires_action',
  { state: RequiresActionInteractionState }
>;

export type InteractionCompletedEvent = EventEnvelope<
  'interaction.completed',
  { state: CompletedInteractionState }
>;

export type InteractionIncompleteEvent = EventEnvelope<
  'interaction.incomplete',
  { state: IncompleteInteractionState }
>;

export type InteractionFailedEvent = EventEnvelope<
  'interaction.failed',
  { state: FailedInteractionState; error: ProtocolError }
>;

export type InteractionCancelledEvent = EventEnvelope<
  'interaction.cancelled',
  { state: CancelledInteractionState }
>;

export type OutputItemAddedEvent = EventEnvelope<
  'output_item.added',
  ItemPosition & { item: PartialItem }
>;

export type OutputItemCompletedEvent = EventEnvelope<
  'output_item.completed',
  ItemPosition & { item: Item }
>;

export type ContentPartAddedEvent = EventEnvelope<
  'content_part.added',
  PartPosition & { part: ContentPart }
>;

export type ContentPartCompletedEvent = EventEnvelope<
  'content_part.completed',
  PartPosition & { part: ContentPart }
>;

export type TextDeltaEvent = EventEnvelope<'text.delta', PartPosition & { delta: string }>;
export type RefusalDeltaEvent = EventEnvelope<'refusal.delta', PartPosition & { delta: string }>;
export type ReasoningSummaryDeltaEvent = EventEnvelope<
  'reasoning_summary.delta',
  PartPosition & { delta: string }
>;
export type FunctionArgumentsDeltaEvent = EventEnvelope<
  'function_arguments.delta',
  CallPosition & { delta: string }
>;
export type AudioDeltaEvent = EventEnvelope<
  'audio.delta',
  PartPosition & { blob_delta: BlobDelta }
>;

export type MCPToolsListedEvent = EventEnvelope<
  'mcp.tools.listed',
  ItemPosition & { item: MCPListToolsItem }
>;

export type MCPApprovalRequestedEvent = EventEnvelope<
  'mcp.approval.requested',
  ItemPosition & { item: MCPApprovalRequestItem }
>;

export type MCPApprovalResolvedEvent = EventEnvelope<
  'mcp.approval.resolved',
  ItemPosition & { item: MCPApprovalResponseItem }
>;

export type MCPCallStartedEvent = EventEnvelope<
  'mcp.call.started',
  ItemPosition & { item: PartialMCPCallItem }
>;

export type MCPCallCompletedEvent = EventEnvelope<
  'mcp.call.completed',
  ItemPosition & { item: MCPCallItem }
>;

export type MCPCallFailedEvent = EventEnvelope<
  'mcp.call.failed',
  ItemPosition & { item: MCPCallItem }
>;

export type ContinuationUpdatedEvent = EventEnvelope<
  'continuation.updated',
  { continuation: Continuation }
>;

export type UsageDeltaEvent = EventEnvelope<'usage.delta', { usage: UsageReport }>;
export type UsageFinalEvent = EventEnvelope<'usage.final', { usage: UsageReport }>;
export type WarningEvent = EventEnvelope<'warning', { warning: Warning }>;
export type ProviderExtensionEvent = EventEnvelope<
  'provider_extension',
  { extension: ProviderExtension }
>;
export type ErrorEvent = EventEnvelope<'error', { error: ProtocolError }>;

/** Exhaustive discriminated union of all 29 canonical protocol-v1 events. */
export type Event =
  | InteractionCreatedEvent
  | InteractionQueuedEvent
  | InteractionInProgressEvent
  | InteractionRequiresActionEvent
  | InteractionCompletedEvent
  | InteractionIncompleteEvent
  | InteractionFailedEvent
  | InteractionCancelledEvent
  | OutputItemAddedEvent
  | OutputItemCompletedEvent
  | ContentPartAddedEvent
  | ContentPartCompletedEvent
  | TextDeltaEvent
  | RefusalDeltaEvent
  | ReasoningSummaryDeltaEvent
  | FunctionArgumentsDeltaEvent
  | AudioDeltaEvent
  | MCPToolsListedEvent
  | MCPApprovalRequestedEvent
  | MCPApprovalResolvedEvent
  | MCPCallStartedEvent
  | MCPCallCompletedEvent
  | MCPCallFailedEvent
  | ContinuationUpdatedEvent
  | UsageDeltaEvent
  | UsageFinalEvent
  | WarningEvent
  | ProviderExtensionEvent
  | ErrorEvent;
