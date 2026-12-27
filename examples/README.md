# Examples

Small programs that call a running gateway. The [quick start](../README.md#quick-start) starts one.
They read these variables:

| Variable | Default |
| --- | --- |
| `POLARIS_BASE_URL` | `http://localhost:8080` |
| `POLARIS_API_KEY` | none, which only a gateway without authentication accepts |
| `POLARIS_MODEL` | `default-chat`, and `default-embed` for embeddings |

Run them from the root of the repository.

| Program | curl | Go | TypeScript |
| --- | --- | --- | --- |
| an answer | [`chat.sh`](./curl/chat.sh) | [`chat`](./go/chat/main.go) | [`chat.ts`](./typescript/chat.ts) |
| an answer that arrives piece by piece | [`chat.sh`](./curl/chat.sh) | [`stream`](./go/stream/main.go) | |
| a model that calls functions of the program | | [`functions`](./go/functions/main.go) | [`functions.ts`](./typescript/functions.ts) |
| an embedding | [`chat.sh`](./curl/chat.sh) | [`embeddings`](./go/embeddings/main.go) | |

**curl:** an answer, a streamed answer, an embedding, and the list of models

```bash
./examples/curl/chat.sh
```

**Go**

```bash
go run ./examples/go/chat       # an answer
go run ./examples/go/stream     # an answer that is printed while it arrives
go run ./examples/go/functions  # a model that calls functions of the program
go run ./examples/go/embeddings # a vector for a text
```

[The package's documentation](https://pkg.go.dev/github.com/JiaCheng2004/Polaris/pkg/client) has an
example for every kind of request.

**TypeScript**

```bash
(cd sdk/typescript && npm ci && npm run build)
npm install --no-save --no-package-lock --prefix examples/typescript ./sdk/typescript
node examples/typescript/chat.ts
node examples/typescript/functions.ts # a model that calls functions of the program
```

[The README of the client](../sdk/typescript/README.md) shows more.
