import { QueryClient } from "@tanstack/react-query";
import { APIError, RequestError } from "@jiacheng2004/polaris";

const RETRY_DELAY_MS = 1000;
const MAX_RETRY_DELAY_MS = 5000;

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: (failures, error) => failures === 0 && isTemporary(error),
        retryDelay: (_failures, error) => retryDelay(error),
        refetchOnWindowFocus: false,
        staleTime: 5000,
      },
    },
  });
}

/** Whether a second attempt can help soon. Longer waits are left to the user. */
function isTemporary(error: Error): boolean {
  if (error instanceof APIError) return error.status >= 500 && retryDelay(error) <= MAX_RETRY_DELAY_MS;
  return error instanceof RequestError && error.code === "network_error";
}

function retryDelay(error: Error): number {
  return (error instanceof APIError ? error.retryAfterMs : undefined) ?? RETRY_DELAY_MS;
}
