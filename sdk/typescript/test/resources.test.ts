import { describe, expect, it, vi } from 'vitest';
import type { IdempotentRequestOptions, PolarisClient } from '../src/index';
import { clientWith, failure, jsonResponse, openResponse, streamResponse } from './helpers';

const upload = { file: new Blob(['abc']), purpose: 'user_data' } as const;

describe('idempotency keys', () => {
  const creations: Array<{
    name: string;
    create: (client: PolarisClient, options?: IdempotentRequestOptions) => Promise<unknown>;
  }> = [
    {
      name: 'createVideoGeneration',
      create: (client, options) =>
        client.createVideoGeneration({ model: 'm', prompt: 'x', duration: 4 }, options),
    },
    { name: 'uploadFile', create: (client, options) => client.uploadFile(upload, options) },
    {
      name: 'uploadFile from a URL',
      create: (client, options) =>
        client.uploadFile({ url: 'https://files.test/a', filename: 'a', purpose: 'user_data' }, options),
    },
    {
      name: 'createServiceAccount',
      create: (client, options) => client.createServiceAccount({ display_name: 'worker' }, options),
    },
    {
      name: 'createProjectApiKey',
      create: (client, options) =>
        client.createProjectApiKey({ name: 'key', principal_id: 'principal_1' }, options),
    },
    {
      name: 'createHardBudget',
      create: (client, options) =>
        client.createHardBudget({ name: 'budget', limit_nanos: '1', window: 'monthly' }, options),
    },
  ];

  it.each(creations)('$name sends a key and reports it with every failure', async ({ create }) => {
    const sent: Array<string | null> = [];
    const failures = [
      () => jsonResponse({ error: { message: 'busy' } }, { status: 503 }),
      () => Promise.reject(new TypeError('connection lost')),
      () => new Response('{"cut', { headers: { 'content-type': 'application/json' } }),
    ];
    const client = clientWith((_url, init) => {
      sent.push(new Headers(init.headers).get('idempotency-key'));
      return failures[(sent.length - 1) % failures.length]!();
    });

    for (const code of [undefined, 'network_error', 'invalid_response']) {
      const error = await failure(create(client));
      expect(error).toMatchObject({ code, idempotencyKey: sent.at(-1) });
    }
    expect(new Set(sent).size).toBe(3);
    for (const key of sent) expect(key).toMatch(/^[0-9a-f]{32}$/);

    expect(await failure(create(client, { idempotencyKey: ' attempt 1 ' }))).toMatchObject({
      idempotencyKey: 'attempt 1',
    });
    expect(sent.at(-1)).toBe('attempt 1');
  });

  it('are checked before the request is sent', async () => {
    const respond = vi.fn(() => jsonResponse({}));
    const client = clientWith(respond);
    for (const idempotencyKey of ['', '  ', 'a\nb', 'schlüssel', 'x'.repeat(256)]) {
      for (const { create } of creations) {
        await expect(create(client, { idempotencyKey })).rejects.toThrow('idempotencyKey must contain');
      }
    }
    expect(respond).not.toHaveBeenCalled();
    await client.uploadFile(upload, { idempotencyKey: 'x'.repeat(255) });
    expect(respond).toHaveBeenCalledOnce();
  });

  it('are not sent where the gateway has no use for them', async () => {
    const respond = vi.fn((_url: URL, _init: RequestInit) => jsonResponse({}));
    const client = clientWith(respond);
    await client.createChatCompletion({ model: 'm', messages: [] });
    await client.createEmbedding({ model: 'm', input: 'x' });
    await client.updateHardBudget('budget_1', {
      name: 'budget',
      limit_nanos: '1',
      window: 'monthly',
      expected_version: 1,
    });
    await client.deleteFile('file_1');
    for (const [, init] of respond.mock.calls) {
      expect(new Headers(init.headers).has('idempotency-key')).toBe(false);
    }
  });
});

describe('lists', () => {
  it.each([null, undefined])('are never %s', async (empty) => {
    const client = clientWith(() =>
      jsonResponse({ object: 'list', data: empty, by_model: empty, by_day: empty, rows: empty }),
    );
    for (const list of [
      client.listFiles(),
      client.listModels(),
      client.listModelCapabilities(),
      client.listServiceAccounts(),
      client.listProjectApiKeys(),
      client.listHardBudgets(),
      client.listAuditEvents(),
    ]) {
      expect((await list).data).toEqual([]);
    }
    expect(await client.getUsage()).toMatchObject({ by_model: [], by_day: [] });
    expect((await client.getAdminUsage()).rows).toEqual([]);
  });

  it('send only the filters that are set', async () => {
    const requests: string[] = [];
    const client = clientWith((url) => {
      requests.push(url.pathname + url.search);
      return jsonResponse({ data: [] });
    });
    await client.listProjectApiKeys();
    await client.listProjectApiKeys({ includeRevoked: false, limit: 100 });
    await client.listAuditEvents({ kind: undefined, resource_type: 'a&b=c' });
    await client.getUsage({ from: '2026-01-01T00:00:00+02:00' });
    expect(requests).toEqual([
      '/v1/api-keys',
      '/v1/api-keys?include_revoked=false&limit=100',
      '/v1/admin/audit-events?resource_type=a%26b%3Dc',
      '/v1/usage?from=2026-01-01T00%3A00%3A00%2B02%3A00',
    ]);
  });
});

describe('createChatCompletion', () => {
  it('returns tool calls that can be sent back unchanged', async () => {
    const calls = [
      {
        id: 'call_1',
        type: 'function',
        function: { name: 'lookup', arguments: '{"id":1}' },
        extra_content: { google: { thought_signature: 'c2ln' } },
      },
    ];
    const answer = { message: { role: 'assistant', content: null, tool_calls: calls }, finish_reason: 'tool_calls' };
    const fetch = vi.fn(async (_url: unknown, _init?: RequestInit) => jsonResponse({ choices: [answer] }));
    const client = clientWith(fetch);
    const question = { role: 'user', content: 'Look it up.' } as const;

    const response = await client.createChatCompletion({ model: 'm', messages: [question] });
    const message = response.choices[0]!.message;
    const result = { role: 'tool', tool_call_id: 'call_1', content: 'found' } as const;
    await client.createChatCompletion({ model: 'm', messages: [question, message, result] });

    const body = JSON.parse(String(fetch.mock.calls[1]?.[1]?.body));
    expect(body.messages[1].tool_calls).toEqual(calls);
  });
});

describe('openVideoGenerationContent', () => {
  it('describes the video and loads it on demand', async () => {
    const read = vi.fn();
    const body = new ReadableStream<Uint8Array>(
      {
        pull(controller) {
          read();
          if (read.mock.calls.length > 2) controller.close();
          else controller.enqueue(new Uint8Array([read.mock.calls.length]));
        },
      },
      { highWaterMark: 0 },
    );
    const client = clientWith(
      () => new Response(body, { headers: { 'content-type': 'video/webm; codecs=vp9', 'content-length': '2' } }),
    );

    const video = await client.openVideoGenerationContent('video_1');

    expect(video).toMatchObject({ contentType: 'video/webm', contentLength: 2 });
    expect(read).not.toHaveBeenCalled();
    expect(new Uint8Array(await new Response(video.body).arrayBuffer())).toEqual(new Uint8Array([1, 2]));
  });

  it('accepts a response without a type or length, but nothing that is no video', async () => {
    const untyped = await clientWith(() => {
      const { body } = streamResponse('x');
      return new Response(body);
    }).openVideoGenerationContent('video_1');
    expect(untyped).toMatchObject({ contentType: 'application/octet-stream', contentLength: null });

    for (const type of ['text/html', 'application/json', 'video/']) {
      const client = clientWith(() => new Response('x', { headers: { 'content-type': type } }));
      expect(await failure(client.openVideoGenerationContent('video_1'))).toMatchObject({
        code: 'invalid_response',
      });
    }
  });

  it('stops the download when the video is larger than the limit', async () => {
    const server = openResponse('video/mp4');
    const client = clientWith(() => server.response, { maxBinaryResponseBytes: 3 });
    const video = await client.openVideoGenerationContent('video_1');
    server.send('four');
    expect(await failure(new Response(video.body).arrayBuffer())).toMatchObject({ code: 'invalid_response' });
    expect(server.state.cancelled).toBe(true);
  });

  it('stops the download on abort and on cancel', async () => {
    const server = openResponse('video/mp4');
    const video = await clientWith(() => server.response).openVideoGenerationContent('video_1');
    const reading = failure(new Response(video.body).arrayBuffer());
    video.abort();
    expect(await reading).toMatchObject({ code: 'aborted', requestId: 'request_1' });
    expect(server.state.cancelled).toBe(true);

    const second = openResponse('video/mp4');
    const cancelled = await clientWith(() => second.response).openVideoGenerationContent('video_1');
    await cancelled.body.cancel();
    expect(second.state.cancelled).toBe(true);
  });
});

describe('createTranscription', () => {
  it('returns JSON or text, as the gateway answers', async () => {
    const request = { model: 'm', file: new Blob(['x']) };
    const json = clientWith(() => jsonResponse({ text: 'hello' }));
    expect(await json.createTranscription(request)).toEqual({ text: 'hello' });
    const text = clientWith(() => new Response('WEBVTT', { headers: { 'content-type': 'text/vtt' } }));
    expect(await text.createTranscription({ ...request, response_format: 'vtt' })).toBe('WEBVTT');
  });
});
