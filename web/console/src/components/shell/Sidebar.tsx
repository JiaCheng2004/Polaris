import { NavLink } from "react-router";
import { GearSix } from "@phosphor-icons/react";
import { useConn } from "../../state/connection";
import { NAV, type NavItem } from "./nav";

const GROUPS: NavItem["group"][] = ["Observe", "Manage", "Tools"];

export function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  const { project, canAdministerProject } = useConn();

  const visible = NAV.filter(({ needs }) => {
    if (needs === "admin") return canAdministerProject;
    return needs !== "project" || project !== null;
  });

  return (
    <nav id="primary-navigation" className="app-nav" aria-label="Console sections">
      <div className="brand">
        <span className="brand-mark" aria-hidden />
        <span className="brand-name">Polaris</span>
      </div>

      <div className="nav-scroll">
        {GROUPS.map((g) => {
          const items = visible.filter((it) => it.group === g);
          if (items.length === 0) return null;
          return (
            <div className="nav-group" key={g}>
              <div className="meta nav-group-label">
                {g}
              </div>
              {items.map((it) => (
                <NavLink
                  key={it.to}
                  to={it.to}
                  onClick={onNavigate}
                  className={({ isActive }) => `nav-link${isActive ? " active" : ""}`}
                >
                  <it.icon size={17} weight="regular" aria-hidden />
                  {it.label}
                </NavLink>
              ))}
            </div>
          );
        })}
      </div>

      <div className="nav-footer">
        <NavLink
          to="/settings"
          onClick={onNavigate}
          className={({ isActive }) => `nav-link${isActive ? " active" : ""}`}
        >
          <GearSix size={17} aria-hidden />
          Settings
        </NavLink>
      </div>
    </nav>
  );
}
