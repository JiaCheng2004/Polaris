import { List, Moon, Sun } from "@phosphor-icons/react";
import type { RefObject } from "react";
import { useConn, useConnection } from "../../state/connection";
import { useTheme } from "../../state/theme";

export function TopBar({
  navOpen,
  menuButton,
  onMenu,
}: {
  navOpen: boolean;
  menuButton: RefObject<HTMLButtonElement | null>;
  onMenu: () => void;
}) {
  const { resolvedTheme, toggleTheme } = useTheme();
  const { disconnect } = useConnection();
  const { client, project, canAdministerProject } = useConn();

  return (
    <header className="topbar">
      <button
        ref={menuButton}
        type="button"
        className="btn btn-ghost btn-sm menu-btn"
        onClick={onMenu}
        aria-label={navOpen ? "Close menu" : "Open menu"}
        aria-expanded={navOpen}
        aria-controls="primary-navigation"
      >
        <List size={18} aria-hidden />
      </button>

      <div className="meta topbar-status">
        <span className="status-indicator status-indicator-online" aria-hidden />
        {new URL(client.baseURL).host}
        {project && <span className="topbar-project">/ {project.slug}</span>}
        {!canAdministerProject && <span className="tag read-only-tag">read only</span>}
      </div>

      <div className="topbar-actions">
        <button
          type="button"
          className="btn btn-ghost btn-sm"
          onClick={toggleTheme}
          aria-label={`Switch to ${resolvedTheme === "light" ? "dark" : "light"} theme`}
        >
          {resolvedTheme === "light" ? <Moon size={17} aria-hidden /> : <Sun size={17} aria-hidden />}
        </button>
        <button type="button" className="btn btn-sm" onClick={disconnect}>
          Disconnect
        </button>
      </div>
    </header>
  );
}
