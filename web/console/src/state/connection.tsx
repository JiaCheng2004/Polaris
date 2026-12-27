import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { APIError, PolarisClient, RequestError, type CurrentProject } from "@jiacheng2004/polaris";
import { randomID } from "../api/randomID";
import { saveSetting } from "./storage";

export const BASE_URL_SETTING = "polaris.baseURL";

/** An open connection to a gateway. Only its client holds the credential. */
export interface Connection {
  client: PolarisClient;
  /** Separates the cached data of different connections. */
  cacheKey: string;
  /** The project of the credential, or null if the gateway runs in an evaluation mode. */
  project: CurrentProject | null;
  canAdministerProject: boolean;
  /** The service account and the API key in use. */
  principalID: string;
  credentialID: string;
}

interface ConnectionState {
  conn: Connection | null;
  connecting: boolean;
  error: string | null;
  /** Opens a connection. If that fails, `error` says why. */
  connect: (baseURL: string, credential: string) => Promise<void>;
  disconnect: () => void;
}

const ConnectionContext = createContext<ConnectionState | null>(null);

export function ConnectionProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [conn, setConn] = useState<Connection | null>(null);
  const [connecting, setConnecting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const activeClient = useRef<PolarisClient | null>(null);

  /** Also cancels the requests of the previous connection and forgets its data. */
  const activate = useCallback(
    (next: Connection | null, message: string | null = null) => {
      activeClient.current = next?.client ?? null;
      queryClient.clear();
      setConn(next);
      setError(message);
    },
    [queryClient]
  );

  const connect = useCallback(
    async (baseURL: string, credential: string) => {
      setConnecting(true);
      setError(null);
      try {
        const next = await openConnection(baseURL, credential, (client) => {
          // A late answer to an earlier connection must not end the current one.
          if (client !== activeClient.current) return;
          activate(null, "The gateway no longer accepts this credential. Connect again.");
        });
        saveSetting(BASE_URL_SETTING, next.client.baseURL);
        activate(next);
      } catch (failure) {
        setError(describeFailure(failure));
      } finally {
        setConnecting(false);
      }
    },
    [activate]
  );

  const disconnect = useCallback(() => activate(null), [activate]);

  const value = useMemo(
    () => ({ conn, connecting, error, connect, disconnect }),
    [conn, connecting, error, connect, disconnect]
  );
  return <ConnectionContext.Provider value={value}>{children}</ConnectionContext.Provider>;
}

async function openConnection(
  baseURL: string,
  credential: string,
  onRejectedCredential: (client: PolarisClient) => void
): Promise<Connection> {
  const client = new PolarisClient({
    baseURL,
    apiKey: credential,
    fetch: async (input, init) => {
      const response = await fetch(input, init);
      if (response.status === 401) onRejectedCredential(client);
      return response;
    },
  });
  const principal = await client.getCurrentPrincipal();
  // The other modes are for evaluation. They have no project to manage.
  const project = principal.auth_mode === "project" ? await client.getCurrentProject() : null;
  return {
    client,
    cacheKey: randomID(),
    project,
    canAdministerProject: project !== null && principal.actions.includes("project:admin"),
    principalID: principal.principal_id,
    credentialID: principal.credential_id,
  };
}

function describeFailure(error: unknown): string {
  if (error instanceof APIError) {
    switch (error.status) {
      case 401:
        return "The gateway did not accept the credential. It is missing, invalid, revoked, or expired.";
      case 403:
        return "The credential does not have the project:read action, which the console needs.";
      case 404:
        return "This address does not belong to a Polaris gateway.";
    }
  }
  if (error instanceof RequestError) {
    if (error.code === "invalid_response") return "This address does not belong to a Polaris gateway.";
    return (
      "The gateway cannot be reached. Check the address and that Polaris is running. " +
      `If it is, add ${window.location.origin} to runtime.server.cors.allowed_origins in its configuration.`
    );
  }
  return (error as Error).message;
}

export function useConnection(): ConnectionState {
  const state = useContext(ConnectionContext);
  if (!state) throw new Error("useConnection must be used within ConnectionProvider");
  return state;
}

/** Returns the open connection. For the pages that are only shown while there is one. */
export function useConn(): Connection {
  const { conn } = useConnection();
  if (!conn) throw new Error("There is no open connection");
  return conn;
}
