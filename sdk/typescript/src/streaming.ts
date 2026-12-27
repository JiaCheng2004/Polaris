import { isRecord, reportedError, type APIErrorFields } from './errors';
import { SSEDecoder } from './sse';
import type { ChatCompletionChunk } from './generated/types.gen';
import type { Exchange } from './transport';

/** Whether a stream goes on after an event, can end there, or has ended. */
export type Progress = 'open' | 'may-end' | 'ended';

/**
 * Protocol reads the events of one stream in their order. It returns an event or
 * the error that the gateway reports in its place, and throws if the value is
 * neither.
 */
export type Protocol<T> = (
  value: unknown,
) => { event: T; progress: Progress } | { error: APIErrorFields };

/**
 * Stream yields the events of a streamed response. It can be read once. Leaving
 * the loop early cancels the request.
 *
 * ```ts
 * for await (const event of await client.streamInteraction(request)) {
 *   if (event.type === 'text.delta') process.stdout.write(event.delta);
 * }
 * ```
 */
export class Stream<T> implements AsyncIterable<T> {
  private readonly events: AsyncGenerator<T, void, undefined>;
  private closed = false;

  constructor(
    private readonly exchange: Exchange,
    protocol: Protocol<T>,
    maxEventBytes: number,
  ) {
    this.events = this.read(protocol, new SSEDecoder(maxEventBytes));
  }

  [Symbol.asyncIterator](): AsyncGenerator<T, void, undefined> {
    return this.events;
  }

  /** Cancels the request. A loop that still reads the stream ends without an error. */
  close(): void {
    this.closed = true;
    this.exchange.close();
  }

  private async *read(protocol: Protocol<T>, decoder: SSEDecoder): AsyncGenerator<T, void, undefined> {
    let progress: Progress = 'open';
    try {
      for await (const data of this.eventData(decoder)) {
        // Some protocols end with this marker and others with the response, so
        // both are accepted everywhere.
        if (data === '[DONE]') break;
        const next = this.exchange.interpret(() => protocol(JSON.parse(data)));
        if ('error' in next) throw this.exchange.apiError(next.error);
        progress = next.progress;
        yield next.event;
        if (progress === 'ended') break;
      }
      if (progress === 'open') {
        throw this.exchange.error('invalid_response', 'The stream ended before its final event');
      }
    } catch (error) {
      if (!this.closed) throw error;
    } finally {
      if (progress === 'open') this.exchange.close();
      else await this.exchange.drain();
    }
  }

  private async *eventData(decoder: SSEDecoder): AsyncGenerator<string, void, undefined> {
    for await (const chunk of this.exchange.chunks()) {
      yield* this.exchange.interpret(() => decoder.decode(chunk));
    }
    yield* this.exchange.interpret(() => decoder.end());
  }
}

/** Chat may end once every choice has a finish reason. */
export function chatProtocol(): Protocol<ChatCompletionChunk> {
  const finished = new Map<number, boolean>();
  return (value) => {
    const error = reportedError(value);
    if (error) return { error };
    const chunk = requireRecord(value) as ChatCompletionChunk;
    chunk.choices ??= [];
    for (const { index, finish_reason } of chunk.choices) {
      finished.set(index, finished.get(index) || Boolean(finish_reason));
    }
    const complete = finished.size > 0 && [...finished.values()].every(Boolean);
    return { event: chunk, progress: complete ? 'may-end' : 'open' };
  };
}

/** A protocol whose events have a type, of which some end the stream. */
export function typedEventProtocol<T extends { type: string }>(...finalTypes: string[]): Protocol<T> {
  return (value) => {
    const error = reportedError(value);
    if (error) return { error };
    const event = requireRecord(value) as T;
    if (typeof event.type !== 'string' || event.type === '') throw new Error('an event has no type');
    return { event, progress: finalTypes.includes(event.type) ? 'ended' : 'open' };
  };
}

function requireRecord(value: unknown): Record<string, unknown> {
  if (!isRecord(value)) throw new Error('an event is not a JSON object');
  return value;
}
