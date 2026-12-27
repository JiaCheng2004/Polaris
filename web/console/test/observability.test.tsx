import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AuditEvent } from "@jiacheng2004/polaris";
import { FakeGateway, administrator, click, list, model, openPage, problem, type, usageRow, type Call } from "./gateway";

afterEach(() => vi.useRealTimers());

function auditEvent(id: string, kind: string): AuditEvent {
  return {
    id,
    project_id: "project",
    request_id: `request-${id}`,
    actor_key_id: "",
    kind,
    resource_type: "api_key",
    resource_id: id,
    metadata_json: "",
    created_at: "2026-07-01T00:00:00Z",
  };
}

describe("audit log", () => {
  it("loads older events with the cursor of the gateway", async () => {
    const gateway = new FakeGateway().on("GET /v1/admin/audit-events", ({ query }) =>
      Response.json(
        query.cursor
          ? { ...list(auditEvent("1", "key.created")), next_cursor: "unused" }
          : { ...list(auditEvent("2", "key.revoked")), has_more: true, next_cursor: "older" }
      )
    );
    await openPage("/audit");
    expect(await screen.findByText("key.revoked")).toBeTruthy();
    expect(screen.queryByText("key.created")).toBeNull();

    click("Load more");
    expect(await screen.findByText("key.created")).toBeTruthy();
    expect(screen.getByText("key.revoked")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    expect(gateway.callsTo("GET /v1/admin/audit-events").map((call) => call.query)).toEqual([
      { limit: "50" },
      { limit: "50", cursor: "older" },
    ]);
  });

  it("keeps the loaded events when older ones cannot be loaded", async () => {
    new FakeGateway().on("GET /v1/admin/audit-events", ({ query }) =>
      query.cursor
        ? problem(400, "invalid_cursor")
        : Response.json({ ...list(auditEvent("2", "key.revoked")), has_more: true, next_cursor: "older" })
    );
    await openPage("/audit");
    await screen.findByText("key.revoked");
    click("Load more");
    expect((await screen.findByRole("alert")).textContent).toContain("Refused with invalid_cursor");
    expect(screen.getByText("key.revoked")).toBeTruthy();
  });

  it("filters once the input rests", async () => {
    const gateway = new FakeGateway();
    await openPage("/audit");
    await screen.findByText("No audit events match this filter.");
    const filters = () => gateway.callsTo("GET /v1/admin/audit-events").map((call) => call.query.kind);
    const wait = (milliseconds: number) => act(async () => void vi.advanceTimersByTime(milliseconds));

    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    for (const text of ["key", "key.", "key.created"]) {
      type("Event", text);
      await wait(200);
    }
    expect(filters()).toEqual([undefined]);
    await wait(100);
    expect(filters()).toEqual([undefined, "key.created"]);
  });

  it("ignores the answer to an earlier filter", async () => {
    let answerFirst!: (response: Response) => void;
    const gateway = new FakeGateway().on("GET /v1/admin/audit-events", ({ query }) => {
      if (query.kind === "key.created") return new Promise((resolve) => (answerFirst = resolve));
      return Response.json(list(...(query.kind ? [auditEvent("2", query.kind)] : [])));
    });
    await openPage("/audit");
    await screen.findByText("No audit events match this filter.");
    const filters = () => gateway.callsTo("GET /v1/admin/audit-events").map((call) => call.query.kind);

    type("Event", "key.created");
    await waitFor(() => expect(filters()).toEqual([undefined, "key.created"]));
    type("Event", " key.revoked ");
    expect(await screen.findByText("key.revoked")).toBeTruthy();

    await act(async () => answerFirst(Response.json(list(auditEvent("1", "key.created")))));
    expect(screen.queryByText("key.created")).toBeNull();
    expect(screen.getByText("key.revoked")).toBeTruthy();
    expect(filters()).toEqual([undefined, "key.created", "key.revoked"]);
  });
});

describe("usage", () => {
  const report = ({ query }: Call) =>
    Response.json({
      from: query.from,
      to: "2026-07-02T00:00:00Z",
      scope: query.scope,
      group_by: query.group_by,
      totals: usageRow("total", { requests: 40, errors: 4, input_tokens: 100, cached_input_tokens: 25, cost_usd: 0.15 }),
      rows:
        query.group_by === "day"
          ? [usageRow("2026-07-01", { requests: 40, cost_usd: 0.15 })]
          : [usageRow("cheap", { cost_usd: 0.05 }), usageRow("expensive", { cost_usd: 0.1 })],
    });

  it("asks for the usage of the project", async () => {
    const gateway = new FakeGateway().on("GET /v1/admin/usage", report);
    await openPage("/usage");
    expect(await screen.findByText("10.0%")).toBeTruthy();
    expect(screen.getByText("cache hit 25.0%")).toBeTruthy();
    const [first] = gateway.callsTo("GET /v1/admin/usage");
    expect(first?.query).toEqual({ scope: "project", group_by: "day", from: expect.any(String) });
    expect(Date.now() - Date.parse(first!.query.from!)).toBeGreaterThanOrEqual(30 * 24 * 60 * 60 * 1000);

    type("Group by", "model");
    click("7d");
    await waitFor(() => expect(gateway.callsTo("GET /v1/admin/usage")).toHaveLength(3));
    const last = gateway.callsTo("GET /v1/admin/usage").at(-1)!;
    expect(last.query.group_by).toBe("model");
    expect(Date.now() - Date.parse(last.query.from!)).toBeLessThan(8 * 24 * 60 * 60 * 1000);
  });

  it("scales small costs to the largest one and marks a single day", async () => {
    new FakeGateway().on("GET /v1/admin/usage", report);
    await openPage("/overview");
    const expensive = await screen.findByTitle("expensive");
    const rows = expensive.parentElement!.parentElement!.parentElement!.children;
    const bars = Array.from(rows).map((row) => [
      row.children[0]!.textContent,
      (row.children[1]!.firstElementChild as HTMLElement).style.width,
    ]);
    expect(bars).toEqual([
      ["expensive$0.10", "100%"],
      ["cheap$0.05", "50%"],
    ]);
    expect(screen.getByRole("img", { name: "requests" }).querySelectorAll("circle")).toHaveLength(1);
  });

  it("is not requested without administrator rights", async () => {
    const gateway = new FakeGateway().on("GET /v1/auth/me", { ...administrator, actions: ["project:read"] });
    await openPage("/overview");
    expect(await screen.findByText("1 provider · 1 model")).toBeTruthy();
    expect(gateway.callsTo("GET /v1/admin/usage")).toHaveLength(0);
  });
});

describe("model catalog", () => {
  const models = [
    model("openai/gpt", { display_name: "GPT", status: "ga" }),
    model("openai/embed", { modality: "embed", status: "preview" }),
    model("google/gemini"),
    model("default-chat", { provider: "openai", resolves_to: "openai/gpt" }),
  ];

  it("counts models but not their aliases", async () => {
    new FakeGateway().on("GET /v1/models", list(...models));
    await openPage("/providers");
    const openai = (await screen.findByText("openai")).closest<HTMLElement>(".panel")!;
    expect(within(openai).getByText("2")).toBeTruthy();
    expect(within(openai).getByText("mixed")).toBeTruthy();
    expect(within(openai).getByText("chat · embed")).toBeTruthy();
    expect(screen.queryByText("default-chat")).toBeNull();
  });

  it("explains an empty catalog", async () => {
    new FakeGateway().on("GET /v1/models", { object: "list", data: null });
    await openPage("/providers");
    expect(await screen.findByText("No providers configured")).toBeTruthy();
  });

  it("searches models and shows what an alias resolves to", async () => {
    const gateway = new FakeGateway().on("GET /v1/models", list(...models));
    await openPage("/models");
    const alias = (await screen.findByText("default-chat")).closest("tr")!;
    expect(within(alias).getByText("openai/gpt")).toBeTruthy();
    expect(gateway.callsTo("GET /v1/models")[0]?.query).toEqual({ include_aliases: "true" });

    type("Search models", " gPt ");
    expect(screen.getAllByRole("row")).toHaveLength(2);
    type("Search models", "");
    type("Modality", "embed");
    expect(screen.getAllByRole("row")).toHaveLength(2);
    expect(screen.getByText("openai/embed")).toBeTruthy();
  });
});

describe("loading", () => {
  const overloaded = (seconds: string) => () => problem(503, "overloaded", { "Retry-After": seconds });

  it.each([
    ["when the gateway asks for it", overloaded("2"), 2000],
    ["a second after a network error", () => Promise.reject(new TypeError("Failed to fetch")), 1000],
  ])("repeats a request once, %s", async (_case, answer, delay) => {
    const gateway = new FakeGateway().on("GET /v1/models", answer);
    await openPage("/project");
    const attempts = () => gateway.callsTo("GET /v1/models").length;
    vi.useFakeTimers();
    await act(async () => screen.getByRole("link", { name: "Models" }).click());
    expect(attempts()).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(delay - 100));
    expect(attempts()).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(200));
    expect(attempts()).toBe(2);
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(attempts()).toBe(2);
    expect(screen.getByRole("alert")).toBeTruthy();
  });

  it.each([
    ["a refusal", () => problem(400, "invalid_request")],
    ["a long wait", overloaded("60")],
  ])("does not repeat a request after %s", async (_case, answer) => {
    const gateway = new FakeGateway().on("GET /v1/models", answer);
    await openPage("/models");
    expect((await screen.findByRole("alert")).textContent).toContain("Refused with");
    expect(gateway.callsTo("GET /v1/models")).toHaveLength(1);
  });
});
