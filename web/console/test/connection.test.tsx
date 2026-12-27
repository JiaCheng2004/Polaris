import { cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { removeStoredCredential } from "../src/state/storage";
import {
  CREDENTIAL,
  FakeGateway,
  administrator,
  anonymous,
  apiKey,
  click,
  connect,
  openPage,
  problem,
  renderConsole,
} from "./gateway";

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});

describe("connecting", () => {
  it("sends the credential and stores only the address", async () => {
    const gateway = new FakeGateway();
    renderConsole();
    connect(CREDENTIAL, "https://gateway.test/polaris/");

    await waitFor(() => expect(screen.getByRole("alert")).toBeTruthy());
    expect(gateway.callsTo("GET /polaris/v1/auth/me")).toHaveLength(1);

    gateway.on("GET /polaris/v1/auth/me", administrator).on("GET /polaris/v1/project", { slug: "nested" });
    click("Connect");
    await screen.findByRole("button", { name: "Disconnect" });

    expect(screen.getByText("/ nested")).toBeTruthy();
    const [call] = gateway.callsTo("GET /polaris/v1/project");
    expect(call?.headers.get("Authorization")).toBe(`Bearer ${CREDENTIAL}`);
    expect(localStorage.getItem("polaris.baseURL")).toBe("https://gateway.test/polaris");
    expect(JSON.stringify({ ...localStorage, ...sessionStorage })).not.toContain(CREDENTIAL);
  });

  it("offers the last address", () => {
    localStorage.setItem("polaris.baseURL", "https://last.test");
    renderConsole();
    expect((screen.getByLabelText("Gateway base URL") as HTMLInputElement).value).toBe("https://last.test");
  });

  it("removes a credential that an earlier version stored", () => {
    sessionStorage.setItem("polaris.token", "old secret");
    removeStoredCredential();
    expect(sessionStorage.length).toBe(0);
  });

  it("works in a browser that refuses access to its storage", async () => {
    const refuse = () => {
      throw new DOMException("The operation is insecure.", "SecurityError");
    };
    vi.spyOn(window, "localStorage", "get").mockImplementation(refuse);
    vi.spyOn(window, "sessionStorage", "get").mockImplementation(refuse);
    new FakeGateway();

    removeStoredCredential();
    await openPage("/project");
    expect(screen.getByRole("heading", { name: "Project" })).toBeTruthy();
  });

  it("connects without a credential", async () => {
    const gateway = new FakeGateway().on("GET /v1/auth/me", anonymous);
    renderConsole();
    connect("");
    await screen.findByRole("button", { name: "Disconnect" });
    expect(gateway.callsTo("GET /v1/auth/me")[0]?.headers.has("Authorization")).toBe(false);
  });

  const page = () => new Response("<html></html>", { headers: { "Content-Type": "text/html" } });
  const unreachable = () => Promise.reject(new TypeError("Failed to fetch"));
  it.each([
    ["a rejected credential", () => problem(401, "invalid_key"), "did not accept the credential"],
    ["another service", () => problem(404, "not_found"), "does not belong to a Polaris gateway"],
    ["a web page", page, "does not belong to a Polaris gateway"],
    ["a gateway that does not answer", unreachable, "add http://localhost:3000 to runtime.server.cors.allowed_origins"],
    ["an overloaded gateway", () => problem(503, "overloaded"), "Refused with overloaded"],
  ])("explains %s", async (_case, answer, message) => {
    new FakeGateway().on("GET /v1/auth/me", answer);
    renderConsole();
    connect();
    expect((await screen.findByRole("alert")).textContent).toContain(message);
    expect(localStorage.getItem("polaris.baseURL")).toBeNull();
  });

  it("explains a credential that may not read its project", async () => {
    new FakeGateway().on("GET /v1/project", () => problem(403, "permission_denied"));
    renderConsole();
    connect();
    expect((await screen.findByRole("alert")).textContent).toContain("project:read");
  });

  it("explains an invalid address without a request", async () => {
    const gateway = new FakeGateway();
    renderConsole();
    connect(CREDENTIAL, "gateway.test");
    expect((await screen.findByRole("alert")).textContent).toContain("baseURL");
    expect(gateway.callsTo("GET /v1/auth/me")).toHaveLength(0);
  });
});

describe("access", () => {
  const adminPages = ["Usage & Cost", "Audit Log", "Service Accounts", "API Keys", "Hard Budgets"];
  const visiblePages = () => screen.getAllByRole("link").map((link) => link.textContent);

  it("offers every page to a project administrator", async () => {
    new FakeGateway();
    await openPage("/project");
    expect(visiblePages()).toEqual(expect.arrayContaining([...adminPages, "Project", "Playground"]));
  });

  const reader = { ...administrator, actions: ["project:read"] };

  it("offers a reader only what a reader may see", async () => {
    new FakeGateway().on("GET /v1/auth/me", reader);
    await openPage("/project");
    for (const page of adminPages) expect(visiblePages()).not.toContain(page);
    expect(visiblePages()).toEqual(expect.arrayContaining(["Project", "Models"]));
    expect(screen.getByText("read only", { selector: ".tag" })).toBeTruthy();
  });

  it.each([
    ["/usage", "GET /v1/admin/usage"],
    ["/audit", "GET /v1/admin/audit-events"],
    ["/service-accounts", "GET /v1/service-accounts"],
    ["/api-keys", "GET /v1/api-keys"],
    ["/budgets", "GET /v1/budgets"],
  ])("explains to a reader why %s is closed", async (path, request) => {
    const gateway = new FakeGateway().on("GET /v1/auth/me", reader);
    await openPage(path);
    expect(screen.getByRole("alert").textContent).toContain("project:admin");
    expect(gateway.callsTo(request)).toHaveLength(0);
  });

  it("offers the public pages of a gateway without projects", async () => {
    const gateway = new FakeGateway().on("GET /v1/auth/me", anonymous);
    await openPage("/api-keys");

    for (const page of [...adminPages, "Project"]) expect(visiblePages()).not.toContain(page);
    expect(visiblePages()).toEqual(expect.arrayContaining(["Overview", "Models", "Playground"]));
    expect(screen.getByRole("alert").textContent).toContain("This gateway has no projects");
    expect(gateway.callsTo("GET /v1/project")).toHaveLength(0);
  });
});

describe("ending a session", () => {
  it("forgets all loaded data and cancels running requests", async () => {
    const gateway = new FakeGateway();
    const requests = ["GET /v1/models", "GET /v1/admin/usage"];
    for (const request of requests) gateway.on(request, () => new Promise<Response>(() => {}));
    const queryClient = await openPage("/overview");
    await waitFor(() => expect(queryClient.isFetching()).toBe(3));
    click("Disconnect");

    expect(screen.getByRole("heading", { name: "Polaris Console" })).toBeTruthy();
    expect(queryClient.getQueryCache().getAll()).toHaveLength(0);
    for (const request of requests) {
      expect(gateway.callsTo(request).every((call) => call.cancelled)).toBe(true);
    }
    expect((screen.getByLabelText("Project credential") as HTMLInputElement).value).toBe("");
  });

  it("ends when the gateway stops accepting the credential", async () => {
    new FakeGateway().on("GET /v1/models", () => problem(401, "key_expired"));
    const queryClient = await openPage("/overview");
    expect((await screen.findByRole("alert")).textContent).toContain("no longer accepts this credential");
    expect(queryClient.getQueryCache().getAll()).toHaveLength(0);
  });

  it("does not end because of a late answer to an earlier session", async () => {
    let answerLate!: (response: Response) => void;
    const gateway = new FakeGateway()
      .on("GET /v1/api-keys", { data: [apiKey("1")], has_more: false })
      .on("DELETE /v1/api-keys/1", () => new Promise((resolve) => (answerLate = resolve)));
    await openPage("/api-keys");

    await screen.findByText("Key 1");
    click("Revoke");
    click("Revoke key");
    await waitFor(() => expect(gateway.callsTo("DELETE /v1/api-keys/1")).toHaveLength(1));
    click("Disconnect");
    connect("plr_test_other_secret");
    await screen.findByRole("button", { name: "Disconnect" });

    answerLate(problem(401, "invalid_key"));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.getByRole("button", { name: "Disconnect" })).toBeTruthy();
  });
});

describe("the application frame", () => {
  it("has a skip link, a main region and a page for unknown addresses", async () => {
    new FakeGateway();
    await openPage("/does-not-exist");
    expect(screen.getByText("Skip to main content").getAttribute("href")).toBe("#main-content");
    expect(screen.getByRole("main").id).toBe("main-content");
    expect(screen.getByRole("heading", { name: "Page not found" })).toBeTruthy();
    expect(screen.getByText("/does-not-exist")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Return to overview" }).getAttribute("href")).toBe("/overview");
  });

  it("shows an error in place of a page that fails, and keeps the navigation", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    new FakeGateway().on("GET /v1/budgets", { data: [{ id: "budget-1", limit_nanos: "unlimited" }] });
    await openPage("/budgets");
    expect((await screen.findByRole("alert")).textContent).toContain("This page cannot be shown");
    fireEvent.click(screen.getByRole("link", { name: "Project" }));
    expect(await screen.findByRole("heading", { name: "Project" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("opens and closes the navigation of small screens", async () => {
    new FakeGateway();
    await openPage("/project");
    const isOpen = () => screen.queryByRole("button", { name: "Close navigation" }) !== null;
    expect(isOpen()).toBe(false);
    click("Open menu");
    expect(isOpen()).toBe(true);
    screen.getByRole("link", { name: "Models" }).focus();
    fireEvent.keyDown(window, { key: "Escape" });
    expect(isOpen()).toBe(false);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Open menu" }));
    click("Open menu");
    fireEvent.click(screen.getByRole("link", { name: "Models" }));
    expect(isOpen()).toBe(false);
  });

  it("remembers the theme", async () => {
    new FakeGateway();
    await openPage("/settings");
    click("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    cleanup();
    document.documentElement.removeAttribute("data-theme");
    renderConsole();
    expect(document.documentElement.dataset.theme).toBe("dark");
    click("Switch to light theme");
    expect(document.documentElement.dataset.theme).toBe("light");
  });
});
