import { useEffect, useRef, useState, type ReactNode } from "react";
import { Navigate, Route, Routes, useLocation } from "react-router";
import { PageBoundary } from "./components/PageBoundary";
import { Sidebar } from "./components/shell/Sidebar";
import { TopBar } from "./components/shell/TopBar";
import { ErrorNote, PageHeader } from "./components/ui";
import { APIKeys } from "./panels/APIKeys";
import { Audit } from "./panels/Audit";
import { Budgets } from "./panels/Budgets";
import { Connection } from "./panels/Connection";
import { Models } from "./panels/Models";
import { NotFound } from "./panels/NotFound";
import { Overview } from "./panels/Overview";
import { Playground } from "./panels/Playground";
import { Project } from "./panels/Project";
import { Providers } from "./panels/Providers";
import { ServiceAccounts } from "./panels/ServiceAccounts";
import { Settings } from "./panels/Settings";
import { Usage } from "./panels/Usage";
import { useConn, useConnection } from "./state/connection";

export function App() {
  const { conn } = useConnection();
  return (
    <>
      <a className="skip-link" href="#main-content">Skip to main content</a>
      {conn ? <Shell /> : <Connection />}
    </>
  );
}

function Shell() {
  const [navOpen, setNavOpen] = useState(false);
  const { pathname } = useLocation();
  const menuButton = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!navOpen) return;
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      setNavOpen(false);
      menuButton.current?.focus(); // the link that has the focus disappears
    };
    window.addEventListener("keydown", closeOnEscape);
    return () => window.removeEventListener("keydown", closeOnEscape);
  }, [navOpen]);

  return (
    <div className="app" data-nav-open={navOpen}>
      <Sidebar onNavigate={() => setNavOpen(false)} />
      {navOpen && (
        <button
          type="button"
          className="nav-scrim"
          onClick={() => setNavOpen(false)}
          aria-label="Close navigation"
        />
      )}
      <div className="main">
        <TopBar navOpen={navOpen} menuButton={menuButton} onMenu={() => setNavOpen((open) => !open)} />
        <main id="main-content" className="content" tabIndex={-1}>
          <PageBoundary key={pathname}>
            <Pages />
          </PageBoundary>
        </main>
      </div>
    </div>
  );
}

function Pages() {
  const { project } = useConn();
  return (
    <Routes>
      <Route path="/" element={<Navigate to="/overview" replace />} />
      <Route path="/overview" element={<Overview />} />
      <Route path="/usage" element={<AdminOnly><Usage /></AdminOnly>} />
      <Route path="/providers" element={<Providers />} />
      <Route path="/models" element={<Models />} />
      <Route path="/audit" element={<AdminOnly><Audit /></AdminOnly>} />
      <Route path="/project" element={project ? <Project project={project} /> : <NoProject />} />
      <Route path="/service-accounts" element={<AdminOnly><ServiceAccounts /></AdminOnly>} />
      <Route path="/api-keys" element={<AdminOnly><APIKeys /></AdminOnly>} />
      <Route path="/budgets" element={<AdminOnly><Budgets /></AdminOnly>} />
      <Route path="/playground" element={<Playground />} />
      <Route path="/settings" element={<Settings />} />
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

function AdminOnly({ children }: { children: ReactNode }) {
  const { project, canAdministerProject } = useConn();
  if (canAdministerProject) return children;
  if (!project) return <NoProject />;
  return (
    <div>
      <PageHeader title="Project access" />
      <ErrorNote
        title="Administrator credential required"
        message="This page needs the project:admin action. Connect with an administrator credential to manage this project."
      />
    </div>
  );
}

function NoProject() {
  return (
    <div>
      <PageHeader title="Project access" />
      <ErrorNote
        title="This gateway has no projects"
        message="It runs in an evaluation mode. Usage analytics, the audit log, service accounts, API keys, and budgets need the project authentication mode."
      />
    </div>
  );
}
