import { useEffect, useState } from "react";
import type { AuditEvent } from "@jiacheng2004/polaris";
import { useAuditEvents } from "../api/queries";
import { DataTable, type Column } from "../components/DataTable";
import { FilterRow } from "../components/Filters";
import { ErrorNote, PageHeader, Panel, Spinner, Tag } from "../components/ui";

const FILTER_DELAY_MS = 300;

const COLUMNS: Column<AuditEvent>[] = [
  { key: "time", header: "When", mono: true, render: (event) => new Date(event.created_at).toLocaleString() },
  { key: "kind", header: "Event", render: (event) => <Tag tone="accent">{event.kind}</Tag> },
  {
    key: "resource",
    header: "Resource",
    render: (event) => (
      <span className="num" style={{ fontSize: 12 }}>
        {[event.resource_type, event.resource_id].filter(Boolean).join(" · ")}
      </span>
    ),
  },
  { key: "actor", header: "Actor", mono: true, render: (event) => <Identifier value={event.actor_key_id} /> },
  { key: "request", header: "Request", mono: true, render: (event) => <Identifier value={event.request_id} /> },
  {
    key: "meta",
    header: "Metadata",
    render: (event) => (
      <details>
        <summary className="meta" style={{ cursor: "pointer", textTransform: "none" }}>view</summary>
        <pre className="mono" style={{ fontSize: 11, whiteSpace: "pre-wrap", margin: "6px 0 0", color: "var(--text-2)" }}>
          {event.metadata_json || "{}"}
        </pre>
      </details>
    ),
  },
];

export function Audit() {
  const [input, setInput] = useState("");
  const kind = useDelayed(input.trim(), FILTER_DELAY_MS);
  const events = useAuditEvents(kind);

  return (
    <div>
      <PageHeader title="Audit Log" />

      <FilterRow>
        <input
          className="input"
          aria-label="Event"
          placeholder="Exact event, e.g. budget.denied"
          value={input}
          onChange={(event) => setInput(event.target.value)}
          style={{ maxWidth: 300 }}
        />
      </FilterRow>

      {events.isError && <ErrorNote message={events.error.message} />}
      <Panel>
        {events.isPending && <Spinner label="Loading audit events" />}
        {events.data && (
          <DataTable
            columns={COLUMNS}
            rows={events.data.pages.flatMap((page) => page.data)}
            rowKey={(event) => event.id}
            empty="No audit events match this filter."
          />
        )}
        {events.hasNextPage && (
          <div style={{ textAlign: "center", marginTop: 14 }}>
            <button
              type="button"
              className="btn btn-sm"
              disabled={events.isFetchingNextPage}
              onClick={() => void events.fetchNextPage()}
            >
              {events.isFetchingNextPage ? "Loading…" : "Load more"}
            </button>
          </div>
        )}
      </Panel>
    </div>
  );
}

function Identifier({ value }: { value: string }) {
  return <span style={{ fontSize: 12, color: "var(--text-3)" }}>{value || "—"}</span>;
}

/** Returns a value once it has not changed for a while. */
function useDelayed(value: string, delayMs: number): string {
  const [delayed, setDelayed] = useState(value);
  useEffect(() => {
    const timer = setTimeout(() => setDelayed(value), delayMs);
    return () => clearTimeout(timer);
  }, [value, delayMs]);
  return delayed;
}
