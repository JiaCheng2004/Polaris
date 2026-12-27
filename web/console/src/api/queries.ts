import { useRef } from "react";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  paginate,
  type AdminUsageQuery,
  type IdempotentRequestOptions,
  type PolarisClient,
} from "@jiacheng2004/polaris";
import { useConn } from "../state/connection";
import { randomID } from "./randomID";

const LIST_PAGE_SIZE = 100;
const AUDIT_PAGE_SIZE = 50;
const DAY_MS = 24 * 60 * 60 * 1000;

export type UsageGroupBy = NonNullable<AdminUsageQuery["group_by"]>;

export function useModels() {
  return useGatewayQuery(["models"], async (client, signal) => {
    const models = await client.listModels({ includeAliases: true, signal });
    return models.data;
  });
}

export function useServiceAccounts() {
  return useGatewayQuery(["service-accounts"], (client, signal) =>
    collect(paginate((cursor) => client.listServiceAccounts({ cursor, limit: LIST_PAGE_SIZE, signal })))
  );
}

export function useAPIKeys(includeRevoked: boolean) {
  return useGatewayQuery(["api-keys", includeRevoked], (client, signal) =>
    collect(
      paginate((cursor) => client.listProjectApiKeys({ includeRevoked, cursor, limit: LIST_PAGE_SIZE, signal }))
    )
  );
}

export function useHardBudgets() {
  return useGatewayQuery(["budgets"], async (client, signal) => {
    const budgets = await client.listHardBudgets({ signal });
    return budgets.data;
  });
}

/** Loads the project's usage of the last days. */
export function useProjectUsage(days: number, groupBy: UsageGroupBy) {
  return useGatewayQuery(["usage", days, groupBy], (client, signal) => {
    const from = new Date(Date.now() - days * DAY_MS).toISOString();
    return client.getAdminUsage({ scope: "project", group_by: groupBy, from }, { signal });
  });
}

/** Loads the audit log page by page, newest events first. */
export function useAuditEvents(kind: string) {
  const { client, cacheKey } = useConn();
  return useInfiniteQuery({
    queryKey: [cacheKey, "audit-events", kind],
    queryFn: ({ pageParam, signal }) =>
      client.listAuditEvents(
        { kind: kind === "" ? undefined : kind, cursor: pageParam, limit: AUDIT_PAGE_SIZE },
        { signal }
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => (page.has_more ? page.next_cursor : undefined),
  });
}

/** Runs a request that changes something, and then loads the visible lists again. */
export function useChange<Input, Output>(change: (client: PolarisClient, input: Input) => Promise<Output>) {
  const { client, cacheKey } = useConn();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: Input) => change(client, input),
    // Also after a failure, because the gateway may have made the change anyway.
    onSettled: () => void queryClient.invalidateQueries({ queryKey: [cacheKey] }),
    // An answer can contain a new API key. It must not stay in memory.
    gcTime: 0,
  });
}

/**
 * Runs a request that creates something. Sending the same input again repeats the
 * request with the same idempotency key, so that a lost answer cannot lead to a
 * second resource.
 *
 * Use this in the form itself. The key must not outlive the form: the gateway
 * would answer a later, separate submission with the first resource, even if that
 * was revoked in the meantime.
 */
export function useCreation<Input, Output>(
  create: (client: PolarisClient, input: Input, options: IdempotentRequestOptions) => Promise<Output>
) {
  const submission = useRef({ input: "", idempotencyKey: "" });
  return useChange((client, input: Input) => {
    const text = JSON.stringify(input);
    if (submission.current.input !== text) submission.current = { input: text, idempotencyKey: randomID() };
    return create(client, input, { idempotencyKey: submission.current.idempotencyKey });
  });
}

function useGatewayQuery<T>(
  key: readonly unknown[],
  load: (client: PolarisClient, signal: AbortSignal) => Promise<T>
) {
  const { client, cacheKey } = useConn();
  return useQuery({
    queryKey: [cacheKey, ...key],
    queryFn: ({ signal }) => load(client, signal),
  });
}

async function collect<T>(entries: AsyncIterable<T>): Promise<T[]> {
  const result: T[] = [];
  for await (const entry of entries) result.push(entry);
  return result;
}
