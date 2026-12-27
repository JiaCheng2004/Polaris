/// <reference types="node" />
import { createServer, type RequestListener } from 'node:http';
import type { AddressInfo } from 'node:net';
import { onTestFinished } from 'vitest';
import { PolarisClient, type Event, type InteractionRequest, type PolarisClientOptions } from '../src/index';

export interface TestServer {
  url: string;
  /** Number of connections that clients have opened. */
  connections: number;
}

/** Starts a gateway on a local port. It stops with the test. */
export async function startServer(handler: RequestListener): Promise<TestServer> {
  const server = createServer(handler);
  const result: TestServer = { url: '', connections: 0 };
  server.on('connection', () => (result.connections += 1));
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  onTestFinished(() => {
    server.close();
    server.closeAllConnections();
  });
  result.url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  return result;
}

/** Creates a client whose requests are answered by a function. */
export function clientWith(
  answer: (url: URL, init: RequestInit) => Response | Promise<Response>,
  options: PolarisClientOptions = {},
): PolarisClient {
  const fetch = async (url: string | URL | Request, init?: RequestInit) =>
    answer(new URL(String(url)), init ?? {});
  return new PolarisClient({ baseURL: 'https://gw.test', fetch, ...options });
}

export function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return Response.json(body, init);
}

/** Creates a streamed response that the test writes by hand. */
export function openResponse(contentType = 'text/event-stream') {
  const encoder = new TextEncoder();
  const state = { cancelled: false };
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const body = new ReadableStream<Uint8Array>({
    start: (created) => void (controller = created),
    cancel: () => void (state.cancelled = true),
  });
  return {
    state,
    response: new Response(body, {
      headers: { 'content-type': contentType, 'x-request-id': 'request_1' },
    }),
    send: (text: string) => controller.enqueue(encoder.encode(text)),
    end: () => controller.close(),
    fail: (error: Error) => controller.error(error),
  };
}

/** Creates a complete event stream from chunks of text or bytes. */
export function streamResponse(...chunks: Array<string | Uint8Array>): Response {
  const encoder = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(typeof chunk === 'string' ? encoder.encode(chunk) : chunk);
      }
      controller.close();
    },
  });
  return new Response(body, {
    headers: { 'content-type': 'text/event-stream; charset=utf-8', 'x-request-id': 'request_1' },
  });
}

export function frame(value: unknown): string {
  return `data: ${JSON.stringify(value)}\n\n`;
}

export async function collect<T>(events: AsyncIterable<T>): Promise<T[]> {
  const result: T[] = [];
  for await (const event of events) result.push(event);
  return result;
}

/** Returns what a promise rejects with. */
export function failure(promise: Promise<unknown>): Promise<unknown> {
  return promise.then(
    () => {
      throw new Error('expected a rejection');
    },
    (error: unknown) => error,
  );
}

export const interactionRequest: InteractionRequest = {
  protocol_version: 'v1',
  model: 'default-chat',
  input: [
    {
      id: 'input_1',
      type: 'message',
      message: { role: 'user', content: [{ type: 'input_text', text: 'Hello' }] },
    },
  ],
  output: { modalities: ['text'] },
};

/** Creates a canonical event. */
export function event(sequence: number, type: string, members: Record<string, unknown> = {}): Event {
  return {
    protocol_version: 'v1',
    id: `event_${sequence}`,
    sequence,
    type,
    timestamp: '2026-07-11T12:00:00Z',
    interaction_id: 'interaction_1',
    ...members,
  } as unknown as Event;
}

/** Where the events of the first content part belong. */
export const firstPart = { item_id: 'output_1', output_index: 0, content_index: 0 };

/** An interaction that writes text, as the gateway streams it. */
export const textEvents: Event[] = [
  event(0, 'interaction.created', {
    state: {
      status: 'created',
      requested_model: 'default-chat',
      resolved_provider: 'openai',
      resolved_model: 'gpt',
      created_at: '2026-07-11T12:00:00Z',
    },
  }),
  event(1, 'output_item.added', {
    item_id: 'output_1',
    output_index: 0,
    item: { id: 'output_1', type: 'message', message: { role: 'assistant', content: [] } },
  }),
  event(2, 'content_part.added', { ...firstPart, part: { type: 'output_text', text: '' } }),
  event(3, 'text.delta', { ...firstPart, delta: 'Grüße, 世界 👋\nnext line' }),
  event(4, 'interaction.completed', { state: { status: 'completed' } }),
];
