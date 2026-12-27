import { KeyVal, PageHeader, Panel } from "../components/ui";
import { useConn, useConnection } from "../state/connection";
import { useTheme } from "../state/theme";

export function Settings() {
  const { disconnect } = useConnection();
  const { client, project, canAdministerProject, credentialID } = useConn();
  const { theme, setTheme } = useTheme();

  return (
    <div>
      <PageHeader title="Settings" />
      <div className="grid">
        <Panel className="col-6" title="Connection">
          <KeyVal k="Gateway">{new URL(client.baseURL).host}</KeyVal>
          <KeyVal k="Project">{project?.slug ?? "none (evaluation mode)"}</KeyVal>
          <KeyVal k="Access">{canAdministerProject ? "project administrator" : "read only"}</KeyVal>
          <KeyVal k="Credential">kept in memory only</KeyVal>
          {credentialID && <KeyVal k="Credential id">{credentialID}</KeyVal>}
          <div className="panel-actions">
            <button type="button" className="btn btn-danger btn-sm" onClick={disconnect}>
              Disconnect
            </button>
          </div>
        </Panel>

        <Panel className="col-6" title="Appearance">
          <fieldset className="field fieldset-reset">
            <legend>Theme</legend>
            <div className="button-group">
              {(["system", "light", "dark"] as const).map((option) => (
                <button
                  type="button"
                  key={option}
                  aria-pressed={theme === option}
                  className={`btn btn-sm ${theme === option ? "btn-primary" : ""}`}
                  onClick={() => setTheme(option)}
                >
                  {option}
                </button>
              ))}
            </div>
          </fieldset>
        </Panel>
      </div>
    </div>
  );
}
