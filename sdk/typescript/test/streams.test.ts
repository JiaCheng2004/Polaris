import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { APIError, RequestError, type PolarisClient, type RequestOptions } from '../src/index';
import {
  clientWith,
  collect,
  event,
  failure,
  frame,
  interactionRequest,
  jsonResponse,
  openResponse,
  streamResponse,
  textEvents,
} from './helpers';

type Open = (client: PolarisClient, options?: RequestOptions) => Promise<AsyncIterable<unknown>>;

const chatChunk = (content: string, finish_reason: string | null = null, index = 0) => ({
  id: 'chat_1',
  choices: [{ index, delta: { content }, finish_reason }],
});

/** A complete stream of every protocol. */
const protocols: Array<{ name: string; open: Open; events: unknown[] }> = [
  {
    name: 'interactions',
    open: (client, options) => client.streamInteraction(interactionRequest, options),
    events: textEvents,
  },
  {
    name: 'chat completions',
    open: (client, options) => client.streamChatCompletion({ model: 'm', messages: [] }, options),
    events: [chatChunk('Grüße, '), chatChunk('世界 👋\n'), chatChunk('', 'stop')],
  },
  {
    name: 'responses',
    open: (client, options) => client.streamResponse({ model: 'm', input: 'hi' }, options),
    events: [
      { type: 'response.output_text.delta', sequence_number: 0, delta: 'Grüße, 世界 👋\n' },
      { type: 'response.completed', sequence_number: 1 },
    ],
  },
  {
    name: 'messages',
    open: (client, options) => client.streamMessage({ model: 'm', messages: [], max_tokens: 8 }, options),
    events: [
      { type: 'content_block_delta', index: 0, delta: { text: 'Grüße, 世界 👋\n' } },
      { type: 'message_stop' },
    ],
  },
];

describe.each(protocols)('stream of $name', ({ open, events }) => {
  const text = events.map(frame).join('');
  const read = async (...chunks: Array<string | Uint8Array>) =>
    collect(await open(clientWith(() => streamResponse(...chunks))));

  it('yields every event, with and without [DONE]', async () => {
    expect(await read(text)).toEqual(events);
    expect(await read(`${text}data: [DONE]\n\n`)).toEqual(events);
    expect(await read(`${text}data: [DONE]`)).toEqual(events);
    expect(await read(text.trimEnd())).toEqual(events);
  });

  it('does not depend on where the chunks end', async () => {
    const named = events.map((value) => `event: name\n${frame(value)}: keep-alive\n\n`).join('');
    for (const variant of [text, named, named.replaceAll('\n', '\r\n')]) {
      const bytes = new TextEncoder().encode(variant);
      expect(await read(...Array.from(bytes, (byte) => new Uint8Array([byte])))).toEqual(events);
      for (let position = 1; position < bytes.length; position += 7) {
        expect(await read(bytes.subarray(0, position), bytes.subarray(position))).toEqual(events);
      }
    }
  });

  it('reads an event that is spread over several data lines', async () => {
    const spread = events
      .map((value) => `data: ${JSON.stringify(value, null, 2).replaceAll('\n', '\ndata: ')}\n\n`)
      .join('');
    expect(await read(spread)).toEqual(events);
  });

  it('fails if the stream ends before its final event', async () => {
    const start = events.slice(0, -1).map(frame).join('');
    for (const cut of ['', start, `${start}data: [DONE]\n\n`]) {
      const error = await failure(read(cut));
      expect(error).toBeInstanceOf(RequestError);
      expect(error).toMatchObject({ code: 'invalid_response', requestId: 'request_1' });
    }
  });

  it('fails on data that is not an event', async () => {
    for (const data of ['{"cut', 'null', '[]', '"text"', '5']) {
      const error = await failure(read(frame(events[0]), `data: ${data}\n\n`, text));
      expect(error).toMatchObject({ name: 'RequestError', code: 'invalid_response', requestId: 'request_1' });
    }
  });

  it('keeps every detail of an error in the middle of the stream', async () => {
    const body = {
      type: 'rate_limit_error',
      code: 'provider_rate_limited',
      message: 'Too many requests',
      param: 'model',
      details: { limit: 5 },
    };
    const seen: unknown[] = [];
    const client = clientWith(() =>
      streamResponse(frame(events[0]), frame({ error: body }), 'data: [DONE]\n\n'),
    );

    const error = await failure(
      (async () => {
        for await (const value of await open(client)) seen.push(value);
      })(),
    );

    expect(seen).toEqual([events[0]]);
    expect(error).toBeInstanceOf(APIError);
    expect(error).toMatchObject({ ...body, status: 429, requestId: 'request_1' });
  });

  it('reports an error before the stream as the response', async () => {
    const client = clientWith(() =>
      jsonResponse(
        { error: { type: 'overloaded', code: 'provider_unavailable', message: 'Try again' } },
        { status: 503, headers: { 'retry-after': '7', 'x-request-id': 'request_2' } },
      ),
    );

    const error = await failure(open(client));

    expect(error).toBeInstanceOf(APIError);
    expect(error).toMatchObject({
      status: 503,
      type: 'overloaded',
      code: 'provider_unavailable',
      message: 'Try again',
      requestId: 'request_2',
      retryAfterMs: 7000,
    });
  });

  it('rejects a response that is not an event stream', async () => {
    const error = await failure(open(clientWith(() => jsonResponse({}))));
    expect(error).toMatchObject({ code: 'invalid_response' });
  });

  it('reports a broken connection', async () => {
    const server = openResponse();
    const reading = collect(await open(clientWith(() => server.response)));
    server.send(frame(events[0]));
    server.fail(new TypeError('terminated'));

    expect(await failure(reading)).toMatchObject({
      code: 'network_error',
      requestId: 'request_1',
      cause: { message: 'terminated' },
    });
  });

  it('stops when the caller aborts', async () => {
    const server = openResponse();
    const caller = new AbortController();
    const reading = collect(await open(clientWith(() => server.response), { signal: caller.signal }));
    server.send(frame(events[0]));
    await vi.waitFor(() => expect(server.response.bodyUsed).toBe(true));
    caller.abort('enough');

    const error = await failure(reading);

    expect(error).toBeInstanceOf(RequestError);
    expect(error).toMatchObject({ code: 'aborted', requestId: 'request_1', cause: 'enough' });
    expect(server.state.cancelled).toBe(true);
  });

  it('cancels the request when the loop ends early', async () => {
    const server = openResponse();
    const stream = await open(clientWith(() => server.response));
    server.send(frame(events[0]));

    for await (const _ of stream) break;

    expect(server.state.cancelled).toBe(true);
    expect(await collect(stream)).toEqual([]);
  });
});

describe('errors inside a stream', () => {
  const read = (value: unknown) =>
    failure(
      collect(clientStream(streamResponse(frame(value)))),
    );
  async function* clientStream(response: Response) {
    yield* await clientWith(() => response).streamResponse({ model: 'm', input: 'hi' });
  }

  it('reads the shapes of all compatibility protocols', async () => {
    expect(await read({ type: 'error', error: { type: 'overloaded', message: 'busy' } })).toMatchObject({
      name: 'APIError',
      status: 503,
      type: 'overloaded',
      message: 'busy',
    });
    expect(await read({ type: 'error', code: 'server_error', message: 'broken', param: null })).toMatchObject({
      name: 'APIError',
      status: 0,
      type: 'api_error',
      code: 'server_error',
      message: 'broken',
      param: undefined,
    });
    expect(await read({ error: {} })).toMatchObject({
      name: 'APIError',
      status: 0,
      type: 'api_error',
      message: 'The gateway reported an error',
    });
  });

  it.each([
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
    ['future_error', 0],
    ['constructor', 0],
  ])('derives the status of %s', async (type, status) => {
    expect(await read({ error: { type, message: 'x' } })).toMatchObject({ type, status });
  });
});

describe('canonical error events', () => {
  it('are part of the stream', async () => {
    const events = [
      textEvents[0]!,
      event(1, 'error', { error: { code: 'provider_error', message: 'broken' } }),
      event(2, 'interaction.failed', {
        state: { status: 'failed' },
        error: { code: 'provider_error', message: 'broken' },
      }),
    ];
    const client = clientWith(() => streamResponse(events.map(frame).join('')));

    expect(await collect(await client.streamInteraction(interactionRequest))).toEqual(events);
  });
});

describe('chat stream', () => {
  const read = async (...chunks: unknown[]) =>
    collect(
      await clientWith(() => streamResponse(chunks.map(frame).join(''))).streamChatCompletion({
        model: 'm',
        messages: [],
      }),
    );

  it('ends only when every choice has a finish reason', async () => {
    const chunks = [chatChunk('a'), chatChunk('b', null, 1), chatChunk('', 'stop')];
    expect(await failure(read(...chunks))).toMatchObject({ code: 'invalid_response' });
    expect(await read(...chunks, chatChunk('', 'stop', 1))).toHaveLength(4);
    expect(await failure(read(chatChunk('a', '')))).toMatchObject({ code: 'invalid_response' });
    expect(await failure(read({ choices: [] }))).toMatchObject({ code: 'invalid_response' });
  });

  it('passes on chunks after the finish reason and chunks without choices', async () => {
    const usage = { total_tokens: 3 };
    const chunks = await read(chatChunk('a', 'stop'), { usage }, { choices: null, usage }, chatChunk('late'));
    expect(chunks.map((chunk) => chunk.choices.length)).toEqual([1, 0, 0, 1]);
    expect(chunks[1]).toMatchObject({ usage });
  });

  it('passes on the fragments of tool calls', async () => {
    const fragments = [
      {
        index: 0,
        id: 'call_1',
        type: 'function',
        function: { name: 'lookup', arguments: '' },
        extra_content: { google: { thought_signature: 'c2ln' } },
      },
      { index: 0, function: { arguments: '{"q":' } },
      { index: 0, function: { arguments: '1}' } },
    ];
    const chunks = await read(
      ...fragments.map((fragment) => ({ choices: [{ index: 0, delta: { tool_calls: [fragment] } }] })),
      chatChunk('', 'tool_calls'),
    );
    const received = chunks.flatMap((chunk) => chunk.choices[0]?.delta.tool_calls ?? []);
    expect(received).toEqual(fragments);
  });

  it('passes on the citations that come with the finish reason', async () => {
    const citations = [{ kind: 'web', title: 'Atlas', url: 'https://example.com/atlas' }];
    const chunks = await read(chatChunk('Paris'), {
      choices: [{ index: 0, delta: {}, finish_reason: 'stop', citations }],
    });
    expect(chunks[1]?.choices[0]).toMatchObject({ citations });
  });
});

describe('close', () => {
  it('ends a pending loop without an error', async () => {
    const server = openResponse();
    const stream = await clientWith(() => server.response).streamInteraction(interactionRequest);
    const reading = collect(stream);
    server.send(frame(textEvents[0]));

    stream.close();
    stream.close();

    expect((await reading).length).toBeLessThanOrEqual(1);
    expect(server.state.cancelled).toBe(true);
  });

  it('works before the stream is read', async () => {
    const server = openResponse();
    const stream = await clientWith(() => server.response).streamInteraction(interactionRequest);

    stream.close();

    expect(server.state.cancelled).toBe(true);
    expect(await collect(stream)).toEqual([]);
  });
});

describe('time limits of a stream', () => {
  beforeEach(() => void vi.useFakeTimers());
  afterEach(() => void vi.useRealTimers());

  const [created, ...rest] = textEvents;
  const minute = 60_000;

  it('lets a healthy stream run for longer than the timeout', async () => {
    const server = openResponse();
    const client = clientWith(() => server.response);
    const reading = collect(await client.streamInteraction(interactionRequest));

    server.send(frame(created));
    for (let elapsed = 0; elapsed < 30 * minute; elapsed += minute / 4) {
      await vi.advanceTimersByTimeAsync(minute / 4);
      server.send(': keep-alive\n\n');
    }
    server.send(rest.map(frame).join(''));
    server.end();

    expect(await reading).toEqual(textEvents);
  });

  it('counts every byte as data', async () => {
    const server = openResponse();
    const client = clientWith(() => server.response, { streamIdleTimeoutMs: 100 });
    const reading = collect(await client.streamInteraction(interactionRequest));

    for (const byte of textEvents.map(frame).join('').replace(/[^\0-\x7f]/gu, '?')) {
      await vi.advanceTimersByTimeAsync(99);
      server.send(byte);
    }
    server.end();

    expect(await reading).toHaveLength(textEvents.length);
  });

  it('gives up on a stream that has gone silent', async () => {
    const server = openResponse();
    const reading = failure(
      collect(await clientWith(() => server.response).streamInteraction(interactionRequest)),
    );
    server.send(frame(created));
    let settled = false;
    void reading.then(() => (settled = true));

    await vi.advanceTimersByTimeAsync(minute - 1);
    expect(settled).toBe(false);
    await vi.advanceTimersByTimeAsync(1);

    expect(await reading).toMatchObject({
      code: 'timeout',
      message: 'No data arrived for 60000 ms',
      requestId: 'request_1',
    });
    expect(server.state.cancelled).toBe(true);
  });

  it('does not count the time that the caller needs', async () => {
    const server = openResponse();
    const stream = await clientWith(() => server.response).streamInteraction(interactionRequest);
    for (const value of textEvents) server.send(frame(value));
    server.end();

    await vi.advanceTimersByTimeAsync(10 * minute);
    const seen: unknown[] = [];
    for await (const value of stream) {
      seen.push(value);
      await vi.advanceTimersByTimeAsync(10 * minute);
    }

    expect(seen).toEqual(textEvents);
  });

  it('can be changed for the client and for one call, or turned off', async () => {
    const wait = async (clientLimit: number | undefined, callLimit: number | undefined, elapsed: number) => {
      const server = openResponse();
      const client = clientWith(() => server.response, { streamIdleTimeoutMs: clientLimit });
      const reading = failure(
        collect(await client.streamInteraction(interactionRequest, { streamIdleTimeoutMs: callLimit })),
      );
      await vi.advanceTimersByTimeAsync(elapsed);
      server.fail(new Error('still running'));
      return reading;
    };

    expect(await wait(50, undefined, 50)).toMatchObject({ code: 'timeout' });
    expect(await wait(50, 100, 99)).toMatchObject({ code: 'network_error' });
    expect(await wait(50, 100, 100)).toMatchObject({ code: 'timeout' });
    expect(await wait(Infinity, undefined, 24 * 60 * minute)).toMatchObject({ code: 'network_error' });
    expect(await wait(undefined, 2 ** 40, 24 * 60 * minute)).toMatchObject({ code: 'network_error' });
  });

  it('limits the wait for the response headers', async () => {
    const client = clientWith(
      (_url, { signal }) =>
        new Promise((_resolve, reject) =>
          signal!.addEventListener('abort', () => reject(signal!.reason)),
        ),
    );
    const opening = failure(client.streamInteraction(interactionRequest, { timeoutMs: 100 }));

    await vi.advanceTimersByTimeAsync(100);

    expect(await opening).toMatchObject({ code: 'timeout', message: 'The request timed out after 100 ms' });
  });

  it('waits only a moment for the response to end after the final event', async () => {
    const server = openResponse();
    const reading = collect(await clientWith(() => server.response).streamInteraction(interactionRequest));
    server.send(textEvents.map(frame).join(''));

    await vi.advanceTimersByTimeAsync(100);

    expect(await reading).toEqual(textEvents);
    expect(server.state.cancelled).toBe(true);
  });

  it('leaves no timer behind', async () => {
    const complete = () => streamResponse(textEvents.map(frame).join(''));
    await collect(await clientWith(complete).streamInteraction(interactionRequest));
    for await (const _ of await clientWith(complete).streamInteraction(interactionRequest)) break;
    (await clientWith(complete).streamInteraction(interactionRequest)).close();
    await failure(clientWith(() => jsonResponse({})).streamInteraction(interactionRequest));

    expect(vi.getTimerCount()).toBe(0);
  });
});
