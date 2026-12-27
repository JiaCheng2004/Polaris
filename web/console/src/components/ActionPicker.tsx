import { PROJECT_ACTIONS, type ProjectAction } from "@jiacheng2004/polaris";

const DESCRIPTIONS: Record<ProjectAction, { label: string; description: string }> = {
  "interaction:create": {
    label: "Interactions",
    description: "Create canonical interactions and compatibility chat requests.",
  },
  "embedding:create": {
    label: "Embeddings",
    description: "Create vector embeddings.",
  },
  "file:read": {
    label: "Read files",
    description: "List, inspect, and download project files.",
  },
  "file:write": {
    label: "Write files",
    description: "Upload and delete project files.",
  },
  "media:create": {
    label: "Create media",
    description: "Generate images, video, speech, and transcriptions.",
  },
  "realtime:create": {
    label: "Realtime sessions",
    description: "Issue realtime and streaming-transcription sessions.",
  },
  "tool:invoke": {
    label: "Invoke tools",
    description: "Invoke enabled tools and MCP operations.",
  },
  "project:read": {
    label: "Read project",
    description: "Read project metadata, models, and self-scoped usage.",
  },
  "project:admin": {
    label: "Administer project",
    description: "Manage identities and budgets; this action authorizes every project operation.",
  },
};

/** What a new service account may do unless the user chooses otherwise. */
export const WORKLOAD_ACTIONS: ProjectAction[] = PROJECT_ACTIONS.filter((action) => action !== "project:admin");

export function ActionPicker({
  value,
  onChange,
  allowed = PROJECT_ACTIONS,
  legend = "Allowed actions",
}: {
  value: ProjectAction[];
  onChange: (actions: ProjectAction[]) => void;
  allowed?: readonly ProjectAction[];
  legend?: string;
}) {
  const toggle = (action: ProjectAction, checked: boolean) =>
    onChange(checked ? [...value, action] : value.filter((other) => other !== action));

  return (
    <fieldset className="action-picker">
      <legend>{legend}</legend>
      <div className="action-grid">
        {PROJECT_ACTIONS.map((action) => {
          const available = allowed.includes(action);
          return (
            <label
              key={action}
              className={`action-option${action === "project:admin" ? " action-option-elevated" : ""}`}
              data-disabled={!available || undefined}
            >
              <input
                type="checkbox"
                checked={value.includes(action)}
                disabled={!available}
                onChange={(event) => toggle(action, event.target.checked)}
              />
              <span>
                <span className="action-label">{DESCRIPTIONS[action].label}</span>
                <span className="action-description">{DESCRIPTIONS[action].description}</span>
                <code>{action}</code>
              </span>
            </label>
          );
        })}
      </div>
    </fieldset>
  );
}
