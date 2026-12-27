import { inspect } from 'node:util';
import { describe, expect, it, vi } from 'vitest';
import { APIError, PolarisClient, RequestError } from '../src/index';
import {
  clientWith,
  collect,
  failure,
  frame,
  interactionRequest,
  jsonResponse,
  openResponse,
  startServer,
  textEvents,
} from './helpers';

const emptyList = { object: 'list', data: [] };

// These tests use a real server and the platform's own fetch.
describe('requests over a real connection', () => {
  it('uses its connections again after requests of every kind', async () => {
    const server = await startServer((request, response) => {
      request.resume();
      // The gateway sends the end of a response a moment after its last data.
      const endWith = (data: string) => response.write(data, () => setTimeout(() => response.end(), 5));
      if (request.headers.accept === 'text/event-stream') {
        response.writeHead(200, { 'content-type': 'text/event-stream' });
        endWith(textEvents.map(frame).join(''));
      } else if (request.url === '/v1/files/file_1') {
        response.writeHead(200, { 'content-type': 'application/json' });
        endWith('{}');
      } else if (request.method === 'DELETE') {
        response.writeHead(204).end();
      } else if (request.url === '/v1/models') {
        response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(emptyList));
      } else if (request.url === '/v1/project') {
        response.writeHead(404, { 'content-type': 'text/html' }).end('<h1>Not found</h1>');
      } else {
        response.writeHead(200, { 'content-type': 'video/mp4' }).end(Buffer.alloc(100_000, 1));
      }
    });
    const client = new PolarisClient({ baseURL: server.url });

    for (let round = 0; round < 3; round += 1) {
      expect(await client.listModels()).toEqual(emptyList);
      expect(await collect(await client.streamInteraction(interactionRequest))).toHaveLength(5);
      for await (const event of await client.streamInteraction(interactionRequest)) {
        if (event.type === 'interaction.completed') break;
      }
      await client.deleteFile('file_1');
      await client.cancelVideoGeneration('video_1');
      expect(await failure(client.getCurrentProject())).toMatchObject({ status: 404 });
      expect((await client.downloadVideoGeneration('video_1')).byteLength).toBe(100_000);
      const video = await client.openVideoGenerationContent('video_1');
      expect((await new Response(video.body).arrayBuffer()).byteLength).toBe(100_000);
    }

    // Node opens a second connection for a request that follows at once.
    expect(server.connections).toBeLessThanOrEqual(2);
  });

  it('stops the request on the server when the caller stops reading', async () => {
    let stopped = 0;
    const server = await startServer((_request, response) => {
      response.on('close', () => (stopped += 1));
      response.writeHead(200, { 'content-type': 'text/event-stream' });
      response.write(frame(textEvents[0]));
    });
    const client = new PolarisClient({ baseURL: server.url });

    for await (const _ of await client.streamInteraction(interactionRequest)) break;
    await vi.waitFor(() => expect(stopped).toBe(1));

    (await client.streamInteraction(interactionRequest)).close();
    await vi.waitFor(() => expect(stopped).toBe(2));

    const caller = new AbortController();
    const stream = await client.streamInteraction(interactionRequest, { signal: caller.signal });
    const reading = failure(collect(stream));
    caller.abort();
    expect(await reading).toMatchObject({ code: 'aborted' });
    await vi.waitFor(() => expect(stopped).toBe(3));
  });

  it('reports responses that end too early', async () => {
    const server = await startServer((request, response) => {
      const isVideo = request.url?.startsWith('/v1/videos');
      response.writeHead(200, {
        'content-type': isVideo ? 'video/mp4' : 'application/json',
        'content-length': '100',
        'x-request-id': 'request_1',
      });
      response.write('{"object":', () => response.destroy());
    });
    const client = new PolarisClient({ baseURL: server.url });
    const expected = { name: 'RequestError', code: 'network_error', requestId: 'request_1' };

    expect(await failure(client.listModels())).toMatchObject(expected);
    expect(await failure(client.downloadVideoGeneration('video_1'))).toMatchObject(expected);
    const video = await client.openVideoGenerationContent('video_1');
    expect(video.contentLength).toBe(100);
    expect(await failure(new Response(video.body).arrayBuffer())).toMatchObject(expected);
  });

  it('never follows a redirect', async () => {
    const other = await startServer((_request, response) => void response.end('{}'));
    const server = await startServer((_request, response) => {
      response.writeHead(307, { location: `${other.url}/v1/models` }).end();
    });
    const client = new PolarisClient({ baseURL: server.url, apiKey: 'secret' });

    expect(await failure(client.listModels())).toMatchObject({ code: 'network_error' });
    expect(other.connections).toBe(0);
  });

  it('reports a gateway that cannot be reached', async () => {
    const server = await startServer(() => {});
    const { url } = server;
    const client = new PolarisClient({ baseURL: url.replace(/:\d+$/, ':1') });

    const error = await failure(client.listModels());

    expect(error).toBeInstanceOf(RequestError);
    expect(error).toMatchObject({ code: 'network_error', requestId: undefined });
    expect((error as RequestError).cause).toBeInstanceOf(TypeError);
  });

  it('limits the time of a complete exchange', async () => {
    const server = await startServer((request, response) => {
      if (request.url === '/v1/models') return;
      response.writeHead(200, { 'content-type': 'application/json' });
      response.write('{');
    });
    const client = new PolarisClient({ baseURL: server.url, timeoutMs: 50 });

    expect(await failure(client.listModels())).toMatchObject({ code: 'timeout' });
    expect(await failure(client.getUsage())).toMatchObject({ code: 'timeout' });
  });

  it('lets a download take longer than the timeout while data arrives', async () => {
    const server = await startServer(async (_request, response) => {
      response.writeHead(200, { 'content-type': 'video/mp4' });
      for (let part = 0; part < 6; part += 1) {
        response.write(Buffer.alloc(10, part));
        await new Promise((resolve) => setTimeout(resolve, 50));
      }
      response.end();
    });
    const client = new PolarisClient({ baseURL: server.url, timeoutMs: 200, streamIdleTimeoutMs: 200 });

    expect((await client.downloadVideoGeneration('video_1')).byteLength).toBe(60);
    expect(await failure(client.downloadVideoGeneration('video_1', { streamIdleTimeoutMs: 20 }))).toMatchObject({
      code: 'timeout',
    });
  });

  it('sends files and fields as a form', async () => {
    const server = await startServer((request, response) => {
      const chunks: Buffer[] = [];
      request.on('data', (chunk: Buffer) => chunks.push(chunk));
      request.on('end', () => {
        response.writeHead(200, { 'content-type': 'application/json' });
        response.end(JSON.stringify({ type: request.headers['content-type'], body: Buffer.concat(chunks).toString() }));
      });
    });
    const client = new PolarisClient({ baseURL: server.url, defaultHeaders: { 'content-type': 'text/plain' } });

    const sent = (await client.uploadFile({
      file: new File(['abc'], 'local.txt'),
      filename: 'quoted "name".txt',
      purpose: 'user_data',
    })) as unknown as { type: string; body: string };

    expect(sent.type).toMatch(/^multipart\/form-data; boundary=/);
    expect(sent.body).toContain('filename="quoted %22name%22.txt"');
    expect(sent.body).toMatch(/name="purpose"\r\n\r\nuser_data\r\n/);
    expect(sent.body).toMatch(/\r\n\r\nabc\r\n/);
  });
});

describe('successful responses', () => {
  it('are rejected before they are read if they are too large', async () => {
    const response = openResponse('application/json').response;
    response.headers.set('content-length', '1001');
    const client = clientWith(() => response, { maxJSONResponseBytes: 1000 });

    expect(await failure(client.listModels())).toMatchObject({
      code: 'invalid_response',
      message: 'The response is larger than 1000 bytes',
      requestId: 'request_1',
    });
  });

  it('must be JSON in valid UTF-8', async () => {
    const invalid = [
      new Uint8Array([0x22, 0xff, 0x22]),
      new TextEncoder().encode('{"data":[]'),
      new Uint8Array(),
    ];
    for (const body of invalid) {
      const client = clientWith(() => new Response(body, { headers: { 'content-type': 'application/json' } }));
      expect(await failure(client.listModels())).toMatchObject({ name: 'RequestError', code: 'invalid_response' });
    }
  });
});

describe('error responses', () => {
  const answer = (body: BodyInit | null, init: ResponseInit) =>
    failure(clientWith(() => new Response(body, init)).listModels());

  it('keep every detail that the gateway reports', async () => {
    const error = await answer(
      JSON.stringify({
        error: {
          message: 'slow down',
          type: 'rate_limit_error',
          code: 'rate_limited',
          param: 'model',
          details: { limit: 5 },
        },
      }),
      { status: 429, headers: { 'retry-after': '30', 'x-request-id': 'request_1' } },
    );

    expect(error).toBeInstanceOf(APIError);
    expect({ ...(error as APIError) }).toEqual({
      name: 'APIError',
      status: 429,
      type: 'rate_limit_error',
      code: 'rate_limited',
      param: 'model',
      details: { limit: 5 },
      requestId: 'request_1',
      retryAfterMs: 30_000,
      idempotencyKey: undefined,
    });
    expect((error as APIError).message).toBe('slow down');
  });

  it.each([
    ['an HTML page', '<h1>Bad gateway</h1>'],
    ['no body', null],
    ['JSON without an error', '{"detail":"x"}'],
    ['an error that is text', '{"error":"broken"}'],
    ['malformed UTF-8', new Uint8Array([0xff, 0xfe])],
    ['more data than an error can have', `{"error":{"message":"${'x'.repeat(70_000)}"}}`],
  ])('keep the status with %s', async (_name, body) => {
    const error = await answer(body, { status: 502, headers: { 'x-request-id': 'request_1' } });
    expect(error).toBeInstanceOf(APIError);
    expect(error).toMatchObject({
      status: 502,
      type: 'api_error',
      message: 'The gateway answered with HTTP 502',
      requestId: 'request_1',
    });
  });

  it('keep the status if the body never ends', async () => {
    const server = openResponse('application/json');
    const response = new Response(server.response.body, { status: 500 });
    server.send('{"error":');

    const error = await failure(clientWith(() => response, { timeoutMs: 20 }).listModels());

    expect(error).toMatchObject({ name: 'APIError', status: 500 });
    expect(server.state.cancelled).toBe(true);
  });

  it.each([
    ['0', 0],
    ['1', 1000],
    ['120', 120_000],
    [' 5 ', 5000],
    ['999999999', 999_999_999_000],
    ['9999999999', undefined],
    ['-1', undefined],
    ['1.5', undefined],
    ['soon', undefined],
    ['', undefined],
    ['Wed, 21 Oct 2026 07:28:00 GMT', undefined],
  ])('read Retry-After "%s"', async (value, retryAfterMs) => {
    for (const status of [429, 503]) {
      const error = await answer('{}', { status, headers: { 'retry-after': value } });
      expect(error).toMatchObject({ status, retryAfterMs });
    }
  });

  it('are never repeated by the client', async () => {
    const respond = vi.fn(() => jsonResponse({}, { status: 503, headers: { 'retry-after': '0' } }));
    await failure(clientWith(respond).listModels());
    await failure(clientWith(respond).createVideoGeneration({ model: 'm', prompt: 'x', duration: 4 }));
    expect(respond).toHaveBeenCalledTimes(2);
  });
});

describe('client options', () => {
  it('calls fetch as a plain function, as browsers require', async () => {
    let receiver: unknown = 'not called';
    const client = new PolarisClient({
      async fetch(this: unknown) {
        receiver = this;
        return jsonResponse(emptyList);
      },
    });
    await client.listModels();
    expect(receiver).toBeUndefined();
  });

  it('sends the key and the default headers', async () => {
    const seen: Headers[] = [];
    const respond = (_url: URL, init: RequestInit) => {
      seen.push(new Headers(init.headers));
      return jsonResponse(emptyList);
    };
    await clientWith(respond, {
      apiKey: ' key ',
      defaultHeaders: { 'x-team': 'search', authorization: 'Basic x' },
    }).listModels();
    await clientWith(respond, { apiKey: ' ', defaultHeaders: [['authorization', 'Basic x']] }).listModels();
    await clientWith(respond).listModels();

    expect(seen.map((headers) => [headers.get('authorization'), headers.get('x-team')])).toEqual([
      ['Bearer key', 'search'],
      ['Basic x', null],
      [null, null],
    ]);
  });

  it('does not repeat an unusable key in the error', () => {
    for (const apiKey of ['sk-secret\nx', 'sk-secret x', 'sk-secret-é']) {
      let message = '';
      try {
        new PolarisClient({ apiKey });
      } catch (error) {
        message = String(error);
      }
      expect(message).toContain('apiKey must');
      expect(message).not.toContain('secret');
    }
  });

  it('does not show its headers when somebody logs it', () => {
    const client = new PolarisClient({ apiKey: 'secret-key', defaultHeaders: { 'x-token': 'secret' } });
    expect(inspect(client, { depth: Infinity, showHidden: true })).not.toContain('secret');
    expect(JSON.stringify(client)).not.toContain('secret');
  });

  it('may be undefined, as variables of the environment are', () => {
    const client = new PolarisClient({ apiKey: process.env['POLARIS_NOT_SET'], baseURL: undefined, fetch: undefined });
    expect(client.baseURL).toBe('http://localhost:8080');
  });

  it('keeps the path of the base URL', async () => {
    const paths: string[] = [];
    const client = clientWith(
      (url) => {
        paths.push(url.href);
        return jsonResponse(emptyList);
      },
      { baseURL: ' https://GW.test/polaris// ' },
    );
    await client.listModels({ includeAliases: true });
    await client.getFile('a/b?c#d %2e');
    expect(client.baseURL).toBe('https://gw.test/polaris');
    expect(paths).toEqual([
      'https://gw.test/polaris/v1/models?include_aliases=true',
      'https://gw.test/polaris/v1/files/a%2Fb%3Fc%23d%20%252e',
    ]);
  });

  it('rejects IDs that would address another path', async () => {
    const respond = vi.fn(() => jsonResponse({}));
    const client = clientWith(respond);
    for (const id of ['', ' ', '.', '..', ' .. ']) {
      await expect(client.getFile(id)).rejects.toThrow(TypeError);
      await expect(client.deleteFile(id)).rejects.toThrow(TypeError);
      await expect(client.openVideoGenerationContent(id)).rejects.toThrow(TypeError);
      await expect(client.archiveHardBudget(id, 1)).rejects.toThrow(TypeError);
    }
    expect(respond).not.toHaveBeenCalled();
  });

  it('rejects limits that are not positive', async () => {
    for (const value of [0, -1, NaN]) {
      for (const name of [
        'timeoutMs',
        'streamIdleTimeoutMs',
        'maxJSONResponseBytes',
        'maxBinaryResponseBytes',
        'maxSSEEventBytes',
      ]) {
        expect(() => new PolarisClient({ [name]: value })).toThrow(`${name} must be greater than zero`);
      }
      await expect(clientWith(() => jsonResponse(emptyList)).listModels({ timeoutMs: value })).rejects.toThrow(
        TypeError,
      );
    }
  });
});

describe('cancellation by the caller', () => {
  it('sends nothing if the signal is already aborted', async () => {
    const respond = vi.fn(() => jsonResponse(emptyList));
    const reason = new Error('left the page');
    const error = await failure(clientWith(respond).listModels({ signal: AbortSignal.abort(reason) }));
    expect(error).toMatchObject({ code: 'aborted', cause: reason });
    expect(respond).not.toHaveBeenCalled();
  });

  it('stops while a response is being read', async () => {
    for (const read of [
      (client: PolarisClient, signal: AbortSignal) => client.listModels({ signal }),
      (client: PolarisClient, signal: AbortSignal) => client.downloadFile('file_1', { signal }),
    ]) {
      const server = openResponse('application/json');
      const caller = new AbortController();
      const reading = failure(read(clientWith(() => server.response), caller.signal));
      server.send('{');
      await vi.waitFor(() => expect(server.response.bodyUsed).toBe(true));
      caller.abort();
      expect(await reading).toMatchObject({ code: 'aborted', requestId: 'request_1' });
      expect(server.state.cancelled).toBe(true);
    }
  });

  it('forgets the signal after the call', async () => {
    const { signal } = new AbortController();
    const add = vi.spyOn(signal, 'addEventListener');
    const remove = vi.spyOn(signal, 'removeEventListener');
    const respond = (url: URL) =>
      url.pathname === '/v1/models' ? jsonResponse(emptyList) : jsonResponse({}, { status: 500 });
    await clientWith(respond).listModels({ signal });
    await failure(clientWith(respond).getUsage({}, { signal }));
    expect(add).toHaveBeenCalledTimes(2);
    expect(remove.mock.calls.map((call) => call[1])).toEqual(add.mock.calls.map((call) => call[1]));
  });
});
