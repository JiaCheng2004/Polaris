import { useState } from "react";
import type { AdminUsageRow } from "@jiacheng2004/polaris";
import { useProjectUsage, type UsageGroupBy } from "../api/queries";
import { DataTable, type Column } from "../components/DataTable";
import { FilterRow, PresetRange } from "../components/Filters";
import { ErrorNote, PageHeader, Panel, Spinner } from "../components/ui";
import { useConn } from "../state/connection";
import { BarList, StatTile, TimeSeries, fmtInt, fmtMs, fmtPct, fmtUSD } from "../viz/charts";
import { requestsPerDay, topByCost } from "../viz/usage";

const GROUPS: UsageGroupBy[] = ["day", "model", "provider", "modality", "status", "token_source", "cost_source"];

export function Usage() {
  const { project } = useConn();
  const [days, setDays] = useState(30);
  const [groupBy, setGroupBy] = useState<UsageGroupBy>("day");
  const usage = useProjectUsage(days, groupBy);

  return (
    <div>
      <PageHeader title="Usage & Cost" />

      <FilterRow>
        <PresetRange valueDays={days} onChange={setDays} />
        <select
          className="select"
          aria-label="Group by"
          value={groupBy}
          onChange={(event) => setGroupBy(event.target.value as UsageGroupBy)}
          style={{ width: 160 }}
        >
          {GROUPS.map((group) => (
            <option key={group} value={group}>
              by {group}
            </option>
          ))}
        </select>
        <span className="tag tag-muted">{project?.slug}</span>
      </FilterRow>

      {usage.isPending && <Spinner />}
      {usage.isError && <ErrorNote message={usage.error.message} />}
      {usage.data && <Report totals={usage.data.totals} rows={usage.data.rows} groupBy={groupBy} />}
    </div>
  );
}

function Report({
  totals,
  rows,
  groupBy,
}: {
  totals: AdminUsageRow;
  rows: AdminUsageRow[];
  groupBy: UsageGroupBy;
}) {
  const errorRate = totals.requests > 0 ? totals.errors / totals.requests : 0;
  const cacheRate = totals.input_tokens > 0 ? totals.cached_input_tokens / totals.input_tokens : 0;

  const columns: Column<AdminUsageRow>[] = [
    { key: "key", header: groupBy, render: (row) => <span className="num" style={{ fontSize: 12 }}>{row.key}</span> },
    { key: "requests", header: "Requests", align: "right", mono: true, render: (row) => fmtInt(row.requests) },
    { key: "tokens", header: "Tokens", align: "right", mono: true, render: (row) => fmtInt(row.total_tokens) },
    { key: "cached", header: "Cached", align: "right", mono: true, render: (row) => fmtInt(row.cached_input_tokens) },
    { key: "cost", header: "Cost", align: "right", mono: true, render: (row) => fmtUSD(row.cost_usd) },
    {
      key: "errors",
      header: "Errors",
      align: "right",
      mono: true,
      render: (row) =>
        row.errors > 0 ? <span style={{ color: "var(--status-critical)" }}>{fmtInt(row.errors)}</span> : "0",
    },
    {
      key: "latency",
      header: "Avg latency",
      align: "right",
      mono: true,
      render: (row) => fmtMs(row.avg_total_latency_ms),
    },
  ];

  return (
    <>
      <div className="grid">
        <div className="col-3"><StatTile label="Requests" value={totals.requests} /></div>
        <div className="col-3"><StatTile label="Total tokens" value={totals.total_tokens} /></div>
        <div className="col-3"><StatTile label="Est. cost" value={totals.cost_usd} format={fmtUSD} /></div>
        <div className="col-3">
          <StatTile
            label="Error rate"
            value={errorRate}
            format={fmtPct}
            tone={errorRate >= 0.05 ? "var(--status-critical)" : undefined}
          />
        </div>
      </div>

      <div className="grid grid-spaced">
        {groupBy === "day" && (
          <Panel className="col-8" title="Requests over time">
            <TimeSeries label="requests" points={requestsPerDay(rows)} />
          </Panel>
        )}
        <Panel className={groupBy === "day" ? "col-4" : "col-12"} title={`Top ${groupBy} by cost`}>
          <BarList items={topByCost(rows, 8)} format={fmtUSD} />
        </Panel>

        <Panel
          className="col-12"
          title="Token economics"
          actions={<span className="meta">cache hit {fmtPct(cacheRate)}</span>}
        >
          <TokenComposition totals={totals} />
        </Panel>

        <Panel className="col-12" title={`Breakdown by ${groupBy}`}>
          <DataTable columns={columns} rows={rows} rowKey={(row) => row.key} empty="No usage in this range." />
        </Panel>
      </div>
    </>
  );
}

function TokenComposition({ totals }: { totals: AdminUsageRow }) {
  const segments = [
    {
      label: "fresh input",
      value: Math.max(0, totals.input_tokens - totals.cached_input_tokens),
      color: "var(--series-1)",
    },
    { label: "cached input", value: totals.cached_input_tokens, color: "var(--series-2)" },
    { label: "cache write", value: totals.cache_write_tokens, color: "var(--series-3)" },
    { label: "output", value: totals.output_tokens, color: "var(--series-5)" },
  ].filter((segment) => segment.value > 0);
  const total = segments.reduce((sum, segment) => sum + segment.value, 0);

  return (
    <div>
      <div style={{ display: "flex", height: 12, borderRadius: 3, overflow: "hidden", gap: 2, background: "var(--surface-inset)" }}>
        {segments.map((segment) => (
          <div
            key={segment.label}
            title={`${segment.label}: ${fmtInt(segment.value)}`}
            style={{ width: `${(segment.value / total) * 100}%`, background: segment.color }}
          />
        ))}
      </div>
      <div style={{ display: "flex", gap: 14, flexWrap: "wrap", marginTop: 8 }}>
        {segments.map((segment) => (
          <span
            key={segment.label}
            className="meta"
            style={{ display: "inline-flex", alignItems: "center", gap: 5, textTransform: "none" }}
          >
            <span style={{ width: 8, height: 8, background: segment.color, borderRadius: 2 }} />
            {segment.label} {fmtInt(segment.value)}
          </span>
        ))}
      </div>
    </div>
  );
}
