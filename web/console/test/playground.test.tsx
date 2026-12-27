import { act, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { FakeGateway, click, list, model, openPage, problem, type } from "./gateway";

afterEach(() => vi.useRealTimers());

/** Where the events of the first content part belong. */
const part = { item_id: "output_1", output_index: 0, content_index: 0 };

/** Streams the events that a test sends. */
class EventStream {
  readonly response: Response;
  cancelled = false;
  private controller!: ReadableStreamDefaultController<Uint8Array>;
  private sequence = 0;

  constructor() {
    const body = new ReadableStream<Uint8Array>({
      start: (controller) => void (this.controller = controller),
      cancel: () => void (this.cancelled = true),
    });
    this.response = new Response(body, { headers: { "Content-Type": "text/event-stream" } });
  }

  async send(eventType: string, members: object = {}) {
    const event = {
      protocol_version: "v1",
      id: `event_${this.sequence}`,
      sequence: this.sequence++,
      type: eventType,
      timestamp: "2026-07-01T00:00:00Z",
      interaction_id: "interaction_1",
      ...members,
    };
    const text = `event: ${eventType}\ndata: ${JSON.stringify(event)}\n\n`;
    await act(async () => this.controller.enqueue(new TextEncoder().encode(text)));
  }

  async start() {
    await this.send("interaction.created", {
      state: {
        status: "created",
        requested_model: "default-chat",
        resolved_provider: "openai",
        resolved_model: "gpt",
        created_at: "2026-07-01T00:00:00Z",
      },
    });
    const message = { id: "output_1", type: "message", message: { role: "assistant", content: [] } };
    await this.send("output_item.added", { item_id: "output_1", output_index: 0, item: message });
    await this.send("content_part.added", { ...part, part: { type: "output_text", text: "" } });
  }

  async end() {
    await act(async () => this.controller.close());
  }
}

async function openPlayground(stream: EventStream) {
  const gateway = new FakeGateway()
    .on("GET /v1/models", list(model("openai/embed", { modality: "embed", capability_flags: undefined }), model("default-chat")))
    .on("POST /v1/interactions", () => stream.response);
  await openPage("/playground");
  await waitFor(() => expect((screen.getByLabelText("Model") as HTMLSelectElement).value).toBe("default-chat"));
  return gateway;
}

describe("playground", () => {
  it("streams an interaction and shows the text, the route and the usage", async () => {
    const stream = new EventStream();
    const gateway = await openPlayground(stream);
    type("Message", "Hello");
    click("Send");
    expect((await screen.findByRole("button", { name: "Streaming…" })).hasAttribute("disabled")).toBe(true);
    const [call] = gateway.callsTo("POST /v1/interactions");
    expect(call?.headers.get("Accept")).toBe("text/event-stream");
    expect(call?.body).toEqual({
      protocol_version: "v1",
      model: "default-chat",
      input: [
        {
          id: "message_1",
          type: "message",
          message: { role: "user", content: [{ type: "input_text", text: "Hello" }] },
        },
      ],
      output: { modalities: ["text"] },
    });

    await stream.start();
    await stream.send("text.delta", { ...part, delta: "Grüße, " });
    expect(screen.getByText("Grüße,")).toBeTruthy();
    await stream.send("text.delta", { ...part, delta: "世界" });
    await stream.send("usage.final", {
      usage: { records: [{ dimension: "output_tokens", quantity: "7", unit: "token" }] },
    });
    await stream.send("interaction.completed", { state: { status: "completed" } });
    await stream.end();

    await screen.findByRole("button", { name: "Send" });
    expect(screen.getByText("Grüße, 世界")).toBeTruthy();
    expect(screen.getByText("gpt")).toBeTruthy();
    expect(screen.getByText("output_tokens").parentElement?.textContent).toBe("output_tokens7");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("sends instructions and temperature when they are set", async () => {
    const gateway = await openPlayground(new EventStream());
    type("System", "Be brief.");
    type("Temperature", "0");
    click("Send");
    await waitFor(() => expect(gateway.callsTo("POST /v1/interactions")).toHaveLength(1));
    expect(gateway.callsTo("POST /v1/interactions")[0]?.body).toMatchObject({
      instructions: [{ type: "input_text", text: "Be brief." }],
      generation: { temperature: 0 },
    });
  });

  it("keeps the text of an interaction that fails, and says why", async () => {
    const stream = new EventStream();
    await openPlayground(stream);
    click("Send");
    await stream.start();
    await stream.send("text.delta", { ...part, delta: "Half an ans" });
    await stream.send("interaction.failed", {
      state: { status: "failed" },
      error: { type: "provider_error", code: "provider_unavailable", message: "The provider stopped answering." },
    });
    await stream.end();
    expect((await screen.findByRole("alert")).textContent).toContain("The provider stopped answering.");
    expect(screen.getByText("Half an ans")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
  });

  it("shows a refusal of the model", async () => {
    const stream = new EventStream();
    await openPlayground(stream);
    click("Send");
    await stream.start();
    await stream.send("content_part.added", { ...part, part: { type: "refusal", text: "" } });
    await stream.send("refusal.delta", { ...part, delta: "I cannot help with that." });
    expect(screen.getByText("I cannot help with that.")).toBeTruthy();
  });

  it("waits for a model that thinks for a long time", async () => {
    const gateway = await openPlayground(new EventStream());
    gateway.on("POST /v1/interactions", () => new Promise<Response>(() => {}));
    vi.useFakeTimers();
    await act(async () => click("Send"));
    await act(() => vi.advanceTimersByTimeAsync(10 * 60_000));
    expect(screen.getByRole("button", { name: "Streaming…" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("says that a response is incomplete", async () => {
    const stream = new EventStream();
    await openPlayground(stream);
    click("Send");
    await stream.start();
    await stream.send("interaction.incomplete", {
      state: { status: "incomplete", incomplete_details: { reason: "max_output_tokens" } },
    });
    await stream.end();
    expect((await screen.findByRole("alert")).textContent).toContain("incomplete: max_output_tokens");
  });

  it("shows a refused request, and a stream that breaks off", async () => {
    const stream = new EventStream();
    const gateway = await openPlayground(stream);
    gateway.on("POST /v1/interactions", () => problem(422, "unsupported_parameter"));
    click("Send");
    expect((await screen.findByRole("alert")).textContent).toContain("Refused with unsupported_parameter");

    gateway.on("POST /v1/interactions", () => stream.response);
    click("Send");
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    await stream.start();
    await stream.end();
    expect(await screen.findByRole("alert")).toBeTruthy();
  });

  it("stops a response on request without an error", async () => {
    const stream = new EventStream();
    await openPlayground(stream);
    click("Send");
    await stream.start();
    await stream.send("text.delta", { ...part, delta: "One, two" });
    click("Stop");
    await screen.findByRole("button", { name: "Send" });
    expect(stream.cancelled).toBe(true);
    expect(screen.getByText("One, two")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("stops a response when the user leaves the page", async () => {
    const stream = new EventStream();
    await openPlayground(stream);
    click("Send");
    await stream.start();
    act(() => screen.getByRole("link", { name: "Models" }).click());
    await waitFor(() => expect(stream.cancelled).toBe(true));
  });
});
