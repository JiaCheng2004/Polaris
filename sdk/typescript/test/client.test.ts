import { describe, it, expect, vi } from "vitest";
import {
  APIError,
  INTERACTION_EVENT_TYPES,
  INTERACTION_PROTOCOL_VERSION,
  PolarisClient,
  RequestError,
  type Event,
  type InteractionRequest,
} from "../src/index";

type Fetch = typeof globalThis.fetch;

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "content-type": "application/json" },
    ...init,
  });
}

function sseResponse(frames: string[]): Response {
  const encoder = new TextEncoder();
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const frame of frames) {
        controller.enqueue(encoder.encode(frame));
      }
      controller.close();
    },
  });
  return new Response(stream, {
    status: 200,
    headers: { "content-type": "text/event-stream" },
  });
}

function chunkFrame(
  content: string,
  finishReason: string | null = null,
): string {
  return `data: ${JSON.stringify({
    id: "1",
    object: "chat.completion.chunk",
    created: 0,
    model: "m",
    choices: [{ index: 0, delta: { content }, finish_reason: finishReason }],
  })}\n\n`;
}

function interactionRequest(): InteractionRequest {
  return {
    protocol_version: INTERACTION_PROTOCOL_VERSION,
    model: "openai/gpt-6.2-sol",
    input: [
      {
        id: "input_1",
        type: "message",
        message: {
          role: "user",
          content: [{ type: "input_text", text: "Hello" }],
        },
      },
    ],
    output: { modalities: ["text"], text: { format: "text" } },
    execution: { loss: { mode: "error" } },
  };
}

function interactionResponse(
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    protocol_version: "v1",
    id: "interaction_1",
    status: "completed",
    created_at: "2026-07-11T12:00:00Z",
    requested_model: "openai/gpt-6.2-sol",
    resolved_provider: "openai",
    resolved_model: "gpt-6.2-sol",
    output: [
      {
        id: "output_1",
        type: "message",
        status: "completed",
        message: {
          role: "assistant",
          content: [{ type: "output_text", text: "hello" }],
        },
      },
    ],
    usage: { records: [], completeness: "complete" },
    ...overrides,
  };
}

function interactionEvent<T extends Event>(
  event: T,
  eventName: string = event.type,
): string {
  return `event: ${eventName}\ndata: ${JSON.stringify(event)}\n\n`;
}

function createdEvent(): Event {
  return {
    protocol_version: INTERACTION_PROTOCOL_VERSION,
    id: "event_0",
    sequence: 0,
    type: "interaction.created",
    timestamp: "2026-07-11T12:00:00Z",
    interaction_id: "interaction_1",
    state: {
      status: "created",
      requested_model: "openai/gpt-6.2-sol",
      resolved_provider: "openai",
      resolved_model: "gpt-6.2-sol",
      created_at: "2026-07-11T12:00:00Z",
    },
  };
}

function cancelledEvent(sequence = 1): Event {
  return {
    protocol_version: INTERACTION_PROTOCOL_VERSION,
    id: `event_${sequence}`,
    sequence,
    type: "interaction.cancelled",
    timestamp: "2026-07-11T12:00:01Z",
    interaction_id: "interaction_1",
    state: { status: "cancelled" },
  };
}

function warningEvent(sequence: number, overrides: Partial<Event> = {}): Event {
  return {
    protocol_version: INTERACTION_PROTOCOL_VERSION,
    id: `event_${sequence}`,
    sequence,
    type: "warning",
    timestamp: "2026-07-11T12:00:01Z",
    interaction_id: "interaction_1",
    warning: { code: "test_warning", message: "warning" },
    ...overrides,
  } as Event;
}

function completedTextEvents(): Event[] {
  return [
    createdEvent(),
    {
      protocol_version: "v1",
      id: "event_1",
      sequence: 1,
      type: "interaction.in_progress",
      timestamp: "2026-07-11T12:00:01Z",
      interaction_id: "interaction_1",
      state: { status: "in_progress" },
    },
    {
      protocol_version: "v1",
      id: "event_2",
      sequence: 2,
      type: "output_item.added",
      timestamp: "2026-07-11T12:00:02Z",
      interaction_id: "interaction_1",
      item_id: "output_1",
      output_index: 0,
      item: {
        id: "output_1",
        type: "message",
        status: "in_progress",
        message: { role: "assistant", content: [] },
      },
    },
    {
      protocol_version: "v1",
      id: "event_3",
      sequence: 3,
      type: "content_part.added",
      timestamp: "2026-07-11T12:00:03Z",
      interaction_id: "interaction_1",
      item_id: "output_1",
      output_index: 0,
      content_index: 0,
      part: { type: "output_text", text: "" },
    },
    {
      protocol_version: "v1",
      id: "event_4",
      sequence: 4,
      type: "text.delta",
      timestamp: "2026-07-11T12:00:04Z",
      interaction_id: "interaction_1",
      item_id: "output_1",
      output_index: 0,
      content_index: 0,
      delta: "hello",
    },
    {
      protocol_version: "v1",
      id: "event_5",
      sequence: 5,
      type: "content_part.completed",
      timestamp: "2026-07-11T12:00:05Z",
      interaction_id: "interaction_1",
      item_id: "output_1",
      output_index: 0,
      content_index: 0,
      part: { type: "output_text", text: "hello" },
    },
    {
      protocol_version: "v1",
      id: "event_6",
      sequence: 6,
      type: "output_item.completed",
      timestamp: "2026-07-11T12:00:06Z",
      interaction_id: "interaction_1",
      item_id: "output_1",
      output_index: 0,
      item: {
        id: "output_1",
        type: "message",
        status: "completed",
        message: {
          role: "assistant",
          content: [{ type: "output_text", text: "hello" }],
        },
      },
    },
    {
      protocol_version: "v1",
      id: "event_7",
      sequence: 7,
      type: "usage.final",
      timestamp: "2026-07-11T12:00:07Z",
      interaction_id: "interaction_1",
      usage: { records: [], completeness: "complete" },
    },
    {
      protocol_version: "v1",
      id: "event_8",
      sequence: 8,
      type: "interaction.completed",
      timestamp: "2026-07-11T12:00:08Z",
      interaction_id: "interaction_1",
      state: { status: "completed" },
    },
  ];
}

async function consumeEvents(stream: AsyncIterable<Event>): Promise<Event[]> {
  const events: Event[] = [];
  for await (const event of stream) events.push(event);
  return events;
}

async function interactionStreamFailure(frames: string[]): Promise<unknown> {
  const fetchMock = vi.fn(async () => sseResponse(frames));
  const client = new PolarisClient({
    baseURL: "https://gw.test",
    fetch: fetchMock as unknown as Fetch,
  });
  const stream = await client.streamInteraction(interactionRequest());
  return consumeEvents(stream).catch((error) => error);
}

describe("PolarisClient", () => {
  it("exports every canonical interaction event type exactly once", () => {
    expect(INTERACTION_EVENT_TYPES).toHaveLength(29);
    expect(new Set(INTERACTION_EVENT_TYPES).size).toBe(
      INTERACTION_EVENT_TYPES.length,
    );
  });

  it("createChatCompletion sends auth + body and parses the response", async () => {
    const fetchMock = vi.fn(
      async (url: string | URL | Request, init?: RequestInit) => {
        expect(String(url)).toBe("https://gw.test/v1/chat/completions");
        const headers = new Headers(init?.headers);
        expect(headers.get("Authorization")).toBe("Bearer sk-test");
        expect(headers.get("Content-Type")).toBe("application/json");
        const body = JSON.parse(init?.body as string);
        expect(body.model).toBe("openai/gpt-6.2-sol");
        expect(body.stream).toBe(false);
        return jsonResponse({
          id: "x",
          object: "chat.completion",
          choices: [
            {
              index: 0,
              message: { role: "assistant", content: "hi" },
              finish_reason: "stop",
            },
          ],
          usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
        });
      },
    );
    const client = new PolarisClient({
      apiKey: "sk-test",
      baseURL: "https://gw.test/",
      fetch: fetchMock as unknown as Fetch,
    });
    const res = await client.createChatCompletion({
      model: "openai/gpt-6.2-sol",
      messages: [{ role: "user", content: "hi" }],
    });
    expect(res.choices[0]?.message).toBeDefined();
    expect(fetchMock).toHaveBeenCalledOnce();
  });

  it("streamChatCompletion yields deltas, tolerates ping, and stops at [DONE]", async () => {
    const frames = [
      chunkFrame("Hel"),
      ": ping\n\n",
      chunkFrame("lo", "stop"),
      "data: [DONE]\n\n",
    ];
    const fetchMock = vi.fn(async () => sseResponse(frames));
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const stream = await client.streamChatCompletion({
      model: "m",
      messages: [{ role: "user", content: "hi" }],
      stream: true,
    });
    let text = "";
    for await (const chunk of stream) {
      text += chunk.choices[0]?.delta.content ?? "";
    }
    expect(text).toBe("Hello");
  });

  it("supports Responses and Messages compatibility JSON and SSE projections", async () => {
    const fetchMock = vi.fn(
      async (url: string | URL | Request, init?: RequestInit) => {
        const path = new URL(String(url)).pathname;
        const body = JSON.parse(init?.body as string) as Record<
          string,
          unknown
        >;
        if (body["stream"] === true) {
          return sseResponse([
            `data: ${JSON.stringify({ type: path.includes("responses") ? "response.output_text.delta" : "content_block_delta", delta: "hi" })}\n\n`,
            `data: ${JSON.stringify({ type: path.includes("responses") ? "response.completed" : "message_stop" })}\n\n`,
            "data: [DONE]\n\n",
          ]);
        }
        if (path === "/v1/responses") {
          return jsonResponse({
            id: "response_1",
            object: "response",
            created_at: 1,
            status: "completed",
            model: "m",
            output: [],
            output_text: "hi",
            usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 },
          });
        }
        return jsonResponse({
          id: "message_1",
          type: "message",
          role: "assistant",
          content: [],
          model: "m",
          usage: { input_tokens: 1, output_tokens: 1 },
        });
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });

    expect(
      (await client.createResponse({ model: "m", input: "hello" })).output_text,
    ).toBe("hi");
    expect(
      (
        await client.createMessage({
          model: "m",
          messages: [{ role: "user", content: "hello" }],
          max_tokens: 8,
        })
      ).role,
    ).toBe("assistant");
    const responseEvents = await client.streamResponse({
      model: "m",
      input: "hello",
    });
    const messageEvents = await client.streamMessage({
      model: "m",
      messages: [{ role: "user", content: "hello" }],
      max_tokens: 8,
    });
    expect(
      (await responseEvents[Symbol.asyncIterator]().next()).value?.type,
    ).toBe("response.output_text.delta");
    expect(
      (await messageEvents[Symbol.asyncIterator]().next()).value?.type,
    ).toBe("content_block_delta");
    await expect(
      client.createMessage({ model: "m", messages: [], max_tokens: 0 }),
    ).rejects.toThrow(TypeError);
  });

  it("decodes SSE events split across network chunk boundaries", async () => {
    const whole = chunkFrame("X", "stop") + "data: [DONE]\n\n";
    const frames = [whole.slice(0, 40), whole.slice(40)]; // arbitrary mid-JSON split
    const fetchMock = vi.fn(async () => sseResponse(frames));
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const stream = await client.streamChatCompletion({
      model: "m",
      messages: [],
      stream: true,
    });
    let text = "";
    for await (const chunk of stream) {
      text += chunk.choices[0]?.delta.content ?? "";
    }
    expect(text).toBe("X");
  });

  it("bounds one SSE event even when the transport keeps producing data", async () => {
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      maxSSEEventBytes: 32,
      fetch: vi.fn(async () =>
        sseResponse([`data: ${"😀".repeat(16)}\n\n`]),
      ) as unknown as Fetch,
    });
    const stream = await client.streamChatCompletion({
      model: "m",
      messages: [],
    });

    await expect(stream[Symbol.asyncIterator]().next()).rejects.toMatchObject({
      name: "RequestError",
      code: "invalid_response",
    });
  });

  it("createInteraction posts a full-fidelity protocol request and parses the response", async () => {
    const fetchMock = vi.fn(
      async (url: string | URL | Request, init?: RequestInit) => {
        expect(String(url)).toBe("https://gw.test/v1/interactions");
        expect(init?.method).toBe("POST");
        const headers = new Headers(init?.headers);
        expect(headers.get("Accept")).toBe("application/json");
        expect(headers.get("Content-Type")).toBe("application/json");
        const body = JSON.parse(init?.body as string) as Record<
          string,
          unknown
        >;
        expect(body["protocol_version"]).toBe("v1");
        expect(body["stream"]).toBeUndefined();
        return jsonResponse({
          protocol_version: "v1",
          id: "interaction_1",
          status: "completed",
          created_at: "2026-07-11T12:00:00Z",
          requested_model: "openai/gpt-6.2-sol",
          resolved_provider: "openai",
          resolved_model: "gpt-6.2-sol",
          output: [
            {
              id: "output_1",
              type: "message",
              status: "completed",
              message: {
                role: "assistant",
                content: [{ type: "output_text", text: "hello" }],
              },
            },
          ],
          usage: { records: [], completeness: "complete" },
        });
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });

    const response = await client.createInteraction(interactionRequest());

    expect(response.status).toBe("completed");
    expect(response.output?.[0]?.type).toBe("message");
  });

  it("rejects canonical responses that a caller could not use", async () => {
    const withItem = (item: Record<string, unknown>) =>
      interactionResponse({ output: [item] });
    const invalidBodies: unknown[] = [
      "{not-json",
      "",
      "null",
      "[]",
      interactionResponse({ id: undefined }),
      interactionResponse({ status: "" }),
      interactionResponse({ output: {} }),
      withItem({ id: "output_1" }),
      withItem({ id: "output_1", type: "message", function_call: {} }),
      withItem({
        id: "output_1",
        type: "message",
        message: { role: "assistant", content: [{ type: "output_text" }] },
      }),
      withItem({
        id: "output_1",
        type: "message",
        message: { role: "assistant", content: ["text"] },
      }),
    ];

    for (const invalidBody of invalidBodies) {
      const client = new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(
          async () =>
            new Response(
              typeof invalidBody === "string"
                ? invalidBody
                : JSON.stringify(invalidBody),
              { headers: { "content-type": "application/json" } },
            ),
        ) as unknown as Fetch,
      });
      const error = await client
        .createInteraction(interactionRequest())
        .catch((cause) => cause);
      expect(error).toBeInstanceOf(RequestError);
      expect(error).toMatchObject({ code: "invalid_response" });
    }
  });

  it("accepts what a newer gateway may add to a canonical response", async () => {
    const body = interactionResponse({
      status: "paused",
      future_member: true,
      usage: { completeness: "exact", records: [{ unit: "joule" }] },
      output: [
        { id: "output_1", type: "hologram", hologram: { depth: 3 } },
        {
          id: "output_2",
          type: "message",
          future_member: true,
          message: {
            role: "narrator",
            content: [
              { type: "output_scent", scent: "rose" },
              { type: "toString" },
            ],
          },
        },
        { id: "output_3", type: "constructor" },
      ],
    });
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: vi.fn(async () => jsonResponse(body)) as unknown as Fetch,
    });

    expect(await client.createInteraction(interactionRequest())).toEqual(body);
  });

  it("returns a list where the gateway sent null or nothing", async () => {
    const outputOf = async (output: unknown) => {
      const client = new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          jsonResponse(interactionResponse({ output })),
        ) as unknown as Fetch,
      });
      return (await client.createInteraction(interactionRequest())).output;
    };

    for (const empty of [null, undefined]) {
      expect(await outputOf(empty)).toEqual([]);
      for (const [type, list] of [
        ["message", "content"],
        ["function_result", "content"],
        ["mcp_call", "output"],
        ["hosted_tool_result", "content"],
        ["computer_result", "content"],
      ] as const) {
        expect(await outputOf([{ type, [type]: { [list]: empty } }])).toEqual([
          { type, [type]: { [list]: [] } },
        ]);
      }
    }
  });

  it("rejects unsafe canonical request integers before network I/O", async () => {
    const fetchMock = vi.fn();
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const body = interactionRequest();
    body.generation = { seed: Number.MAX_SAFE_INTEGER + 1 };

    await expect(client.createInteraction(body)).rejects.toBeInstanceOf(
      TypeError,
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("does not let case-insensitive default Accept headers override the operation", async () => {
    const fetchMock = vi.fn(
      async (_url: string | URL | Request, init?: RequestInit) => {
        expect(new Headers(init?.headers).get("accept")).toBe(
          "text/event-stream",
        );
        return sseResponse([
          interactionEvent(createdEvent()),
          interactionEvent(cancelledEvent()),
        ]);
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
      defaultHeaders: {
        accept: "application/problem+json",
        AcCePt: "text/plain",
      },
    });

    await consumeEvents(await client.streamInteraction(interactionRequest()));
  });

  it("streamInteraction validates and yields a complete named canonical event log", async () => {
    const canonicalEvents = completedTextEvents();
    const fetchMock = vi.fn(
      async (_url: string | URL | Request, init?: RequestInit) => {
        expect(new Headers(init?.headers).get("Accept")).toBe("text/event-stream");
        const body = JSON.parse(init?.body as string) as Record<
          string,
          unknown
        >;
        expect(body["stream"]).toBeUndefined();
        return sseResponse([
          interactionEvent(canonicalEvents[0]!),
          ": keep-alive\n\n",
          ...canonicalEvents.slice(1).map((event) => interactionEvent(event)),
        ]);
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const stream = await client.streamInteraction(interactionRequest());
    const events = await consumeEvents(stream);

    expect(events.map((event) => event.type)).toEqual(
      canonicalEvents.map((event) => event.type),
    );
    expect(events.find((event) => event.type === "text.delta")).toMatchObject({
      delta: "hello",
    });
  });

  it("accepts a typed terminal frame at EOF without a trailing blank line", async () => {
    const terminal = cancelledEvent();
    const fetchMock = vi.fn(async () =>
      sseResponse([
        interactionEvent(createdEvent()),
        `event: ${terminal.type}\ndata: ${JSON.stringify(terminal)}`,
      ]),
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const events = await consumeEvents(
      await client.streamInteraction(interactionRequest()),
    );

    expect(events.map((event) => event.type)).toEqual([
      "interaction.created",
      "interaction.cancelled",
    ]);
  });

  it("rejects malformed JSON and streams without a terminal event", async () => {
    const cases: string[][] = [
      ["event: interaction.created\ndata: {not-json}\n\n"],
      ["data: [DONE]\n\n"],
      [],
      [interactionEvent(createdEvent())],
      [interactionEvent(createdEvent()), "data: [DONE]\n\n"],
    ];

    for (const frames of cases) {
      const error = await interactionStreamFailure(frames);
      expect(error).toBeInstanceOf(RequestError);
      expect(error).toMatchObject({ code: "invalid_response" });
    }
  });

  it("rejects sequence gaps, repetitions, and a misplaced interaction.created", async () => {
    const cases: string[][] = [
      [interactionEvent(createdEvent()), interactionEvent(cancelledEvent(2))],
      [interactionEvent(createdEvent()), interactionEvent(cancelledEvent(0))],
      [interactionEvent(cancelledEvent(0))],
      [interactionEvent(warningEvent(0))],
      [
        interactionEvent(createdEvent()),
        interactionEvent({ ...createdEvent(), sequence: 1 }),
      ],
    ];

    for (const frames of cases) {
      expect(await interactionStreamFailure(frames)).toMatchObject({
        name: "RequestError",
        code: "invalid_response",
      });
    }
  });

  it("rejects known events without the data that their type promises", async () => {
    const message = {
      id: "output_1",
      type: "message",
      message: { role: "assistant", content: [] },
    };
    const item = { item_id: "output_1", output_index: 0 };
    const part = { ...item, content_index: 0 };
    const malformedEvents: Record<string, unknown>[] = [
      { type: undefined },
      { type: "" },
      { type: "interaction.queued" },
      { type: "interaction.queued", state: { status: "in_progress" } },
      {
        type: "interaction.queued",
        interaction_id: undefined,
        state: { status: "queued" },
      },
      { type: "interaction.failed", state: { status: "failed" } },
      { type: "output_item.added", ...item },
      { type: "output_item.added", output_index: 0, item: message },
      { type: "output_item.added", item_id: "output_1", item: message },
      { type: "output_item.added", ...item, item: { ...message, message: undefined } },
      { type: "content_part.added", ...part, part: { type: "refusal" } },
      { type: "content_part.added", ...item, part: { type: "refusal", text: "x" } },
      { type: "text.delta", ...part },
      { type: "text.delta", ...part, delta: { text: "x" } },
      { type: "text.delta", output_index: 0, content_index: 0, delta: "x" },
      { type: "text.delta", ...part, delta: "x", output_index: -1 },
      { type: "text.delta", ...part, delta: "x", content_index: "0" },
      { type: "function_arguments.delta", ...part, delta: "{}" },
      { type: "audio.delta", ...part, delta: "x" },
      { type: "usage.final" },
      { type: "error", error: "broken" },
    ];

    for (const malformed of malformedEvents) {
      const event = {
        ...warningEvent(1),
        warning: undefined,
        ...malformed,
      } as unknown as Event;
      expect(
        await interactionStreamFailure([
          interactionEvent(createdEvent()),
          interactionEvent(event),
          interactionEvent(cancelledEvent(2)),
        ]),
      ).toMatchObject({ name: "RequestError", code: "invalid_response" });
    }
  });

  it("passes on what a newer gateway may add to a stream", async () => {
    const item = { item_id: "output_1", output_index: 0 };
    const part = { ...item, content_index: 0 };
    const additions: Record<string, unknown>[] = [
      { type: "interaction.paused", state: { status: "paused" } },
      { type: "hologram.delta", hologram: { depth: 3 } },
      {
        type: "output_item.added",
        ...item,
        item: { id: "output_1", type: "hologram", hologram: {} },
      },
      {
        type: "content_part.added",
        ...part,
        part: { type: "output_scent", scent: "rose" },
      },
      { type: "text.delta", ...part, delta: "x", confidence: 0.5 },
      {
        type: "usage.final",
        usage: { completeness: "exact", records: [{ unit: "joule" }] },
      },
      { type: "warning", warning: {}, model: "another-model" },
    ];
    const events = [
      { type: "hello", sequence: 0 },
      { ...createdEvent(), sequence: 1, future_member: true },
      ...additions.map((addition, index) => ({
        ...addition,
        sequence: index + 2,
      })),
      cancelledEvent(additions.length + 2),
    ] as Event[];
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: vi.fn(async () =>
        sseResponse(events.map((event) => interactionEvent(event, "renamed"))),
      ) as unknown as Fetch,
    });

    const stream = await client.streamInteraction(interactionRequest());

    expect(await consumeEvents(stream)).toEqual(events);
  });

  it("ends at the terminal event, whatever follows it", async () => {
    for (const status of [
      "requires_action",
      "completed",
      "incomplete",
      "failed",
      "cancelled",
    ]) {
      const terminal = {
        ...cancelledEvent(),
        type: `interaction.${status}`,
        state: { status },
        error: status === "failed" ? { code: "x", message: "y" } : undefined,
      } as unknown as Event;
      const client = new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse([
            interactionEvent(createdEvent()),
            interactionEvent(terminal),
            interactionEvent(warningEvent(2)),
            "data: [DONE]\n\n",
          ]),
        ) as unknown as Fetch,
      });

      const events = await consumeEvents(
        await client.streamInteraction(interactionRequest()),
      );

      expect(events.map((event) => event.type)).toEqual([
        "interaction.created",
        `interaction.${status}`,
      ]);
    }
  });

  it("rejects interaction stream HTTP failures as APIError with structured details", async () => {
    const fetchMock = vi.fn(async () =>
      jsonResponse(
        {
          error: {
            message: "invalid interaction",
            type: "invalid_request_error",
            code: "invalid_interaction",
            details: {
              issues: [
                {
                  path: "request.model",
                  code: "required",
                  message: "must not be empty",
                },
              ],
            },
          },
        },
        {
          status: 400,
          headers: {
            "content-type": "application/json",
            "x-request-id": "request_1",
          },
        },
      ),
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });

    const error = await client
      .streamInteraction(interactionRequest())
      .catch((cause) => cause);

    expect(error).toBeInstanceOf(APIError);
    expect(error).toMatchObject({
      status: 400,
      code: "invalid_interaction",
      requestId: "request_1",
      details: { issues: [{ path: "request.model", code: "required" }] },
    });
  });

  it("limits the wait for the next data of a stream", async () => {
    const fetchMock = vi.fn(
      async (_url: string | URL | Request, init?: RequestInit) => {
        const body = new ReadableStream<Uint8Array>({
          start(controller) {
            init?.signal?.addEventListener(
              "abort",
              () => controller.error(init.signal?.reason),
              { once: true },
            );
          },
        });
        return new Response(body, {
          status: 200,
          headers: { "content-type": "text/event-stream" },
        });
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
      streamIdleTimeoutMs: 10,
    });
    const stream = await client.streamInteraction(interactionRequest());

    await expect(stream[Symbol.asyncIterator]().next()).rejects.toMatchObject({
      name: "RequestError",
      code: "timeout",
    });
  });

  it("throws APIError carrying the envelope fields on non-2xx", async () => {
    const fetchMock = vi.fn(async () =>
      jsonResponse(
        {
          error: {
            message: "slow down",
            type: "rate_limit_error",
            code: "rate_limited",
          },
        },
        {
          status: 429,
          headers: {
            "content-type": "application/json",
            "x-request-id": "req-1",
          },
        },
      ),
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const err = await client
      .createChatCompletion({ model: "m", messages: [] })
      .catch((e) => e);
    expect(err).toBeInstanceOf(APIError);
    expect(err).toMatchObject({
      status: 429,
      type: "rate_limit_error",
      code: "rate_limited",
      requestId: "req-1",
    });
  });

  it("strips trailing slashes from baseURL", () => {
    const client = new PolarisClient({ baseURL: "https://gw.test/v1///" });
    expect(client.baseURL).toBe("https://gw.test/v1");
  });

  it("rejects unsafe base URLs before making a request", () => {
    for (const baseURL of [
      "ftp://gw.test",
      "https://user:secret@gw.test",
      "https://gw.test?tenant=other",
      "https://gw.test?",
      "https://gw.test/#fragment",
      "https://gw.test/#",
    ]) {
      expect(() => new PolarisClient({ baseURL })).toThrow(TypeError);
    }
  });

  it("requests redirect rejection and rejects cross-origin custom-fetch responses", async () => {
    const fetchMock = vi.fn(
      async (_url: string | URL | Request, init?: RequestInit) => {
        expect(init?.redirect).toBe("error");
        const response = jsonResponse({ object: "list", data: [] });
        Object.defineProperty(response, "url", {
          value: "https://attacker.test/v1/models",
        });
        return response;
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      apiKey: "secret",
      fetch: fetchMock as unknown as Fetch,
    });

    await expect(client.listModels()).rejects.toMatchObject({
      name: "RequestError",
      code: "invalid_response",
    });
  });

  it("requires JSON media types and bounds unary JSON and binary bodies", async () => {
    const wrongType = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: vi.fn(
        async () =>
          new Response('{"object":"list","data":[]}', {
            status: 200,
            headers: { "content-type": "text/plain" },
          }),
      ) as unknown as Fetch,
    });
    await expect(wrongType.listModels()).rejects.toMatchObject({
      code: "invalid_response",
    });

    const oversizedJSON = new PolarisClient({
      baseURL: "https://gw.test",
      maxJSONResponseBytes: 32,
      fetch: vi.fn(async () =>
        jsonResponse({ object: "list", data: [], padding: "x".repeat(64) }),
      ) as unknown as Fetch,
    });
    await expect(oversizedJSON.listModels()).rejects.toMatchObject({
      code: "invalid_response",
    });

    const oversizedBinary = new PolarisClient({
      baseURL: "https://gw.test",
      maxBinaryResponseBytes: 32,
      fetch: vi.fn(
        async () =>
          new Response(new Uint8Array(33), {
            status: 200,
            headers: { "content-type": "audio/mpeg" },
          }),
      ) as unknown as Fetch,
    });
    await expect(
      oversizedBinary.createSpeech({
        model: "m",
        input: "hello",
        voice: "alloy",
      }),
    ).rejects.toMatchObject({ code: "invalid_response" });
  });

  it("opens bounded owned video streams without buffering the asset", async () => {
    let pulls = 0;
    let canceled = false;
    const chunks = [
      new Uint8Array([1, 2, 3]),
      new Uint8Array([4, 5, 6]),
      new Uint8Array([7, 8, 9]),
    ];
    const fetchMock = vi.fn(async () => {
      let sourceIndex = 0;
      const body = new ReadableStream<Uint8Array>({
        pull(controller) {
          pulls++;
          const chunk = chunks[sourceIndex++];
          if (chunk) controller.enqueue(chunk);
          if (sourceIndex === chunks.length) controller.close();
        },
        cancel() {
          canceled = true;
        },
      });
      return new Response(body, {
        status: 200,
        headers: {
          "content-type": "video/mp4; profile=test",
          "content-length": "9",
        },
      });
    });
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const video = await client.openVideoGenerationContent("video_1");
    expect(video.contentType).toBe("video/mp4");
    expect(video.contentLength).toBe(9);
    expect(pulls).toBeLessThan(chunks.length);
    const received = new Uint8Array(
      await new Response(video.body).arrayBuffer(),
    );
    expect([...received]).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9]);

    const cancellable = await client.openVideoGenerationContent("video_2");
    await cancellable.body.cancel("not needed");
    expect(canceled).toBe(true);

    canceled = false;
    const abortable = await client.openVideoGenerationContent("video_3");
    abortable.abort();
    await vi.waitFor(() => expect(canceled).toBe(true));
  });

  it("enforces video stream bounds while reading", async () => {
    const oversized = new PolarisClient({
      baseURL: "https://gw.test",
      maxBinaryResponseBytes: 32,
      fetch: vi.fn(
        async () =>
          new Response(
            new ReadableStream<Uint8Array>({
              start(controller) {
                controller.enqueue(new Uint8Array(20));
                controller.enqueue(new Uint8Array(20));
                controller.close();
              },
            }),
            { status: 200, headers: { "content-type": "video/mp4" } },
          ),
      ) as unknown as Fetch,
    });
    const oversizedStream =
      await oversized.openVideoGenerationContent("video_large");
    await expect(
      new Response(oversizedStream.body).arrayBuffer(),
    ).rejects.toMatchObject({
      code: "invalid_response",
    });

  });

  it("rejects a non-SSE success response before exposing a stream", async () => {
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: vi.fn(async () =>
        jsonResponse({ choices: [] }),
      ) as unknown as Fetch,
    });
    await expect(
      client.streamChatCompletion({ model: "m", messages: [] }),
    ).rejects.toMatchObject({
      code: "invalid_response",
    });
  });

  it("requires compatibility protocol terminals before EOF or [DONE]", async () => {
    for (const boundary of [[], ["data: [DONE]\n\n"]]) {
      const chat = new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse([chunkFrame("partial"), ...boundary]),
        ) as unknown as Fetch,
      });
      await expect(
        (async () => {
          for await (const _ of await chat.streamChatCompletion({
            model: "m",
            messages: [],
          })) {
            /* consume */
          }
        })(),
      ).rejects.toMatchObject({ code: "invalid_response" });

      const responses = new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse([
            'data: {"type":"response.output_text.delta","delta":"partial"}\n\n',
            ...boundary,
          ]),
        ) as unknown as Fetch,
      });
      await expect(
        (async () => {
          for await (const _ of await responses.streamResponse({
            model: "m",
            input: "hello",
          })) {
            /* consume */
          }
        })(),
      ).rejects.toMatchObject({ code: "invalid_response" });

      const messages = new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse([
            'data: {"type":"content_block_delta","index":0}\n\n',
            ...boundary,
          ]),
        ) as unknown as Fetch,
      });
      await expect(
        (async () => {
          for await (const _ of await messages.streamMessage({
            model: "m",
            messages: [],
            max_tokens: 8,
          })) {
            /* consume */
          }
        })(),
      ).rejects.toMatchObject({ code: "invalid_response" });
    }
  });

  it("accepts clean EOF after each compatibility protocol terminal", async () => {
    const cases: Array<Promise<AsyncIterable<unknown>>> = [
      new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse([chunkFrame("", "stop")]),
        ) as unknown as Fetch,
      }).streamChatCompletion({ model: "m", messages: [] }),
      new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse(['data: {"type":"response.completed"}\n\n']),
        ) as unknown as Fetch,
      }).streamResponse({ model: "m", input: "hello" }),
      new PolarisClient({
        baseURL: "https://gw.test",
        fetch: vi.fn(async () =>
          sseResponse(['data: {"type":"message_stop"}\n\n']),
        ) as unknown as Fetch,
      }).streamMessage({ model: "m", messages: [], max_tokens: 8 }),
    ];
    for (const pending of cases) {
      const events: unknown[] = [];
      for await (const event of await pending) events.push(event);
      expect(events).toHaveLength(1);
    }
  });

  it("rejects empty chat finish reasons and non-contract Responses cancellation terminals", async () => {
    const chat = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: vi.fn(async () =>
        sseResponse([chunkFrame("", "")]),
      ) as unknown as Fetch,
    });
    await expect(
      (async () => {
        for await (const _ of await chat.streamChatCompletion({
          model: "m",
          messages: [],
        })) {
          /* consume */
        }
      })(),
    ).rejects.toMatchObject({ code: "invalid_response" });

    const responses = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: vi.fn(async () =>
        sseResponse(['data: {"type":"response.cancelled"}\n\n']),
      ) as unknown as Fetch,
    });
    await expect(
      (async () => {
        for await (const _ of await responses.streamResponse({
          model: "m",
          input: "hello",
        })) {
          /* consume */
        }
      })(),
    ).rejects.toMatchObject({ code: "invalid_response" });
  });

  it("keeps the timeout active while reading the response body", async () => {
    const encoder = new TextEncoder();
    const fetchMock = vi.fn(
      async (_url: string | URL | Request, init?: RequestInit) => {
        const signal = init?.signal;
        const body = new ReadableStream<Uint8Array>({
          start(controller) {
            const timer = setTimeout(() => {
              controller.enqueue(encoder.encode('{"object":"list","data":[]}'));
              controller.close();
            }, 100);
            signal?.addEventListener(
              "abort",
              () => {
                clearTimeout(timer);
                controller.error(signal.reason);
              },
              { once: true },
            );
          },
        });
        return new Response(body, {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
      timeoutMs: 10,
    });

    const err = await client.listModels().catch((error) => error);
    expect(err).toBeInstanceOf(RequestError);
    expect(err).toMatchObject({ code: "timeout" });
  });

  it("supports caller cancellation on each call", async () => {
    const fetchMock = vi.fn(
      (_url: string | URL | Request, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => reject(init.signal?.reason),
            { once: true },
          );
        }),
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const controller = new AbortController();
    const pending = client.listModels({ signal: controller.signal });
    controller.abort();

    const err = await pending.catch((error) => error);
    expect(err).toBeInstanceOf(RequestError);
    expect(err).toMatchObject({ code: "aborted" });
  });

  it("cancels the response body when stream iteration stops early", async () => {
    let cancelled = false;
    const encoder = new TextEncoder();
    const response = new Response(
      new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(encoder.encode(chunkFrame("first")));
        },
        cancel() {
          cancelled = true;
        },
      }),
      { status: 200, headers: { "content-type": "text/event-stream" } },
    );
    const fetchMock = vi.fn(async () => response);
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const stream = await client.streamChatCompletion({
      model: "m",
      messages: [],
      stream: true,
    });

    for await (const _chunk of stream) {
      break;
    }
    expect(cancelled).toBe(true);
  });

  it("close cancels a stream with a pending read", async () => {
    let cancelled = false;
    const response = new Response(
      new ReadableStream<Uint8Array>({
        cancel() {
          cancelled = true;
        },
      }),
      { status: 200, headers: { "content-type": "text/event-stream" } },
    );
    const fetchMock = vi.fn(async () => response);
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const stream = await client.streamChatCompletion({
      model: "m",
      messages: [],
      stream: true,
    });
    const iterator = stream[Symbol.asyncIterator]();
    const next = iterator.next();

    await stream.close();
    await expect(next).resolves.toMatchObject({ done: true });
    expect(cancelled).toBe(true);
  });

  it("covers the project control plane without losing nano-USD precision", async () => {
    const seen: string[] = [];
    const fetchMock = vi.fn(
      async (url: string | URL | Request, init?: RequestInit) => {
        const parsed = new URL(String(url));
        seen.push(`${init?.method} ${parsed.pathname}${parsed.search}`);
        switch (`${init?.method} ${parsed.pathname}`) {
          case "GET /v1/project":
            return jsonResponse({
              id: "project_1",
              organization_id: "org_1",
              slug: "acme",
              name: "Acme",
              version: 1,
              created_at: "2026-07-11T12:00:00Z",
              archived_at: null,
            });
          case "GET /v1/auth/me":
            return jsonResponse({
              object: "principal",
              authenticated: true,
              organization_id: "org_1",
              project_id: "project_1",
              principal_id: "principal_1",
              principal_kind: "service_account",
              credential_id: "key_1",
              key_prefix: "plr_prod_key",
              roles: ["admin"],
              actions: ["project:admin"],
              auth_mode: "project",
              token_source: "project_api_key",
            });
          case "POST /v1/service-accounts":
            expect(JSON.parse(init?.body as string)).toMatchObject({
              display_name: "worker",
            });
            expect(new Headers(init?.headers).get("Idempotency-Key")).toBe(
              "service-account-attempt-1",
            );
            return jsonResponse(
              {
                id: "principal_1",
                organization_id: "org_1",
                project_id: "project_1",
                display_name: "worker",
                roles: ["developer"],
                actions: null,
                version: 1,
                created_at: "2026-07-11T12:00:00Z",
                revoked_at: null,
              },
              { status: 201 },
            );
          case "GET /v1/service-accounts":
            expect(parsed.searchParams.get("limit")).toBe("37");
            expect(parsed.searchParams.get("cursor")).toBe("sa-cursor");
            return jsonResponse({ object: "list", data: [], has_more: false });
          case "DELETE /v1/service-accounts/principal_1":
          case "DELETE /v1/api-keys/key_1":
            return new Response(null, { status: 204 });
          case "POST /v1/api-keys":
            expect(JSON.parse(init?.body as string)).toMatchObject({
              name: "worker-key",
              principal_id: "principal_1",
            });
            expect(
              new Headers(init?.headers).get("Idempotency-Key"),
            ).toMatch(/^[0-9a-f]{32}$/);
            return jsonResponse(
              {
                id: "key_1",
                name: "worker-key",
                project_id: "project_1",
                principal_id: "principal_1",
                key: "plr_prod_key_secret",
                key_prefix: "plr_prod_key",
                roles: ["developer"],
                actions: null,
                expires_at: null,
              },
              { status: 201 },
            );
          case "GET /v1/api-keys":
            expect(parsed.searchParams.get("include_revoked")).toBe("true");
            expect(parsed.searchParams.get("limit")).toBe("50");
            expect(parsed.searchParams.get("cursor")).toBe("key-cursor");
            return jsonResponse({ object: "list", data: [], has_more: false });
          case "POST /v1/budgets": {
            const budget = JSON.parse(init?.body as string) as Record<
              string,
              unknown
            >;
            expect(budget["limit_nanos"]).toBe("9007199254740993");
            expect(new Headers(init?.headers).get("Idempotency-Key")).toBe(
              "budget-attempt-1",
            );
            return jsonResponse(
              {
                id: "budget_1",
                organization_id: "org_1",
                project_id: "project_1",
                name: "monthly",
                limit_nanos: budget["limit_nanos"],
                currency: "USD",
                window: "monthly",
                version: 1,
                created_at: "2026-07-11T12:00:00Z",
              },
              { status: 201 },
            );
          }
          case "GET /v1/budgets":
            return jsonResponse({
              object: "list",
              data: [
                {
                  id: "budget_1",
                  organization_id: "org_1",
                  project_id: "project_1",
                  name: "monthly",
                  limit_nanos: "9007199254740993",
                  currency: "USD",
                  window: "monthly",
                  version: 1,
                  created_at: "2026-07-11T12:00:00Z",
                  usage: {
                    window_start: "2026-07-01T00:00:00Z",
                    window_end: "2026-08-01T00:00:00Z",
                    spent_nanos: "1",
                    reserved_nanos: "2",
                    remaining_nanos: "9007199254740990",
                  },
                },
              ],
            });
          case "PATCH /v1/budgets/budget_1": {
            const change = JSON.parse(init?.body as string) as Record<
              string,
              unknown
            >;
            expect(change).toMatchObject({
              limit_nanos: "9223372036854775807",
              expected_version: 1,
            });
            return jsonResponse({
              id: "budget_1",
              organization_id: "org_1",
              project_id: "project_1",
              name: "monthly-v2",
              limit_nanos: change["limit_nanos"],
              currency: "USD",
              window: "monthly",
              version: 2,
              created_at: "2026-07-11T12:00:00Z",
            });
          }
          case "DELETE /v1/budgets/budget_1":
            expect(parsed.searchParams.get("expected_version")).toBe("2");
            return new Response(null, { status: 204 });
          default:
            throw new Error(
              `unexpected request ${init?.method} ${parsed.pathname}`,
            );
        }
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });

    expect((await client.getCurrentProject()).slug).toBe("acme");
    expect((await client.getCurrentPrincipal()).actions).toContain(
      "project:admin",
    );
    const account = await client.createServiceAccount({
      display_name: "worker",
      roles: ["developer"],
    }, {
      idempotencyKey: "service-account-attempt-1",
    });
    await client.listServiceAccounts({ limit: 37, cursor: "sa-cursor" });
    await client.revokeServiceAccount(account.id);
    const key = await client.createProjectApiKey({
      name: "worker-key",
      principal_id: account.id,
    });
    expect(key.key).toBe("plr_prod_key_secret");
    await client.listProjectApiKeys({
      includeRevoked: true,
      limit: 50,
      cursor: "key-cursor",
    });
    await client.revokeProjectApiKey(key.id);
    const budget = await client.createHardBudget({
      name: "monthly",
      limit_nanos: "9007199254740993",
      window: "monthly",
    }, {
      idempotencyKey: "budget-attempt-1",
    });
    expect(budget.limit_nanos).toBe("9007199254740993");
    expect(
      (await client.listHardBudgets()).data[0]?.usage?.reserved_nanos,
    ).toBe("2");
    const changed = await client.updateHardBudget(budget.id, {
      name: "monthly-v2",
      limit_nanos: "9223372036854775807",
      window: "monthly",
      expected_version: 1,
    });
    expect(changed.id).toBe(budget.id);
    await client.archiveHardBudget(changed.id, changed.version);
    expect(seen).toContain(
      "GET /v1/api-keys?include_revoked=true&limit=50&cursor=key-cursor",
    );
  });

  it("validates hard-budget decimals before network I/O", async () => {
    const fetchMock = vi.fn();
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    for (const limit_nanos of [
      "",
      "0",
      "01",
      "-1",
      "1.5",
      "9223372036854775808",
    ]) {
      await expect(
        client.createHardBudget({
          name: "bad",
          limit_nanos,
          window: "monthly",
        }),
      ).rejects.toThrow(TypeError);
    }
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("validates production control-plane bounds before network I/O", async () => {
    const fetchMock = vi.fn();
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });

    await expect(
      client.createServiceAccount({
        display_name: "x".repeat(201),
      }),
    ).rejects.toThrow(TypeError);
    await expect(
      client.createServiceAccount({
        display_name: "worker",
        roles: Array.from({ length: 33 }, (_, index) => `role-${index}`),
      }),
    ).rejects.toThrow(TypeError);
    await expect(
      client.createProjectApiKey({
        name: "worker",
        principal_id: "principal_1",
        actions: ["project:read", "project:read"],
      }),
    ).rejects.toThrow(TypeError);
    await expect(
      client.createHardBudget(
        { name: "budget", limit_nanos: "1", window: "lifetime" },
        { idempotencyKey: " " },
      ),
    ).rejects.toThrow(TypeError);
    await expect( client.listServiceAccounts({ limit: 101 })).rejects.toThrow(
      TypeError,
    );
    await expect( client.listProjectApiKeys({ cursor: " " })).rejects.toThrow(
      TypeError,
    );
    await expect( client.listAuditEvents({ limit: 101 })).rejects.toThrow(TypeError);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("sends multipart media/files and durable video idempotency correctly", async () => {
    const fetchMock = vi.fn(
      async (url: string | URL | Request, init?: RequestInit) => {
        const parsed = new URL(String(url));
        if (parsed.pathname === "/v1/images/edits") {
          expect(init?.body).toBeInstanceOf(FormData);
          expect((init?.body as FormData).get("prompt")).toBe("make it blue");
          return jsonResponse({ created: 1, data: [{ b64_json: "x" }] });
        }
        if (parsed.pathname === "/v1/audio/transcriptions") {
          expect(init?.body).toBeInstanceOf(FormData);
          return jsonResponse({ text: "hello" });
        }
        if (parsed.pathname === "/v1/files") {
          expect(init?.body).toBeInstanceOf(FormData);
          expect(new Headers(init?.headers).get("Idempotency-Key")).toBe(
            "file-attempt-1",
          );
          return jsonResponse({
            id: "file_1",
            object: "file",
            bytes: 3,
            created_at: 1,
            filename: "a.txt",
            purpose: "user_data",
            polaris: {
              sha256: "abc",
              mime_type: "text/plain",
              project_id: "project_1",
              expires_at: null,
              has_inline_bytes: true,
              has_blob_backing: false,
            },
          });
        }
        if (parsed.pathname === "/v1/videos") {
          expect(new Headers(init?.headers).get("Idempotency-Key")).toBe(
            "video-attempt-1",
          );
          expect(JSON.parse(init?.body as string)).toMatchObject({
            duration: 8,
          });
          return jsonResponse({ job_id: "video_1", status: "queued" });
        }
        throw new Error(`unexpected request ${parsed.pathname}`);
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });
    const blob = new Blob(["abc"], { type: "text/plain" });

    expect(
      (
        await client.createImageEdit({
          model: "m",
          prompt: "make it blue",
          image: blob,
        })
      ).data,
    ).toHaveLength(1);
    expect(
      await client.createTranscription({ model: "m", file: blob }),
    ).toMatchObject({ text: "hello" });
    expect(
      (
        await client.uploadFile(
          {
            file: blob,
            filename: "a.txt",
            purpose: "user_data",
          },
          { idempotencyKey: "file-attempt-1" },
        )
      ).id,
    ).toBe("file_1");
    expect(
      (
        await client.createVideoGeneration(
          { model: "m", prompt: "ocean", duration: 8 },
          { idempotencyKey: "video-attempt-1" },
        )
      ).job_id,
    ).toBe("video_1");
  });

  it("exposes scoped operator usage, audit, and cache controls", async () => {
    const fetchMock = vi.fn(
      async (url: string | URL | Request, init?: RequestInit) => {
        const parsed = new URL(String(url));
        if (parsed.pathname === "/v1/admin/usage") {
          expect(parsed.searchParams.get("scope")).toBe("project");
          return jsonResponse({
            from: "2026-07-01T00:00:00Z",
            to: "2026-08-01T00:00:00Z",
            scope: "project",
            group_by: "model",
            totals: {
              key: "total",
              requests: 1,
              input_tokens: 2,
              output_tokens: 3,
              cached_input_tokens: 0,
              cache_write_tokens: 0,
              total_tokens: 5,
              cost_usd: 0.01,
              errors: 0,
              avg_provider_latency_ms: 10,
              avg_total_latency_ms: 11,
            },
            rows: [],
          });
        }
        if (parsed.pathname === "/v1/admin/audit-events") {
          expect(parsed.searchParams.get("limit")).toBe("10");
          return jsonResponse({
            object: "list",
            data: [],
            next_cursor: "next",
          });
        }
        if (parsed.pathname === "/v1/admin/cache/purge") {
          expect(JSON.parse(init?.body as string)).toEqual({ model: "m" });
          return jsonResponse({ object: "cache.purge", purged: 2 });
        }
        throw new Error(`unexpected request ${parsed.pathname}`);
      },
    );
    const client = new PolarisClient({
      baseURL: "https://gw.test",
      fetch: fetchMock as unknown as Fetch,
    });

    expect(
      (await client.getAdminUsage({ scope: "project", group_by: "model" }))
        .totals.total_tokens,
    ).toBe(5);
    expect((await client.listAuditEvents({ limit: 10 })).next_cursor).toBe(
      "next",
    );
    expect((await client.purgeSemanticCache({ model: "m" })).purged).toBe(2);
  });
});
