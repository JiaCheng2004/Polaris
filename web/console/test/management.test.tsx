import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  FakeGateway,
  administrator,
  apiKey,
  click,
  list,
  openPage,
  problem,
  serviceAccount,
  type,
  type Call,
} from "./gateway";

const unreachable = () => Promise.reject(new TypeError("Failed to fetch"));
const idempotencyKeys = (calls: Call[]) => calls.map((call) => call.headers.get("Idempotency-Key"));

/** Answers a list with one entry per page. */
function pages(entries: unknown[]) {
  return ({ query }: Call) => {
    const index = Number(query.cursor ?? 0);
    const more = index + 1 < entries.length;
    return Response.json({
      object: "list",
      data: [entries[index]],
      has_more: more,
      ...(more && { next_cursor: String(index + 1) }),
    });
  };
}

describe("service accounts", () => {
  it("lists the accounts of all pages and protects the one in use", async () => {
    const gateway = new FakeGateway().on(
      "GET /v1/service-accounts",
      pages([
        serviceAccount("1"),
        serviceAccount("2", { revoked_at: "2026-07-02T00:00:00Z" }),
        serviceAccount(administrator.principal_id, { display_name: "Console" }),
      ])
    );
    await openPage("/service-accounts");

    const current = (await screen.findByText("Console")).closest("tr")!;
    expect(within(current).getByText("current account")).toBeTruthy();
    expect((within(current).getByRole("button", { name: "Revoke" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Account 1")).toBeTruthy();
    expect(screen.queryByText("Account 2")).toBeNull();
    expect(gateway.callsTo("GET /v1/service-accounts").map((call) => call.query)).toEqual([
      { limit: "100" },
      { limit: "100", cursor: "1" },
      { limit: "100", cursor: "2" },
    ]);

    screen.getByRole("checkbox", { name: "Show revoked accounts" }).click();
    expect(await screen.findByText("Account 2")).toBeTruthy();
  });

  it("creates an account and shows it", async () => {
    const gateway = new FakeGateway().on("POST /v1/service-accounts", () => {
      gateway.on("GET /v1/service-accounts", list(serviceAccount("new", { display_name: "Indexer" })));
      return Response.json(serviceAccount("new"), { status: 201 });
    });
    await openPage("/service-accounts");
    click("New service account");
    type("Display name", " Indexer ");
    type("Roles (optional, separated by commas)", "worker, production,, worker");
    screen.getByRole("checkbox", { name: /Invoke tools/ }).click();
    click("Create");

    expect(await screen.findByText("Service account created")).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByText("Indexer")).toBeTruthy();
    const [call] = gateway.callsTo("POST /v1/service-accounts");
    expect(call?.headers.get("Idempotency-Key")).toBeTruthy();
    expect(call?.body).toEqual({
      display_name: "Indexer",
      roles: ["worker", "production"],
      actions: [
        "interaction:create",
        "embedding:create",
        "file:read",
        "file:write",
        "media:create",
        "realtime:create",
        "project:read",
      ],
    });
  });

  it("revokes an account after a confirmation", async () => {
    const gateway = new FakeGateway()
      .on("GET /v1/service-accounts", list(serviceAccount("1")))
      .on("DELETE /v1/service-accounts/1", () => new Response(null, { status: 204 }));
    await openPage("/service-accounts");
    await screen.findByText("Account 1");
    click("Revoke");
    expect(gateway.callsTo("DELETE /v1/service-accounts/1")).toHaveLength(0);
    click("Revoke account");
    expect(await screen.findByText("Service account revoked")).toBeTruthy();
    await waitFor(() => expect(gateway.callsTo("GET /v1/service-accounts")).toHaveLength(2));
  });
});

describe("API keys", () => {
  const issued = { ...apiKey("new"), key: "plr_test_new_secret" };

  it("lists the keys of all pages", async () => {
    new FakeGateway()
      .on("GET /v1/service-accounts", list(serviceAccount("account-1", { display_name: "Indexer" })))
      .on("GET /v1/api-keys", pages([apiKey("1"), apiKey(administrator.credential_id)]));
    await openPage("/api-keys");

    const current = (await screen.findByText(`Key ${administrator.credential_id}`)).closest("tr")!;
    expect(within(current).getByText("current credential")).toBeTruthy();
    expect((within(current).getByRole("button", { name: "Revoke" }) as HTMLButtonElement).disabled).toBe(true);
    const other = screen.getByText("Key 1").closest("tr")!;
    expect((within(other).getByRole("button", { name: "Revoke" }) as HTMLButtonElement).disabled).toBe(false);
    expect(await within(other).findByText("Indexer")).toBeTruthy();
  });

  it("asks for revoked keys only on request", async () => {
    const gateway = new FakeGateway();
    await openPage("/api-keys");
    await screen.findByText("Create a service account first");
    screen.getByRole("checkbox", { name: "Show revoked keys" }).click();
    await waitFor(() => expect(gateway.callsTo("GET /v1/api-keys")).toHaveLength(2));
    expect(gateway.callsTo("GET /v1/api-keys").map((call) => call.query.include_revoked)).toEqual(["false", "true"]);
  });

  async function openForm() {
    const button = await screen.findByRole("button", { name: "Issue API key" });
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    button.click();
    await screen.findByRole("dialog", { name: "Issue API key" });
  }

  it("tells expired and revoked keys from those that work", async () => {
    const past = "2026-01-01T00:00:00Z";
    new FakeGateway().on(
      "GET /v1/api-keys",
      list(
        apiKey("lasting"),
        apiKey("running", { expires_at: "2099-01-01T00:00:00Z" }),
        apiKey("over", { expires_at: past }),
        apiKey("revoked", { expires_at: past, revoked_at: past })
      )
    );
    await openPage("/api-keys");
    await screen.findByText("Key lasting");
    const states = ["lasting", "running", "over", "revoked"].map((id) =>
      within(screen.getByText(`Key ${id}`).closest("tr")!)
        .getAllByText(/^(active|expired|revoked)$/)
        .map((tag) => tag.textContent)
    );
    expect(states).toEqual([["active"], ["active"], ["expired"], ["revoked"]]);
  });

  it("shows a new secret once and then forgets it", async () => {
    const gateway = new FakeGateway()
      .on("GET /v1/service-accounts", list(serviceAccount("account-1")))
      .on("POST /v1/api-keys", issued);
    const queryClient = await openPage("/api-keys");
    await openForm();
    expect((screen.getByRole("checkbox", { name: /Administer project/ }) as HTMLInputElement).disabled).toBe(true);
    type("Name", "Indexer deployment");
    click("Issue key");

    const secret = await screen.findByLabelText("New API key");
    expect((secret as HTMLInputElement).value).toBe(issued.key);
    expect(gateway.callsTo("POST /v1/api-keys")[0]?.body).toEqual({
      name: "Indexer deployment",
      principal_id: "account-1",
      roles: ["worker"],
      actions: ["embedding:create", "project:read"],
    });

    // Nothing but the button closes the dialog, because the key would be lost.
    fireEvent.keyDown(document, { key: "Escape" });
    fireEvent.mouseDown(document.querySelector(".dialog-layer")!);
    expect(screen.queryByRole("button", { name: "Close dialog" })).toBeNull();
    expect(screen.getByLabelText("New API key")).toBe(secret);

    click("I stored the key");
    expect(screen.queryByLabelText("New API key")).toBeNull();
    await waitFor(() => expect(queryClient.getMutationCache().getAll()).toHaveLength(0));
  });

  it("repeats a submission with the same idempotency key until its content changes", async () => {
    const gateway = new FakeGateway()
      .on("GET /v1/service-accounts", list(serviceAccount("account-1")))
      .on("POST /v1/api-keys", unreachable);
    await openPage("/api-keys");
    await openForm();
    type("Name", "Indexer");
    for (let attempt = 1; attempt <= 2; attempt += 1) {
      click("Issue key");
      await waitFor(() => expect(gateway.callsTo("POST /v1/api-keys")).toHaveLength(attempt));
      await screen.findByText("This could not be saved");
      await screen.findByRole("button", { name: "Issue key" });
    }
    type("Name", "Indexer 2");
    gateway.on("POST /v1/api-keys", issued);
    click("Issue key");
    await screen.findByLabelText("New API key");

    const [first, second, third] = idempotencyKeys(gateway.callsTo("POST /v1/api-keys"));
    expect(first).toBeTruthy();
    expect(second).toBe(first);
    expect(third).not.toBe(first);
  });

  it("starts with a new idempotency key when the form is opened again", async () => {
    const gateway = new FakeGateway()
      .on("GET /v1/service-accounts", list(serviceAccount("account-1")))
      .on("POST /v1/api-keys", unreachable);
    await openPage("/api-keys");
    for (let attempt = 1; attempt <= 2; attempt += 1) {
      await openForm();
      type("Name", "Indexer");
      click("Issue key");
      await screen.findByText("This could not be saved");
      click("Cancel");
    }
    const [first, second] = idempotencyKeys(gateway.callsTo("POST /v1/api-keys"));
    expect(second).toBeTruthy();
    expect(second).not.toBe(first);
  });

  it("gives a key the account and the expiration that the user selects", async () => {
    const gateway = new FakeGateway()
      .on(
        "GET /v1/service-accounts",
        list(
          serviceAccount("account-1"),
          serviceAccount("account-2", { roles: [], actions: ["file:read"] }),
          serviceAccount("account-3", { revoked_at: "2026-07-02T00:00:00Z" })
        )
      )
      .on("POST /v1/api-keys", issued);
    await openPage("/api-keys");
    await openForm();
    expect(screen.queryByRole("option", { name: "Account account-3" })).toBeNull();
    type("Service account", "account-2");
    type("Name", "Reader");
    type("Expiration (optional)", "2099-12-31T23:30");
    click("Issue key");
    await screen.findByLabelText("New API key");
    expect(gateway.callsTo("POST /v1/api-keys")[0]?.body).toEqual({
      name: "Reader",
      principal_id: "account-2",
      roles: [],
      actions: ["file:read"],
      expires_at: new Date("2099-12-31T23:30").toISOString(),
    });
  });

  it("copies a new secret, or says that the browser refuses it", async () => {
    new FakeGateway()
      .on("GET /v1/service-accounts", list(serviceAccount("account-1")))
      .on("POST /v1/api-keys", issued);
    await openPage("/api-keys");
    await openForm();
    type("Name", "Indexer");
    click("Issue key");
    await screen.findByLabelText("New API key");
    click("Copy");
    expect((await screen.findByRole("alert")).textContent).toContain("refused access to the clipboard");

    const writeText = vi.fn();
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    click("Copy");
    const notification = await screen.findByText("Key copied");
    expect(notification.closest(".toast-region")!.parentElement).toBe(document.body); // the rest of the page is inert
    expect(writeText).toHaveBeenCalledWith(issued.key);
  });

  it("rejects an expiration in the past without a request", async () => {
    const gateway = new FakeGateway().on("GET /v1/service-accounts", list(serviceAccount("account-1")));
    await openPage("/api-keys");
    await openForm();
    type("Name", "Indexer");
    type("Expiration (optional)", "2020-01-01T00:00");
    click("Issue key");
    expect(await screen.findByText("The expiration must be in the future.")).toBeTruthy();
    expect(gateway.callsTo("POST /v1/api-keys")).toHaveLength(0);
  });

  it("reports a refused revocation and loads the list again", async () => {
    const gateway = new FakeGateway()
      .on("GET /v1/api-keys", list(apiKey("1")))
      .on("DELETE /v1/api-keys/1", () => problem(409, "key_in_use"));
    await openPage("/api-keys");
    await screen.findByText("Key 1");
    click("Revoke");
    click("Revoke key");
    expect((await screen.findByRole("alert")).textContent).toContain("Refused with key_in_use");
    await waitFor(() => expect(gateway.callsTo("GET /v1/api-keys")).toHaveLength(2));
  });
});

describe("hard budgets", () => {
  const budget = {
    id: "budget-1",
    organization_id: "organization",
    project_id: "project",
    name: "Monthly limit",
    limit_nanos: "9223372036854775807",
    currency: "USD",
    window: "lifetime",
    version: 3,
    created_at: "2026-07-01T00:00:00Z",
    usage: {
      window_start: "2026-07-01T00:00:00Z",
      window_end: "2026-08-01T00:00:00Z",
      spent_nanos: "1500000000",
      reserved_nanos: "1",
      remaining_nanos: "9223372035354775806",
    },
  };

  it("shows exact amounts", async () => {
    new FakeGateway().on("GET /v1/budgets", list(budget));
    await openPage("/budgets");
    expect(await screen.findByText("$9,223,372,036.854775807")).toBeTruthy();
    expect(screen.getByText("$9,223,372,035.354775806 remaining")).toBeTruthy();
    expect(screen.getByText("$1.5 spent · $0.000000001 held")).toBeTruthy();
  });

  it("creates a budget from an exact amount", async () => {
    const gateway = new FakeGateway().on("POST /v1/budgets", budget);
    await openPage("/budgets");
    click("New hard budget");
    type("Policy name", "Daily limit");
    type("Accounting window", "daily");
    type("USD limit", "0");
    click("Create hard budget");
    expect((await screen.findByRole("alert")).textContent).toContain("greater than zero");

    type("USD limit", "250.000000001");
    click("Create hard budget");
    expect(await screen.findByText("Hard budget created")).toBeTruthy();
    const [call, ...others] = gateway.callsTo("POST /v1/budgets");
    expect(others).toHaveLength(0);
    expect(call?.headers.get("Idempotency-Key")).toBeTruthy();
    expect(call?.body).toEqual({ name: "Daily limit", limit_nanos: "250000000001", window: "daily" });
  });

  it("changes and archives the version that is shown", async () => {
    const gateway = new FakeGateway()
      .on("GET /v1/budgets", list(budget))
      .on("PATCH /v1/budgets/budget-1", budget)
      .on("DELETE /v1/budgets/budget-1", () => new Response(null, { status: 204 }));
    await openPage("/budgets");
    await screen.findByText("Monthly limit");

    click("Edit");
    expect((screen.getByLabelText("USD limit") as HTMLInputElement).value).toBe("9223372036.854775807");
    expect((screen.getByLabelText("Accounting window") as HTMLSelectElement).disabled).toBe(true);
    type("Policy name", "Yearly limit");
    click("Save changes");
    expect(await screen.findByText("Hard budget changed")).toBeTruthy();
    expect(gateway.callsTo("PATCH /v1/budgets/budget-1")[0]?.body).toEqual({
      name: "Yearly limit",
      limit_nanos: budget.limit_nanos,
      window: "lifetime",
      expected_version: 3,
    });

    click("Archive");
    click("Archive budget");
    expect(await screen.findByText("Hard budget archived")).toBeTruthy();
    expect(gateway.callsTo("DELETE /v1/budgets/budget-1")[0]?.query).toEqual({ expected_version: "3" });
  });
});
