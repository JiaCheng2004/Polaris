# @jiacheng2004/polaris

[![npm](https://img.shields.io/npm/v/%40jiacheng2004%2Fpolaris?style=flat-square&color=1f64ae)](https://www.npmjs.com/package/@jiacheng2004/polaris)
[![Node.js](https://img.shields.io/badge/node-22%20or%20later-5FA04E?style=flat-square&logo=nodedotjs&logoColor=white)](https://nodejs.org/)
[![License](https://img.shields.io/badge/license-Apache--2.0-F97316?style=flat-square)](https://github.com/JiaCheng2004/Polaris/blob/main/LICENSE)

TypeScript client for the [Polaris](https://github.com/JiaCheng2004/Polaris) AI
gateway. It covers the canonical interactions API, the compatibility routes,
files and media, usage, and the project control plane.

- No runtime dependencies. It uses the platform's `fetch`.
- Works in Node.js 22 or later and in current browsers, as ESM and CommonJS.
- Request and response types come from the OpenAPI contract.

## Install

```bash
npm install @jiacheng2004/polaris
```

The client and the gateway are released together, with the same version. Use the one that
your gateway has. The [quick start](https://github.com/JiaCheng2004/Polaris#quick-start)
starts a gateway to try it with.

## Usage

```ts
import { PolarisClient, type InteractionRequest } from '@jiacheng2004/polaris';

const client = new PolarisClient({
  baseURL: 'http://localhost:8080',
  apiKey: process.env.POLARIS_API_KEY,
});

const request: InteractionRequest = {
  protocol_version: 'v1',
  model: 'default-chat',
  input: [
    {
      id: 'message_1',
      type: 'message',
      message: {
        role: 'user',
        content: [{ type: 'input_text', text: 'Say hello in one word.' }],
      },
    },
  ],
  output: { modalities: ['text'] },
};

const response = await client.createInteraction(request);
console.log(response.status, response.output);
```

New code should use `createInteraction` and `streamInteraction`. The chat,
responses, and messages methods help to migrate existing code. The gateway
rejects what those formats cannot express. It passes answers on unchanged if the
provider has the same format, so skip items, blocks, and events of a `type` that
your code does not know.

Send a tool call of a chat answer back unchanged, with its `extra_content` if it
has one. Some models refuse a call without it. In a stream, `extra_content`
comes with the first fragment of the call.

The package exports the types of all requests and answers, for example `Item`,
`FunctionCall`, and `ToolChoice` of the interactions protocol.

## Streams

```ts
const stream = await client.streamInteraction(request);
for await (const event of stream) {
  switch (event.type) {
    case 'text.delta':
      process.stdout.write(event.delta);
      break;
    case 'interaction.failed':
      console.error(event.error.code, event.error.message);
      break;
    default:
      // Newer gateways can send events that this version does not know.
      break;
  }
}
```

- Leaving the loop or calling `stream.close()` cancels the request.
- A stream that ends before its final event throws a `RequestError`. Both endings
  that gateways use are accepted: with `[DONE]` and without.
- An error in the middle of a chat, responses, or messages stream throws an
  `APIError`. An interaction reports errors as events.

## Errors

```ts
import { APIError, RequestError } from '@jiacheng2004/polaris';

try {
  await client.createInteraction(request);
} catch (error) {
  if (error instanceof APIError) {
    console.error(error.status, error.type, error.code, error.message, error.requestId);
  } else if (error instanceof RequestError) {
    console.error(error.code, error.message);
  } else {
    throw error;
  }
}
```

An `APIError` is an error that the gateway reported. `retryAfterMs` is set if the
gateway said how long to wait. Inside a stream, `status` is derived from the type
of the error, and is 0 if the type is unknown.

A `RequestError` means that there is no usable answer. Its `code` is one of:

| Code | Meaning |
| --- | --- |
| `timeout` | A time limit passed. |
| `aborted` | The caller cancelled the call. |
| `network_error` | The connection failed. |
| `invalid_response` | The response was malformed, incomplete, or too large. |

Invalid arguments reject with a `TypeError` before anything is sent.

The client never repeats a request by itself.

## Repeating a request safely

Creating a video, file, service account, API key, or budget sends an
`Idempotency-Key`. A second request with the same key and the same body returns
the first result and creates nothing. Pass your own key if you want to repeat the
call after a restart. Otherwise the client creates one and adds it to each error:

```ts
const body = { model: 'default-video', prompt: 'A lighthouse at dusk', duration: 4 };
try {
  return await client.createVideoGeneration(body);
} catch (error) {
  if (!(error instanceof RequestError)) throw error;
  return await client.createVideoGeneration(body, { idempotencyKey: error.idempotencyKey });
}
```

## Time limits and cancellation

Each limit can be set for the client and for a single call.

| Option | Default | Limits |
| --- | --- | --- |
| `timeoutMs` | 60 seconds | The complete call. For streams and for file, audio, and video downloads: the time until the response starts. |
| `streamIdleTimeoutMs` | 60 seconds | The wait for the next data of a stream or download. Heartbeats count as data. |

`timeoutMs` includes sending the request, so raise it for large uploads.
`Infinity` turns a limit off. `signal` accepts an `AbortSignal` that cancels the
call or the stream.

The client also limits the size of what it reads: `maxJSONResponseBytes` (8 MiB),
`maxBinaryResponseBytes` (512 MiB), and `maxSSEEventBytes` for one event of a
stream (16 MiB).

## Lists

The list methods return one page. `paginate` yields the entries of all pages:

```ts
import { paginate } from '@jiacheng2004/polaris';

for await (const key of paginate((cursor) => client.listProjectApiKeys({ cursor }))) {
  console.log(key.name);
}
for await (const file of paginate((after) => client.listFiles({ after }))) {
  console.log(file.filename);
}
```

## Project control plane

The gateway takes the project from the credential. Amounts are decimal strings in
nano-USD, because a JavaScript number cannot hold all of them exactly.

```ts
const account = await client.createServiceAccount({
  display_name: 'background-worker',
  roles: ['developer'],
});
const credential = await client.createProjectApiKey({
  name: 'production-worker',
  principal_id: account.id,
});
// credential.key is the secret. Later calls do not return it.

await client.createHardBudget({
  name: 'monthly-production',
  limit_nanos: '250000000000', // USD 250
  window: 'monthly',
});
```

## Large videos

`downloadVideoGeneration` returns the whole video in memory.
`openVideoGenerationContent` returns a stream. Read `body` to its end, cancel it,
or call `abort()`:

```ts
const video = await client.openVideoGenerationContent(jobId);
try {
  for await (const chunk of video.body) await destination.write(chunk);
} finally {
  video.abort();
}
```

## Realtime sessions

`createRealtimeSession` and `createStreamingTranscriptionSession` return a
`websocket_url` relative to the gateway and a short-lived `client_secret`.
Resolve the URL against `client.baseURL` with `ws` or `wss`, and send the secret
as a bearer token in the `Authorization` header, never in the URL. The WebSocket
of browsers cannot send this header, so use a library that can. The Go client has
functions that open the connection.

## Security

The client does not follow redirects and rejects responses from another origin,
so the API key only reaches the configured gateway. A replacement for `fetch`
must honor the `redirect` and `signal` options.

## Development

```bash
npm ci
npm run typecheck
npm test
npm run build
npm run generate   # updates src/generated from ../../spec/openapi/polaris.v1.yaml
```

Two TypeScript versions are installed. TypeScript 7 checks the types. The tools
that generate code and bundle declarations still need the compiler API of
TypeScript 6, which is why the package named `typescript` is version 6.

## License

Apache-2.0
