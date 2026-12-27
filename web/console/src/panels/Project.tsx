import { Link } from "react-router";
import type { CurrentProject } from "@jiacheng2004/polaris";
import { KeyVal, PageHeader, Panel, Tag } from "../components/ui";
import { useConn } from "../state/connection";

export function Project({ project }: { project: CurrentProject }) {
  const { canAdministerProject } = useConn();

  return (
    <div>
      <PageHeader title="Project" />
      <div className="grid">
        <Panel
          className="col-8"
          title={
            <span className="panel-title-line">
              {project.name}
              {project.archived_at ? <Tag>archived</Tag> : <Tag tone="accent">active</Tag>}
            </span>
          }
        >
          <KeyVal k="slug">{project.slug}</KeyVal>
          <KeyVal k="project id">{project.id}</KeyVal>
          <KeyVal k="organization id">{project.organization_id}</KeyVal>
          <KeyVal k="version">{project.version}</KeyVal>
          <KeyVal k="created">{new Date(project.created_at).toLocaleString()}</KeyVal>
        </Panel>

        <Panel className="col-4" title="Access">
          <p className="prose project-scope-copy">
            The gateway takes the project from the credential. The console can only see and change this
            project.
          </p>
          <KeyVal k="access">{canAdministerProject ? "project administrator" : "read only"}</KeyVal>
        </Panel>

        {canAdministerProject && (
          <Panel className="col-12" title="Project administration">
            <div className="project-links">
              <Link className="btn" to="/service-accounts">Service accounts</Link>
              <Link className="btn" to="/api-keys">API keys</Link>
              <Link className="btn" to="/budgets">Hard budgets</Link>
            </div>
          </Panel>
        )}
      </div>
    </div>
  );
}
