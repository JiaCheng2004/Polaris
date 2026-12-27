import type {
  AdminUsageReport,
  AudioSessionConfig,
  AudioSessionDescriptor,
  AuditEventList,
  CachePurgeRequest,
  CachePurgeResponse,
  ChatCompletionChunk,
  ChatCompletionRequest,
  ChatCompletionResponse,
  CreateHardBudgetRequest,
  CreateProjectApiKeyRequest,
  CreateServiceAccountRequest,
  CreatedProjectApiKey,
  CurrentPrincipal,
  CurrentProject,
  EmbeddingRequest,
  EmbeddingResponse,
  FileList,
  FileObject,
  FilePurpose,
  GetAdminUsageData,
  GetKeyUsageData,
  HardBudget,
  HardBudgetList,
  ImageEditRequest,
  ImageGenerationRequest,
  ImageResponse,
  KeyUsageReport,
  ListAuditEventsData,
  MessagesCompatibilityRequest,
  MessagesCompatibilityResponse,
  ModelList,
  MultipartFileUpload,
  ProjectApiKeyList,
  ResponsesCompatibilityRequest,
  ResponsesCompatibilityResponse,
  ServiceAccount,
  ServiceAccountList,
  SpeechRequest,
  StreamingTranscriptionSessionConfig,
  StreamingTranscriptionSessionDescriptor,
  TokenCountRequest,
  TokenCountResponse,
  TranscriptResponse,
  TranscriptionRequest,
  UpdateHardBudgetRequest,
  UrlFileUpload,
  VideoJob,
  VideoRequest,
  VideoStatus,
} from './generated/types.gen';
import {
  assertInteractionRequestSafeIntegers,
  interactionProtocol,
  readInteractionResponse,
} from './interaction-validation';
import type { Event, InteractionRequest, InteractionResponse } from './interactions';
import { Stream, chatProtocol, typedEventProtocol, type Protocol } from './streaming';
import {
  Transport,
  requirePositive,
  type Call,
  type Exchange,
  type RequestOptions,
  type TransportOptions,
} from './transport';
import type { MessagesStreamEvent, ResponsesStreamEvent } from './types';
import {
  checkGrants,
  checkName,
  checkNanoUSD,
  checkPage,
  checkPositiveInteger,
  idempotencyKey,
  pathSegment,
} from './validation';

export type { RequestOptions } from './transport';

/** Options of a {@link PolarisClient}. */
export interface PolarisClientOptions extends TransportOptions {
  /** Largest JSON or text response in bytes (default 8 MiB). */
  maxJSONResponseBytes?: number | undefined;
  /** Largest file, audio, or video response in bytes (default 512 MiB). */
  maxBinaryResponseBytes?: number | undefined;
  /** Largest single event of a stream in bytes (default 16 MiB). */
  maxSSEEventBytes?: number | undefined;
}

/** Options of a call that creates something and must not do so twice. */
export interface IdempotentRequestOptions extends RequestOptions {
  /**
   * Identifies the operation. A repetition with the same key and the same body
   * returns the first result instead of creating a second resource. The SDK
   * creates a key if there is none, and adds it to every error of the call.
   */
  idempotencyKey?: string | undefined;
}

/** Page and filter of a project API key list. */
export interface ListProjectApiKeysOptions extends RequestOptions {
  includeRevoked?: boolean | undefined;
  /** Entries per page, 1 to 100, newest first. */
  limit?: number | undefined;
  /** `next_cursor` of the preceding page. */
  cursor?: string | undefined;
}

/** Page of a service account list. */
export interface ListServiceAccountsOptions extends RequestOptions {
  /** Entries per page, 1 to 100, newest first. */
  limit?: number | undefined;
  /** `next_cursor` of the preceding page. */
  cursor?: string | undefined;
}

/** Page and filter of a file list. */
export interface ListFilesOptions extends RequestOptions {
  /** Entries per page, 1 to 100. */
  limit?: number | undefined;
  /** ID of the last file of the preceding page. */
  after?: string | undefined;
  purpose?: FilePurpose | undefined;
}

/** Options of the model lists. */
export interface ModelListOptions extends RequestOptions {
  includeAliases?: boolean | undefined;
}

/** Query of an operation. Filters that are `undefined` are not sent. */
type Filters<Operation extends { query?: object }> = {
  [Name in keyof NonNullable<Operation['query']>]: NonNullable<Operation['query']>[Name] | undefined;
};

/** Filters of the usage of the current API key. */
export type UsageQuery = Filters<GetKeyUsageData>;

/** Filters of the operator usage report. */
export type AdminUsageQuery = Filters<GetAdminUsageData>;

/** Page and filters of the audit log. */
export type AuditEventQuery = Filters<ListAuditEventsData>;

/** A video that is still arriving. Read `body` to its end, cancel it, or call `abort`. */
export interface VideoContentStream {
  readonly body: ReadableStream<Uint8Array>;
  readonly contentType: string;
  /** Length in bytes, or `null` if the gateway did not state it. */
  readonly contentLength: number | null;
  /** Stops the download, also while something else reads `body`. */
  abort(): void;
}

const DEFAULT_MAX_JSON_RESPONSE_BYTES = 8 * 1024 * 1024;
const DEFAULT_MAX_BINARY_RESPONSE_BYTES = 512 * 1024 * 1024;
const DEFAULT_MAX_SSE_EVENT_BYTES = 16 * 1024 * 1024;

const JSON_MEDIA_TYPE = /[/+]json$/;
const VIDEO_MEDIA_TYPE = /^(video\/.+|(application|binary)\/octet-stream|)$/;

/**
 * PolarisClient calls one Polaris gateway. It can be shared by concurrent calls.
 *
 * ```ts
 * const client = new PolarisClient({ apiKey: process.env.POLARIS_API_KEY });
 * const { data } = await client.listModels();
 * ```
 */
export class PolarisClient {
  /** Gateway URL without a trailing slash. */
  readonly baseURL: string;
  private readonly transport: Transport;
  private readonly maxJSONResponseBytes: number;
  private readonly maxBinaryResponseBytes: number;
  private readonly maxSSEEventBytes: number;

  constructor(options: PolarisClientOptions = {}) {
    this.transport = new Transport(options);
    this.baseURL = this.transport.baseURL;
    this.maxJSONResponseBytes = requirePositive(
      options.maxJSONResponseBytes ?? DEFAULT_MAX_JSON_RESPONSE_BYTES,
      'maxJSONResponseBytes',
    );
    this.maxBinaryResponseBytes = requirePositive(
      options.maxBinaryResponseBytes ?? DEFAULT_MAX_BINARY_RESPONSE_BYTES,
      'maxBinaryResponseBytes',
    );
    this.maxSSEEventBytes = requirePositive(
      options.maxSSEEventBytes ?? DEFAULT_MAX_SSE_EVENT_BYTES,
      'maxSSEEventBytes',
    );
  }

  /** Runs an interaction and returns its complete response. */
  async createInteraction(body: InteractionRequest, options?: RequestOptions): Promise<InteractionResponse> {
    assertInteractionRequestSafeIntegers(body);
    const call = this.jsonCall('POST', '/v1/interactions', { body });
    return this.receive(call, options, async (exchange) => {
      const response = await exchange.json();
      return exchange.interpret(() => readInteractionResponse(response));
    });
  }

  /**
   * Runs an interaction and streams its events. Events of types that this version
   * does not know are passed on, so a `switch` needs a default branch for them.
   */
  async streamInteraction(body: InteractionRequest, options?: RequestOptions): Promise<Stream<Event>> {
    assertInteractionRequestSafeIntegers(body);
    return this.stream('/v1/interactions', body, interactionProtocol(), options);
  }

  /** Creates a chat completion. New code should use {@link createInteraction}. */
  async createChatCompletion(
    body: ChatCompletionRequest,
    options?: RequestOptions,
  ): Promise<ChatCompletionResponse> {
    return this.post('/v1/chat/completions', { ...body, stream: false }, options);
  }

  /** Streams a chat completion. New code should use {@link streamInteraction}. */
  async streamChatCompletion(
    body: ChatCompletionRequest,
    options?: RequestOptions,
  ): Promise<Stream<ChatCompletionChunk>> {
    return this.stream('/v1/chat/completions', { ...body, stream: true }, chatProtocol(), options);
  }

  /** Creates an OpenAI-style response. New code should use {@link createInteraction}. */
  async createResponse(
    body: ResponsesCompatibilityRequest,
    options?: RequestOptions,
  ): Promise<ResponsesCompatibilityResponse> {
    return this.post('/v1/responses', { ...body, stream: false }, options);
  }

  /** Streams an OpenAI-style response. New code should use {@link streamInteraction}. */
  async streamResponse(
    body: ResponsesCompatibilityRequest,
    options?: RequestOptions,
  ): Promise<Stream<ResponsesStreamEvent>> {
    const protocol = typedEventProtocol<ResponsesStreamEvent>(
      'response.completed',
      'response.failed',
      'response.incomplete',
    );
    return this.stream('/v1/responses', { ...body, stream: true }, protocol, options);
  }

  /** Creates an Anthropic-style message. New code should use {@link createInteraction}. */
  async createMessage(
    body: MessagesCompatibilityRequest,
    options?: RequestOptions,
  ): Promise<MessagesCompatibilityResponse> {
    checkPositiveInteger(body.max_tokens, 'max_tokens');
    return this.post('/v1/messages', { ...body, stream: false }, options);
  }

  /** Streams an Anthropic-style message. New code should use {@link streamInteraction}. */
  async streamMessage(
    body: MessagesCompatibilityRequest,
    options?: RequestOptions,
  ): Promise<Stream<MessagesStreamEvent>> {
    checkPositiveInteger(body.max_tokens, 'max_tokens');
    const protocol = typedEventProtocol<MessagesStreamEvent>('message_stop');
    return this.stream('/v1/messages', { ...body, stream: true }, protocol, options);
  }

  /** Creates embeddings for one or more inputs. */
  async createEmbedding(body: EmbeddingRequest, options?: RequestOptions): Promise<EmbeddingResponse> {
    return this.post('/v1/embeddings', body, options);
  }

  /** Counts the tokens that a request would use. */
  async countTokens(body: TokenCountRequest, options?: RequestOptions): Promise<TokenCountResponse> {
    return this.post('/v1/tokens/count', body, options);
  }

  /** Generates images from a prompt. */
  async createImageGeneration(body: ImageGenerationRequest, options?: RequestOptions): Promise<ImageResponse> {
    return this.post('/v1/images/generations', body, options);
  }

  /** Edits an image, optionally within a mask. */
  async createImageEdit(body: ImageEditRequest, options?: RequestOptions): Promise<ImageResponse> {
    const { image, mask, ...fields } = body;
    const form = new FormData();
    appendFile(form, 'image', image);
    if (mask !== undefined) appendFile(form, 'mask', mask);
    appendFields(form, fields);
    return this.post('/v1/images/edits', form, options);
  }

  /** Submits a video generation job. */
  async createVideoGeneration(body: VideoRequest, options?: IdempotentRequestOptions): Promise<VideoJob> {
    return this.create('/v1/videos', body, options);
  }

  /** Returns the state of a video job. */
  async getVideoGeneration(id: string, options?: RequestOptions): Promise<VideoStatus> {
    return this.get(`/v1/videos/${pathSegment(id)}`, {}, options);
  }

  /** Requests the cancellation of a video job. */
  async cancelVideoGeneration(id: string, options?: RequestOptions): Promise<void> {
    return this.delete(`/v1/videos/${pathSegment(id)}`, {}, options);
  }

  /** Downloads a finished video into memory. */
  async downloadVideoGeneration(id: string, options?: RequestOptions): Promise<ArrayBuffer> {
    return this.download(this.videoCall(id), options);
  }

  /** Opens a finished video for reading without keeping all of it in memory. */
  async openVideoGenerationContent(id: string, options?: RequestOptions): Promise<VideoContentStream> {
    const exchange = await this.transport.send(this.videoCall(id), options);
    const length = exchange.header('content-length');
    const body = new ReadableStream<Uint8Array>(
      {
        async pull(controller) {
          let chunk: Uint8Array | undefined;
          try {
            chunk = await exchange.read();
          } catch (error) {
            exchange.close();
            throw error;
          }
          if (chunk) {
            controller.enqueue(chunk);
          } else {
            exchange.close();
            controller.close();
          }
        },
        cancel: () => exchange.close(),
      },
      { highWaterMark: 0 },
    );
    return {
      body,
      contentType: exchange.mediaType || 'application/octet-stream',
      contentLength: length === undefined ? null : Number(length),
      abort: () => exchange.close(),
    };
  }

  /** Turns text into speech and returns the audio. */
  async createSpeech(body: SpeechRequest, options?: RequestOptions): Promise<ArrayBuffer> {
    return this.download({ ...this.binaryCall('POST', '/v1/audio/speech', 'audio/*'), body }, options);
  }

  /** Transcribes an audio file. The formats `text`, `srt`, and `vtt` return a string. */
  async createTranscription(
    body: TranscriptionRequest,
    options?: RequestOptions,
  ): Promise<TranscriptResponse | string> {
    const { file, ...fields } = body;
    const form = new FormData();
    appendFile(form, 'file', file);
    appendFields(form, fields);
    const call = { ...this.jsonCall('POST', '/v1/audio/transcriptions', { body: form }), mediaType: undefined };
    return this.receive(call, options, async (exchange) =>
      JSON_MEDIA_TYPE.test(exchange.mediaType)
        ? ((await exchange.json()) as TranscriptResponse)
        : exchange.text(),
    );
  }

  /** Creates a short-lived credential for a realtime audio WebSocket. */
  async createRealtimeSession(body: AudioSessionConfig, options?: RequestOptions): Promise<AudioSessionDescriptor> {
    return this.post('/v1/realtime/sessions', body, options);
  }

  /** Creates a short-lived credential for a live transcription WebSocket. */
  async createStreamingTranscriptionSession(
    body: StreamingTranscriptionSessionConfig,
    options?: RequestOptions,
  ): Promise<StreamingTranscriptionSessionDescriptor> {
    return this.post('/v1/audio/transcriptions/stream', body, options);
  }

  /** Uploads a file, or registers the HTTPS URL that the gateway loads it from. */
  async uploadFile(
    body: MultipartFileUpload | UrlFileUpload,
    options?: IdempotentRequestOptions,
  ): Promise<FileObject> {
    if ('url' in body) return this.create('/v1/files', body, options);
    const { file, ...fields } = body;
    const form = new FormData();
    appendFile(form, 'file', file, body.filename);
    appendFields(form, fields);
    return this.create('/v1/files', form, options);
  }

  /** Lists files. The next page starts `after` the last ID of this one. */
  async listFiles(options: ListFilesOptions = {}): Promise<FileList> {
    const { limit, after, purpose, ...requestOptions } = options;
    checkPage({ limit });
    return this.list('/v1/files', { limit, after, purpose }, requestOptions);
  }

  /** Returns the metadata of a file, with a short-lived URL of its content. */
  async getFile(id: string, options?: RequestOptions): Promise<FileObject> {
    return this.get(`/v1/files/${pathSegment(id)}`, {}, options);
  }

  /** Deletes a file. */
  async deleteFile(id: string, options?: RequestOptions): Promise<void> {
    return this.delete(`/v1/files/${pathSegment(id)}`, {}, options);
  }

  /** Downloads a file. */
  async downloadFile(id: string, options?: RequestOptions): Promise<ArrayBuffer> {
    return this.download(this.binaryCall('GET', `/v1/files/${pathSegment(id)}/content`, '*/*'), options);
  }

  /** Lists the models that the current key can use. */
  async listModels(options: ModelListOptions = {}): Promise<ModelList> {
    const { includeAliases, ...requestOptions } = options;
    return this.list('/v1/models', { include_aliases: includeAliases }, requestOptions);
  }

  /** Lists models with their declared capabilities and lifecycle. */
  async listModelCapabilities(options: ModelListOptions = {}): Promise<ModelList> {
    const { includeAliases, ...requestOptions } = options;
    return this.list('/v1/model-capabilities', { include_aliases: includeAliases }, requestOptions);
  }

  /** Returns the usage of the current API key. */
  async getUsage(query: UsageQuery = {}, options?: RequestOptions): Promise<KeyUsageReport> {
    const report = await this.get<KeyUsageReport>('/v1/usage', query, options);
    return { ...report, by_day: report.by_day ?? [], by_model: report.by_model ?? [] };
  }

  /** Returns the project that the current credential belongs to. */
  async getCurrentProject(options?: RequestOptions): Promise<CurrentProject> {
    return this.get('/v1/project', {}, options);
  }

  /** Returns who the current credential belongs to and what it may do. */
  async getCurrentPrincipal(options?: RequestOptions): Promise<CurrentPrincipal> {
    return this.get('/v1/auth/me', {}, options);
  }

  /** Creates a service account in the current project. */
  async createServiceAccount(
    body: CreateServiceAccountRequest,
    options?: IdempotentRequestOptions,
  ): Promise<ServiceAccount> {
    checkName(body.display_name, 'display_name');
    checkGrants(body);
    return this.create('/v1/service-accounts', body, options);
  }

  /** Lists the service accounts of the current project. */
  async listServiceAccounts(options: ListServiceAccountsOptions = {}): Promise<ServiceAccountList> {
    const { limit, cursor, ...requestOptions } = options;
    checkPage({ limit, cursor });
    return this.list('/v1/service-accounts', { limit, cursor }, requestOptions);
  }

  /** Revokes a service account together with its API keys. */
  async revokeServiceAccount(id: string, options?: RequestOptions): Promise<void> {
    return this.delete(`/v1/service-accounts/${pathSegment(id)}`, {}, options);
  }

  /**
   * Creates a project API key. The gateway returns the secret only for this call
   * and for repetitions with the same idempotency key.
   */
  async createProjectApiKey(
    body: CreateProjectApiKeyRequest,
    options?: IdempotentRequestOptions,
  ): Promise<CreatedProjectApiKey> {
    checkName(body.name, 'name');
    if (body.principal_id.trim() === '') throw new TypeError('principal_id is required');
    checkGrants(body);
    return this.create('/v1/api-keys', body, options);
  }

  /** Lists project API keys without their secrets. */
  async listProjectApiKeys(options: ListProjectApiKeysOptions = {}): Promise<ProjectApiKeyList> {
    const { includeRevoked, limit, cursor, ...requestOptions } = options;
    checkPage({ limit, cursor });
    return this.list('/v1/api-keys', { include_revoked: includeRevoked, limit, cursor }, requestOptions);
  }

  /** Revokes a project API key. */
  async revokeProjectApiKey(id: string, options?: RequestOptions): Promise<void> {
    return this.delete(`/v1/api-keys/${pathSegment(id)}`, {}, options);
  }

  /** Creates a hard budget. Its limit is a decimal string in nano-USD. */
  async createHardBudget(body: CreateHardBudgetRequest, options?: IdempotentRequestOptions): Promise<HardBudget> {
    checkName(body.name, 'name');
    checkNanoUSD(body.limit_nanos, 'limit_nanos');
    return this.create('/v1/budgets', body, options);
  }

  /** Lists all active hard budgets with their usage in the current window. */
  async listHardBudgets(options?: RequestOptions): Promise<HardBudgetList> {
    return this.list('/v1/budgets', {}, options);
  }

  /**
   * Changes the name and the limit of a hard budget, unless it changed since
   * `expected_version`. The budget keeps its ID, and what was already spent
   * counts against the new limit. `window` must be the current one.
   */
  async updateHardBudget(
    id: string,
    body: UpdateHardBudgetRequest,
    options?: RequestOptions,
  ): Promise<HardBudget> {
    checkName(body.name, 'name');
    checkNanoUSD(body.limit_nanos, 'limit_nanos');
    checkPositiveInteger(body.expected_version, 'expected_version');
    return this.json(this.jsonCall('PATCH', `/v1/budgets/${pathSegment(id)}`, { body }), options);
  }

  /** Archives a hard budget, unless it changed since `expectedVersion`. */
  async archiveHardBudget(id: string, expectedVersion: number, options?: RequestOptions): Promise<void> {
    checkPositiveInteger(expectedVersion, 'expectedVersion');
    return this.delete(`/v1/budgets/${pathSegment(id)}`, { expected_version: expectedVersion }, options);
  }

  /** Returns the usage report for operators. */
  async getAdminUsage(query: AdminUsageQuery = {}, options?: RequestOptions): Promise<AdminUsageReport> {
    const report = await this.get<AdminUsageReport>('/v1/admin/usage', query, options);
    return { ...report, rows: report.rows ?? [] };
  }

  /** Lists the audit log of the control plane, newest first. */
  async listAuditEvents(query: AuditEventQuery = {}, options?: RequestOptions): Promise<AuditEventList> {
    checkPage(query);
    return this.list('/v1/admin/audit-events', query, options);
  }

  /** Removes entries of the semantic cache, which only evaluation gateways have. */
  async purgeSemanticCache(body: CachePurgeRequest = {}, options?: RequestOptions): Promise<CachePurgeResponse> {
    return this.post('/v1/admin/cache/purge', body, options);
  }

  private get<T>(path: string, query: Call['query'], options?: RequestOptions): Promise<T> {
    return this.json(this.jsonCall('GET', path, { query }), options);
  }

  private post<T>(path: string, body: unknown, options?: RequestOptions): Promise<T> {
    return this.json(this.jsonCall('POST', path, { body }), options);
  }

  private create<T>(path: string, body: unknown, options: IdempotentRequestOptions = {}): Promise<T> {
    const key = idempotencyKey(options.idempotencyKey);
    return this.json({ ...this.jsonCall('POST', path, { body }), idempotencyKey: key }, options);
  }

  /** The gateway may send an empty list as null. */
  private async list<T extends { data: unknown[] }>(
    path: string,
    query: Call['query'],
    options?: RequestOptions,
  ): Promise<T> {
    const page = await this.get<T>(path, query, options);
    return { ...page, data: page.data ?? [] };
  }

  private async delete(path: string, query: Call['query'], options?: RequestOptions): Promise<void> {
    const call = { ...this.jsonCall('DELETE', path, { query }), mediaType: undefined };
    const exchange = await this.transport.send(call, options);
    await exchange.drain();
  }

  private json<T>(call: Call, options?: RequestOptions): Promise<T> {
    return this.receive(call, options, (exchange) => exchange.json() as Promise<T>);
  }

  private download(call: Call, options?: RequestOptions): Promise<ArrayBuffer> {
    return this.receive(call, options, (exchange) => exchange.arrayBuffer());
  }

  private async receive<T>(
    call: Call,
    options: RequestOptions | undefined,
    read: (exchange: Exchange) => Promise<T>,
  ): Promise<T> {
    const exchange = await this.transport.send(call, options);
    try {
      return await read(exchange);
    } finally {
      exchange.close();
    }
  }

  private async stream<T>(
    path: string,
    body: unknown,
    protocol: Protocol<T>,
    options?: RequestOptions,
  ): Promise<Stream<T>> {
    const exchange = await this.transport.send(
      {
        method: 'POST',
        path,
        body,
        accept: 'text/event-stream',
        mediaType: /^text\/event-stream$/,
        maxBytes: Infinity,
        streaming: true,
      },
      options,
    );
    return new Stream(exchange, protocol, this.maxSSEEventBytes);
  }

  private jsonCall(method: Call['method'], path: string, content: Pick<Call, 'body' | 'query'>): Call {
    return {
      method,
      path,
      ...content,
      accept: 'application/json',
      mediaType: JSON_MEDIA_TYPE,
      maxBytes: this.maxJSONResponseBytes,
    };
  }

  private binaryCall(method: Call['method'], path: string, accept: string): Call {
    return { method, path, accept, maxBytes: this.maxBinaryResponseBytes, streaming: true };
  }

  private videoCall(id: string): Call {
    const path = `/v1/videos/${pathSegment(id)}/content`;
    return { ...this.binaryCall('GET', path, 'video/*, application/octet-stream'), mediaType: VIDEO_MEDIA_TYPE };
  }
}

function appendFields(form: FormData, fields: Record<string, string | number | undefined>): void {
  for (const [name, value] of Object.entries(fields)) {
    if (value !== undefined && value !== '') form.append(name, String(value));
  }
}

function appendFile(form: FormData, name: string, file: Blob | File, filename?: string): void {
  form.append(name, file, filename ?? ('name' in file ? file.name : name));
}
