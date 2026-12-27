import { useState, type FormEvent } from "react";
import { Moon, Sun } from "@phosphor-icons/react";
import { ErrorNote } from "../components/ui";
import { BASE_URL_SETTING, useConnection } from "../state/connection";
import { readSetting } from "../state/storage";
import { useTheme } from "../state/theme";

export function Connection() {
  const { connect, connecting, error } = useConnection();
  const { resolvedTheme, toggleTheme } = useTheme();
  const [baseURL, setBaseURL] = useState(() => readSetting(BASE_URL_SETTING) ?? "http://localhost:8080");
  const [credential, setCredential] = useState("");

  const submit = (event: FormEvent) => {
    event.preventDefault();
    void connect(baseURL, credential);
  };

  return (
    <main id="main-content" className="connection-page" tabIndex={-1}>
      <div className="connection-actions">
        <button
          type="button"
          className="btn btn-ghost btn-sm"
          onClick={toggleTheme}
          aria-label={`Switch to ${resolvedTheme === "light" ? "dark" : "light"} theme`}
        >
          {resolvedTheme === "light" ? <Moon size={17} aria-hidden /> : <Sun size={17} aria-hidden />}
        </button>
      </div>

      <form
        onSubmit={submit}
        className="panel connection-card"
        aria-labelledby="connection-title"
        aria-busy={connecting}
      >
        <div className="connection-brand">
          <span className="brand-mark brand-mark-large" aria-hidden />
          <h1 id="connection-title">Polaris Console</h1>
        </div>
        <p className="connection-intro">
          Connect to a Polaris gateway. The management pages require a credential with the{" "}
          <code>project:admin</code> action.
        </p>

        <div className="field field-spaced">
          <label htmlFor="base">Gateway base URL</label>
          <input
            id="base"
            className="input mono"
            value={baseURL}
            onChange={(event) => setBaseURL(event.target.value)}
            placeholder="http://localhost:8080"
            autoComplete="off"
            spellCheck={false}
          />
        </div>

        <div className="field">
          <label htmlFor="credential">Project credential</label>
          <input
            id="credential"
            className="input mono"
            type="password"
            value={credential}
            onChange={(event) => setCredential(event.target.value)}
            placeholder="plr_production_…"
            aria-describedby="credential-hint"
            autoComplete="new-password"
            spellCheck={false}
          />
        </div>

        <p id="credential-hint" className="meta connection-help">
          Leave this empty if the gateway runs without authentication. In production, the first administrator
          credential comes from the{" "}
          <a href="https://github.com/JiaCheng2004/Polaris/blob/main/docs/AUTHENTICATION.md#the-first-administrator" target="_blank" rel="noreferrer">
            bootstrap command
          </a>
          .
        </p>

        {error && <div className="connection-error"><ErrorNote title="Not connected" message={error} /></div>}

        <button
          className="btn btn-primary connection-submit"
          type="submit"
          disabled={connecting || baseURL.trim() === ""}
        >
          {connecting ? "Connecting…" : "Connect"}
        </button>

        <p className="meta connection-privacy">
          The credential stays in memory only. Refreshing, closing, or disconnecting clears it.
        </p>
      </form>
    </main>
  );
}
