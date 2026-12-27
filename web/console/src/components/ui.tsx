import { cloneElement, isValidElement, useId, type ReactElement, type ReactNode } from "react";
import { Tray, WarningCircle } from "@phosphor-icons/react";

export function PageHeader({ title, actions }: { title: ReactNode; actions?: ReactNode }) {
  return (
    <header className="page-head">
      <div className="page-head-main">
        <h1 className="page-title">{title}</h1>
      </div>
      {actions ? <div className="page-head-actions">{actions}</div> : null}
    </header>
  );
}

interface PanelProps {
  title?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}

export function Panel({ title, actions, children, className }: PanelProps) {
  return (
    <section className={`panel ${className ?? ""}`.trim()}>
      {title !== undefined && (
        <header className="panel-head">
          <h2 className="panel-title">{title}</h2>
          {actions}
        </header>
      )}
      <div className="panel-body">{children}</div>
    </section>
  );
}

export function EmptyState({ title, hint }: { title: string; hint?: ReactNode }) {
  return (
    <div className="state state-empty">
      <Tray className="state-icon" size={24} aria-hidden />
      <div className="state-title">{title}</div>
      {hint ? <div className="state-detail">{hint}</div> : null}
    </div>
  );
}

export function Spinner({ label = "Loading data" }: { label?: string }) {
  return (
    <div className="state state-loading" role="status" aria-live="polite">
      <span className="state-title">{label}</span>
      <span className="skeleton skeleton-wide" aria-hidden />
      <span className="skeleton skeleton-medium" aria-hidden />
      <span className="skeleton skeleton-short" aria-hidden />
    </div>
  );
}

export function ErrorNote({
  message,
  title = "Unable to complete this request",
}: {
  message: string;
  title?: string;
}) {
  return (
    <div className="state state-error" role="alert">
      <WarningCircle className="state-icon" size={20} aria-hidden />
      <div>
        <div className="state-title">{title}</div>
        <div className="state-detail">{message}</div>
      </div>
    </div>
  );
}

export function Tag({ children, tone = "muted" }: { children: ReactNode; tone?: "accent" | "muted" }) {
  return <span className={`tag tag-${tone}`}>{children}</span>;
}

export function Field({ label, children }: { label: ReactNode; children: ReactNode }) {
  const generatedId = useId();
  const child = isValidElement(children)
    ? cloneElement(children as ReactElement<{ id?: string }>, {
        id: (children.props as { id?: string }).id ?? generatedId,
      })
    : children;
  const id = isValidElement(child) ? (child.props as { id?: string }).id : generatedId;

  return (
    <div className="field field-spaced">
      <label htmlFor={id}>{label}</label>
      {child}
    </div>
  );
}

export function KeyVal({ k, children }: { k: ReactNode; children: ReactNode }) {
  return (
    <div className="key-value">
      <span className="meta">{k}</span>
      <span className="num key-value-value">{children}</span>
    </div>
  );
}
