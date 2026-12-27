/** Fields of an {@link APIError}. */
export interface APIErrorFields {
  status: number;
  message?: string | undefined;
  type?: string | undefined;
  code?: string | undefined;
  param?: string | undefined;
  details?: unknown;
  requestId?: string | undefined;
  retryAfterMs?: number | undefined;
  idempotencyKey?: string | undefined;
}

/**
 * APIError is an error that the gateway reported, either as the response or
 * inside a stream that had already started.
 */
export class APIError extends Error {
  /**
   * HTTP status. For an error inside a stream it is derived from {@link type},
   * and it is 0 if this version does not know the type.
   */
  readonly status: number;
  /** Category, such as `rate_limit_error`. */
  readonly type: string;
  /** Stable reason within the category, such as `rate_limited`. */
  readonly code?: string | undefined;
  /** Request parameter that caused the error. */
  readonly param?: string | undefined;
  /** Structured details, such as the issues of an invalid interaction. */
  readonly details?: unknown;
  /** Identifies the request in the gateway's logs. */
  readonly requestId?: string | undefined;
  /** Time to wait before the next attempt, if the gateway stated one. */
  readonly retryAfterMs?: number | undefined;
  /**
   * Key that the request was sent with, if any. Send it again to repeat the same
   * operation.
   */
  readonly idempotencyKey?: string | undefined;

  constructor(fields: APIErrorFields) {
    super(fields.message ?? defaultMessage(fields.status));
    this.name = 'APIError';
    this.status = fields.status;
    this.type = fields.type ?? 'api_error';
    this.code = fields.code;
    this.param = fields.param;
    this.details = fields.details;
    this.requestId = fields.requestId;
    this.retryAfterMs = fields.retryAfterMs;
    this.idempotencyKey = fields.idempotencyKey;
  }
}

function defaultMessage(status: number): string {
  return status === 0
    ? 'The gateway reported an error'
    : `The gateway answered with HTTP ${status}`;
}

/** Why a request has no usable answer. */
export type RequestErrorCode = 'timeout' | 'aborted' | 'network_error' | 'invalid_response';

/**
 * RequestError reports a request without a usable answer, for example after a
 * broken connection, a timeout, or a cancellation. The gateway may have executed
 * the request.
 */
export class RequestError extends Error {
  readonly code: RequestErrorCode;
  /** Identifies the request in the gateway's logs. Missing if no response arrived. */
  readonly requestId?: string | undefined;
  /**
   * Key that the request was sent with, if any. Send it again to repeat the
   * request without executing it twice.
   */
  readonly idempotencyKey?: string | undefined;

  constructor(
    code: RequestErrorCode,
    message: string,
    fields: { cause?: unknown; requestId?: string | undefined; idempotencyKey?: string | undefined } = {},
  ) {
    super(message, fields.cause === undefined ? undefined : { cause: fields.cause });
    this.name = 'RequestError';
    this.code = code;
    this.requestId = fields.requestId;
    this.idempotencyKey = fields.idempotencyKey;
  }
}

/** Status that the gateway uses for an error type when no stream has started. */
const STATUS_BY_ERROR_TYPE: ReadonlyMap<string | undefined, number> = new Map([
  ['invalid_request_error', 400],
  ['capability_not_supported', 400],
  ['model_not_priced', 400],
  ['authentication_error', 401],
  ['permission_error', 403],
  ['model_not_found', 404],
  ['conflict_error', 409],
  ['rate_limit_error', 429],
  ['budget_exceeded', 429],
  ['internal_error', 500],
  ['provider_error', 502],
  ['overloaded', 503],
  ['timeout_error', 504],
]);

/**
 * Returns the error that a response body or a stream event reports, if any. The
 * compatibility protocols use different shapes:
 *
 * ```json
 * {"error":{"type":"…","message":"…"}}
 * {"type":"error","error":{"type":"…","message":"…"}}
 * {"type":"error","code":"…","message":"…"}
 * ```
 */
export function reportedError(value: unknown): APIErrorFields | undefined {
  if (!isRecord(value)) return undefined;
  if (isRecord(value['error'])) return errorFields(value['error'], nonBlank(value['error']['type']));
  if (value['type'] === 'error') return errorFields(value, undefined);
  return undefined;
}

function errorFields(error: Record<string, unknown>, type: string | undefined): APIErrorFields {
  return {
    status: STATUS_BY_ERROR_TYPE.get(type) ?? 0,
    type,
    message: nonBlank(error['message']),
    code: nonBlank(error['code']),
    param: nonBlank(error['param']),
    details: error['details'] ?? undefined,
  };
}

function nonBlank(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined;
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}
