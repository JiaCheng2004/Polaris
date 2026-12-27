import { QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { vi } from "vitest";
import type {
  AdminUsageRow,
  CurrentPrincipal,
  CurrentProject,
  Model,
  ProjectApiKey,
  ServiceAccount,
} from "@jiacheng2004/polaris";
import { createQueryClient } from "../src/api/queryClient";
import { App } from "../src/app";
import { ToastProvider } from "../src/components/Toast";
import { ConnectionProvider } from "../src/state/connection";
import { ThemeProvider } from "../src/state/theme";

export const CREDENTIAL = "plr_test_administrator_secret";

export const project: CurrentProject = {
  id: "11111111-1111-4111-8111-111111111111",
  organization_id: "22222222-2222-4222-8222-222222222222",
  slug: "test-project",
  name: "Test project",
  version: 1,
  created_at: "2026-07-01T00:00:00Z",
  archived_at: null,
};

export const administrator: CurrentPrincipal = {
  object: "principal",
  authenticated: true,
  organization_id: project.organization_id,
  project_id: project.id,
  principal_id: "33333333-3333-4333-8333-333333333333",
  principal_kind: "service_account",
  credential_id: "key-administrator",
  key_prefix: "plr_test",
  roles: [],
  actions: ["project:read", "project:admin"],
  auth_mode: "project",
  token_source: "api_key",
};

/** The answer of a gateway without authentication. */
export const anonymous: CurrentPrincipal = {
  ...administrator,
  authenticated: false,
  organization_id: "",
  project_id: "",
  principal_id: "",
  principal_kind: "",
  credential_id: "",
  key_prefix: "",
  actions: [],
  auth_mode: "none",
  token_source: "anonymous",
};

export function serviceAccount(id: string, changes: Partial<ServiceAccount> = {}): ServiceAccount {
  return {
    id,
    organization_id: project.organization_id,
    project_id: project.id,
    display_name: `Account ${id}`,
    roles: ["worker"],
    actions: ["embedding:create", "project:read"],
    version: 1,
    created_at: "2026-07-01T00:00:00Z",
    revoked_at: null,
    ...changes,
  };
}

export function apiKey(id: string, changes: Partial<ProjectApiKey> = {}): ProjectApiKey {
  return {
    id,
    name: `Key ${id}`,
    project_id: project.id,
    principal_id: "account-1",
    key_prefix: `plr_test_${id}`,
    roles: ["worker"],
    actions: ["embedding:create"],
    created_at: "2026-07-01T00:00:00Z",
    expires_at: null,
    last_used_at: null,
    revoked_at: null,
    ...changes,
  };
}

export function model(id: string, changes: Partial<Model> = {}): Model {
  return {
    id,
    object: "model",
    kind: "provider_variant",
    provider: id.split("/", 1)[0]!,
    provider_variant: id,
    status: "ga",
    modality: "chat",
    capability_flags: {
      chat: true,
      vision: false,
      file_input: false,
      image_generation: false,
      image_edit: false,
      video_generation: false,
      tool_calling: false,
      streaming: true,
    },
    lifecycle: { enabled: true },
    ...changes,
  };
}

export function usageRow(key: string, changes: Partial<AdminUsageRow> = {}): AdminUsageRow {
  return {
    key,
    requests: 0,
    input_tokens: 0,
    output_tokens: 0,
    cached_input_tokens: 0,
    cache_write_tokens: 0,
    total_tokens: 0,
    cost_usd: 0,
    errors: 0,
    avg_provider_latency_ms: 0,
    avg_total_latency_ms: 0,
    ...changes,
  };
}

export function list(...data: unknown[]) {
  return { object: "list", data, has_more: false };
}

export function problem(status: number, code: string, headers: HeadersInit = {}): Response {
  const error = { type: "test_error", code, message: `Refused with ${code}` };
  return Response.json({ error }, { status, headers });
}

export interface Call {
  path: string;
  query: Record<string, string>;
  headers: Headers;
  body: unknown;
  cancelled: boolean;
}

type Answer = (call: Call) => Response | Promise<Response>;

/** Answers the requests of the console in place of a gateway, and records them. */
export class FakeGateway {
  private readonly answers = new Map<string, Answer>();
  private readonly recorded: Array<Call & { request: string }> = [];

  constructor() {
    this.on("GET /v1/auth/me", administrator)
      .on("GET /v1/project", project)
      .on("GET /v1/models", list(model("openai/gpt")))
      .on("GET /v1/service-accounts", list())
      .on("GET /v1/api-keys", list())
      .on("GET /v1/budgets", list())
      .on("GET /v1/admin/audit-events", list())
      .on("GET /v1/admin/usage", {
        from: "2026-07-01T00:00:00Z",
        to: "2026-07-02T00:00:00Z",
        scope: "project",
        group_by: "day",
        totals: usageRow("total"),
        rows: [],
      });
    vi.stubGlobal("fetch", (input: string | URL, init?: RequestInit) => this.fetch(input, init));
  }

  /** Sets the answer to a request such as "GET /v1/models". */
  on(request: string, answer: Answer | object): this {
    this.answers.set(request, typeof answer === "function" ? (answer as Answer) : () => Response.json(answer));
    return this;
  }

  callsTo(request: string): Call[] {
    return this.recorded.filter((call) => call.request === request);
  }

  private fetch(input: string | URL, init: RequestInit = {}): Promise<Response> {
    const url = new URL(input);
    const request = `${init.method ?? "GET"} ${url.pathname}`;
    const call = {
      request,
      path: url.pathname,
      query: Object.fromEntries(url.searchParams),
      headers: new Headers(init.headers),
      body: typeof init.body === "string" ? JSON.parse(init.body) : undefined,
      cancelled: false,
    };
    this.recorded.push(call);

    const answer = this.answers.get(request) ?? (() => problem(404, "not_found"));
    return new Promise((resolve, reject) => {
      init.signal?.addEventListener("abort", () => {
        call.cancelled = true;
        reject(new DOMException("Aborted", "AbortError"));
      });
      new Promise<Response>((settle) => settle(answer(call))).then(resolve, reject);
    });
  }
}

/** Renders the console as main.tsx does, without a connection. */
export function renderConsole(path = "/overview") {
  const queryClient = createQueryClient();
  render(
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <ConnectionProvider>
            <MemoryRouter initialEntries={[path]}>
              <App />
            </MemoryRouter>
          </ConnectionProvider>
        </ToastProvider>
      </QueryClientProvider>
    </ThemeProvider>
  );
  return queryClient;
}

export function connect(credential = CREDENTIAL, baseURL = "https://gateway.test") {
  type("Gateway base URL", baseURL);
  type("Project credential", credential);
  click("Connect");
}

/** Renders one page of the console with an open connection. */
export async function openPage(path: string) {
  const queryClient = renderConsole(path);
  connect();
  await screen.findByRole("navigation");
  return queryClient;
}

export function type(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

export function click(button: string) {
  fireEvent.click(screen.getByRole("button", { name: button }));
}
