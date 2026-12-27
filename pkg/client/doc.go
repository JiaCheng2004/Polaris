// Package client is the official Go SDK for the Polaris AI gateway.
//
// Polaris presents a lossless canonical interactions API across providers and
// modalities, with deprecated OpenAI Chat/Responses and Anthropic Messages
// compatibility projections. The SDK also covers embeddings, images, durable
// video jobs, files, speech, transcription, realtime audio, and the
// project-scoped production control plane.
//
// # Getting started
//
// Construct a [Client] with a base URL and an API key, then call a method:
//
//	c, err := client.New("https://gateway.example.com", client.WithAPIKey("plr_prod_..."))
//	if err != nil {
//		log.Fatal(err)
//	}
//	resp, err := c.CreateChatCompletion(ctx, &client.ChatCompletionRequest{
//		Model:    "openai/gpt-6.2-sol",
//		Messages: []client.ChatMessage{{Role: "user", Content: client.NewTextContent("Hello!")}},
//	})
//
// Model identifiers are always "provider/model" (for example "openai/gpt-6.2-sol",
// "anthropic/claude-opus-5-6") or a gateway-configured alias.
//
// # Options
//
// [New] accepts functional options: [WithAPIKey] sets the bearer token,
// [WithTimeout] overrides the default one-minute timeout,
// [WithMaxJSONResponseBytes] and [WithMaxResponseBytes] bound buffered JSON and
// binary bodies, and [WithHTTPClient] supplies custom transport settings.
//
// # Streaming
//
// Streaming methods return an iterator with Next, Chunk or Event, Err, and
// Close:
//
//	stream, err := c.StreamChatCompletion(ctx, req)
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer stream.Close()
//	for stream.Next() {
//		for _, choice := range stream.Chunk().Choices {
//			fmt.Print(choice.Delta.Content)
//		}
//	}
//	if err := stream.Err(); err != nil {
//		log.Fatal(err)
//	}
//
// The timeout covers only the start of a stream; ctx limits its length. A nil
// error from Err means that the protocol completed: every choice of a chat has a
// finish reason, or the final event of the other protocols has arrived. A stream
// that stops earlier ends with [io.ErrUnexpectedEOF].
//
// Realtime audio and streaming transcription use a WebSocket. Their Dial methods
// return a connection with Send, Receive, and Close.
//
// # Newer gateways
//
// A gateway may be newer than this package. Unknown members of a response are
// ignored, and unknown events, items, and statuses are passed on. Code that
// handles them needs a default case that skips what it does not know.
//
// # Files
//
// [Client.UploadFile] sends a file from memory, and [Client.UploadFileReader]
// sends an [io.Reader] of known size without loading it. [Client.OpenFileContent]
// returns a body to read from, which the caller must close.
// [Client.DownloadFileContent] reads a file of limited size into memory.
//
// # Production control plane
//
// [Client.GetCurrentProject] and [Client.GetCurrentPrincipal] expose the
// authenticated scope. Service accounts own least-privilege project API keys.
// The amounts of hard budgets are decimal strings in nano-USD, so that no value
// is rounded through floating point.
//
// # Errors and retries
//
// An error that the gateway reported is an [*APIError] with its type, code,
// message, HTTP status, and request ID. This includes errors inside a stream. A
// request without a usable answer returns a [*RequestError]. The gateway may
// have executed it, for example if the connection broke.
//
// The client does not try again after an error. If an APIError has a RetryAfter,
// wait that long before the next attempt. Only [net/http] may send a request a
// second time, when an idle connection turns out to be closed: requests that
// only read, and those with an idempotency key.
//
// Video jobs, file uploads, service accounts, project API keys, and hard budgets
// are created with an idempotency key, so they can be repeated without creating
// a second resource. Both error types contain the key. Send it again with the
// same request.
package client
