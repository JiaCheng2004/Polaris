import { APIError, RequestError, reportedError, type APIErrorFields, type RequestErrorCode } from './errors';

const DEFAULT_BASE_URL = 'http://localhost:8080';
const DEFAULT_TIMEOUT_MS = 60_000;
const MAX_ERROR_BODY_BYTES = 64 * 1024;
const DRAIN_TIMEOUT_MS = 100;
/** A timer with a longer delay would fire at once. */
const MAX_TIMER_MS = 2 ** 31 - 1;

/** Cancellation and time limits of one call. */
export interface RequestOptions {
  /** Cancels the call, including a stream that is still being read. */
  signal?: AbortSignal | undefined;
  /** Replaces the client's `timeoutMs` for this call. */
  timeoutMs?: number | undefined;
  /** Replaces the client's `streamIdleTimeoutMs` for this call. */
  streamIdleTimeoutMs?: number | undefined;
}

/** Where and how requests are sent. */
export interface TransportOptions {
  /** API key, sent as a bearer token. */
  apiKey?: string | undefined;
  /** Gateway URL, with or without a path (default `http://localhost:8080`). */
  baseURL?: string | undefined;
  /**
   * Time limit of a call in milliseconds, one minute by default. It covers
   * sending the request, so raise it for large uploads, and reading the response.
   * For streams and for file, audio, and video downloads it ends with the
   * response headers, and `streamIdleTimeoutMs` applies from then on. `Infinity`
   * turns it off.
   */
  timeoutMs?: number | undefined;
  /**
   * Longest wait for the next data of a stream or download in milliseconds, one
   * minute by default. The gateway's heartbeats count as data. `Infinity` turns
   * it off.
   */
  streamIdleTimeoutMs?: number | undefined;
  /** Replaces the global `fetch`. It must honor `signal` and `redirect`. */
  fetch?: typeof globalThis.fetch | undefined;
  /** Headers added to every request. */
  defaultHeaders?: ConstructorParameters<typeof Headers>[0];
}

/** One request to the gateway, and what its response must look like. */
export interface Call {
  method: 'GET' | 'POST' | 'PATCH' | 'DELETE';
  path: string;
  query?: Readonly<Record<string, string | number | boolean | undefined>> | undefined;
  /** A form is sent as it is, and any other value as JSON. */
  body?: unknown;
  idempotencyKey?: string;
  accept: string;
  /** Media types that the caller can read. */
  mediaType?: RegExp | undefined;
  maxBytes: number;
  /** The response may take any time, as long as data keeps arriving. */
  streaming?: boolean;
}

/** Transport sends requests to one gateway. */
export class Transport {
  readonly baseURL: string;
  private readonly origin: string;
  /** Contains the API key. A private field does not show when somebody logs the client. */
  readonly #headers: Headers;
  private readonly fetch: typeof globalThis.fetch;
  private readonly timeoutMs: number;
  private readonly streamIdleTimeoutMs: number;

  constructor(options: TransportOptions) {
    const url = parseBaseURL(options.baseURL ?? DEFAULT_BASE_URL);
    this.origin = url.origin;
    this.baseURL = url.origin + url.pathname.replace(/\/+$/, '');
    this.#headers = new Headers(options.defaultHeaders);
    const apiKey = options.apiKey?.trim();
    if (apiKey) {
      // Checked here because Headers would quote the key in its error message.
      if (!/^[\x21-\x7e]+$/.test(apiKey)) {
        throw new TypeError('apiKey must consist of printable ASCII characters');
      }
      this.#headers.set('Authorization', `Bearer ${apiKey}`);
    }
    this.fetch = options.fetch ?? globalThis.fetch;
    this.timeoutMs = requirePositive(options.timeoutMs ?? DEFAULT_TIMEOUT_MS, 'timeoutMs');
    this.streamIdleTimeoutMs = requirePositive(
      options.streamIdleTimeoutMs ?? DEFAULT_TIMEOUT_MS,
      'streamIdleTimeoutMs',
    );
  }

  /**
   * Sends a request and returns its successful response, which the caller must
   * close. Any other response is thrown as an {@link APIError}.
   */
  async send(call: Call, options: RequestOptions = {}): Promise<Exchange> {
    const exchange = new Exchange(
      call,
      requirePositive(options.timeoutMs ?? this.timeoutMs, 'timeoutMs'),
      requirePositive(options.streamIdleTimeoutMs ?? this.streamIdleTimeoutMs, 'streamIdleTimeoutMs'),
      options.signal,
    );
    try {
      const response = await exchange.open(this.fetch, this.url(call), this.init(call));
      if (response.redirected || (response.url !== '' && !response.url.startsWith(`${this.origin}/`))) {
        throw exchange.error('invalid_response', 'The response came from a redirect or another origin');
      }
      if (!response.ok) throw await exchange.readAPIError();
      exchange.accept();
      return exchange;
    } catch (error) {
      exchange.close();
      throw error;
    }
  }

  private url(call: Call): URL {
    const url = new URL(this.baseURL + call.path);
    for (const [name, value] of Object.entries(call.query ?? {})) {
      if (value !== undefined) url.searchParams.set(name, String(value));
    }
    return url;
  }

  private init(call: Call): RequestInit {
    const headers = new Headers(this.#headers);
    headers.set('Accept', call.accept);
    if (call.idempotencyKey !== undefined) headers.set('Idempotency-Key', call.idempotencyKey);
    // For a form, fetch sets the content type together with its boundary.
    headers.delete('Content-Type');
    // Following a redirect could send the API key to another host.
    const init: RequestInit = { method: call.method, headers, redirect: 'error' };
    if (call.body instanceof FormData) {
      init.body = call.body;
    } else if (call.body !== undefined) {
      headers.set('Content-Type', 'application/json');
      init.body = JSON.stringify(call.body);
    }
    return init;
  }
}

/**
 * Exchange is one request and its response. Closing it before the end of the
 * response cancels the request.
 */
export class Exchange {
  private readonly controller = new AbortController();
  private response: Response | undefined;
  private reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private maxBytes: number;
  private receivedBytes = 0;
  private streaming = false;
  private complete = false;

  constructor(
    private readonly call: Call,
    private readonly timeoutMs: number,
    private readonly streamIdleTimeoutMs: number,
    private readonly callerSignal: AbortSignal | undefined,
  ) {
    this.maxBytes = call.maxBytes;
    if (callerSignal?.aborted) this.onCallerAbort();
    else callerSignal?.addEventListener('abort', this.onCallerAbort, { once: true });
  }

  /** Sends the request and returns once the response headers have arrived. */
  async open(fetch: typeof globalThis.fetch, url: URL, init: RequestInit): Promise<Response> {
    this.startTimer(this.timeoutMs, `The request timed out after ${this.timeoutMs} ms`);
    try {
      this.controller.signal.throwIfAborted();
      this.response = await fetch(url, { ...init, signal: this.controller.signal });
    } catch (cause) {
      throw this.failure(cause);
    }
    this.reader = this.response.body?.getReader();
    this.complete = this.reader === undefined;
    return this.response;
  }

  /** Checks the headers of a successful response against the call. */
  accept(): void {
    const { mediaType, maxBytes, streaming = false } = this.call;
    if (mediaType && !mediaType.test(this.mediaType)) {
      throw this.error('invalid_response', `Unexpected response Content-Type "${this.header('content-type') ?? ''}"`);
    }
    if (Number(this.header('content-length')) > maxBytes) throw this.tooLarge();
    this.streaming = streaming;
    if (streaming) clearTimeout(this.timer);
  }

  header(name: string): string | undefined {
    return this.response?.headers.get(name) ?? undefined;
  }

  /** The response's media type in lower case, without parameters. */
  get mediaType(): string {
    return (this.header('content-type') ?? '').replace(/;.*/, '').trim().toLowerCase();
  }

  /** Returns the next chunk of the response, or undefined at its end. */
  async read(): Promise<Uint8Array | undefined> {
    if (this.complete || !this.reader) return undefined;
    if (this.streaming) {
      this.startTimer(this.streamIdleTimeoutMs, `No data arrived for ${this.streamIdleTimeoutMs} ms`);
    }
    let result: ReadableStreamReadResult<Uint8Array>;
    try {
      result = await this.reader.read();
      this.controller.signal.throwIfAborted();
    } catch (cause) {
      throw this.failure(cause);
    } finally {
      if (this.streaming) clearTimeout(this.timer);
    }
    this.complete = result.done;
    this.receivedBytes += result.value?.byteLength ?? 0;
    if (this.receivedBytes > this.maxBytes) throw this.tooLarge();
    return result.value;
  }

  /** Yields the chunks of the response until its end. */
  async *chunks(): AsyncGenerator<Uint8Array, void, undefined> {
    for (let chunk = await this.read(); chunk; chunk = await this.read()) yield chunk;
  }

  async arrayBuffer(): Promise<ArrayBuffer> {
    const chunks: Uint8Array[] = [];
    for await (const chunk of this.chunks()) chunks.push(chunk);
    const bytes = new Uint8Array(this.receivedBytes);
    let offset = 0;
    for (const chunk of chunks) {
      bytes.set(chunk, offset);
      offset += chunk.byteLength;
    }
    return bytes.buffer;
  }

  async text(): Promise<string> {
    const bytes = await this.arrayBuffer();
    return this.interpret(() => new TextDecoder('utf-8', { fatal: true }).decode(bytes));
  }

  async json(): Promise<unknown> {
    const text = await this.text();
    return this.interpret(() => JSON.parse(text) as unknown);
  }

  /** Runs a step that reads received data. If it fails, the data is invalid. */
  interpret<T>(step: () => T): T {
    try {
      return step();
    } catch (cause) {
      const reason = cause instanceof Error ? cause.message : String(cause);
      throw this.error('invalid_response', `The gateway sent invalid data: ${reason}`, cause);
    }
  }

  /** Reads the error that an unsuccessful response reports. */
  async readAPIError(): Promise<APIError> {
    this.maxBytes = MAX_ERROR_BODY_BYTES;
    let body: unknown;
    try {
      body = await this.json();
    } catch {
      // The status must do if the body is missing, too long, cut off, or no JSON.
    }
    return this.apiError({
      ...reportedError(body),
      status: this.response?.status ?? 0,
      retryAfterMs: parseRetryAfter(this.header('retry-after')),
    });
  }

  apiError(fields: APIErrorFields): APIError {
    return new APIError({
      ...fields,
      requestId: this.header('x-request-id'),
      idempotencyKey: this.call.idempotencyKey,
    });
  }

  error(code: RequestErrorCode, message: string, cause?: unknown): RequestError {
    return new RequestError(code, message, {
      cause,
      requestId: this.header('x-request-id'),
      idempotencyKey: this.call.idempotencyKey,
    });
  }

  /**
   * Reads what is left of a response whose result is already known, because only
   * then can its connection be used again. Gives up after a moment.
   */
  async drain(): Promise<void> {
    const timer = setTimeout(() => this.close(), DRAIN_TIMEOUT_MS);
    try {
      while (await this.read());
    } catch {
      // Only the reuse of the connection is lost.
    } finally {
      clearTimeout(timer);
      this.close();
    }
  }

  close(): void {
    clearTimeout(this.timer);
    this.callerSignal?.removeEventListener('abort', this.onCallerAbort);
    if (!this.complete) this.abort(this.error('aborted', 'The response was closed before its end'));
  }

  private readonly onCallerAbort = (): void => {
    this.abort(this.error('aborted', 'The caller aborted the request', this.callerSignal?.reason));
  };

  private abort(reason: RequestError): void {
    this.controller.abort(reason);
    // A custom fetch may not have connected the body to the signal.
    this.reader?.cancel(reason).catch(() => {});
  }

  private startTimer(delayMs: number, message: string): void {
    clearTimeout(this.timer);
    this.timer = setTimeout(
      () => this.abort(this.error('timeout', message)),
      Math.min(delayMs, MAX_TIMER_MS),
    );
  }

  private failure(cause: unknown): unknown {
    const { signal } = this.controller;
    return signal.aborted
      ? signal.reason
      : this.error('network_error', 'The connection to the gateway failed', cause);
  }

  private tooLarge(): RequestError {
    return this.error('invalid_response', `The response is larger than ${this.maxBytes} bytes`);
  }
}

function parseBaseURL(value: string): URL {
  const text = value.trim();
  if (!URL.canParse(text)) throw new TypeError('baseURL must be an absolute HTTP(S) URL');
  const url = new URL(text);
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    throw new TypeError('baseURL must use http or https');
  }
  if (url.username !== '' || url.password !== '' || /[?#]/.test(text)) {
    throw new TypeError('baseURL must not contain user info, a query, or a fragment');
  }
  return url;
}

/** Parses the whole seconds that the gateway sends. */
function parseRetryAfter(value: string | undefined): number | undefined {
  return value !== undefined && /^\d{1,9}$/.test(value.trim()) ? Number(value) * 1000 : undefined;
}

export function requirePositive(value: number, name: string): number {
  if (!(value > 0)) throw new TypeError(`${name} must be greater than zero`);
  return value;
}
