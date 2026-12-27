import { useState } from "react";
import type { Model } from "@jiacheng2004/polaris";
import { useModels } from "../api/queries";
import { DataTable, type Column } from "../components/DataTable";
import { FilterRow } from "../components/Filters";
import { ErrorNote, PageHeader, Panel, Spinner, Tag } from "../components/ui";

const MAX_CAPABILITIES = 5;

const COLUMNS: Column<Model>[] = [
  {
    key: "id",
    header: "Model",
    render: (model) => (
      <div>
        <div className="num" style={{ fontSize: 12 }}>{model.id}</div>
        {model.display_name && (
          <div style={{ fontSize: 12, color: "var(--text-3)" }}>{model.display_name}</div>
        )}
      </div>
    ),
  },
  { key: "modality", header: "Modality", render: (model) => <Tag>{model.modality}</Tag> },
  {
    key: "capabilities",
    header: "Capabilities",
    render: (model) => (
      <div style={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
        {model.capabilities?.slice(0, MAX_CAPABILITIES).map((capability) => (
          <Tag key={capability}>{capability}</Tag>
        ))}
      </div>
    ),
  },
  { key: "status", header: "Status", render: (model) => <span className="meta">{model.status ?? "—"}</span> },
  {
    key: "verification",
    header: "Verification",
    render: (model) => <span className="meta">{model.verification_class ?? "—"}</span>,
  },
  {
    key: "tier",
    header: "Cost / Latency",
    render: (model) => (
      <span className="meta">
        {model.cost_tier ?? "—"} / {model.latency_tier ?? "—"}
      </span>
    ),
  },
  {
    key: "resolves",
    header: "Resolves to",
    render: (model) =>
      model.resolves_to ? (
        <span className="num" style={{ fontSize: 12 }}>{model.resolves_to}</span>
      ) : (
        <span className="meta">exact</span>
      ),
  },
];

export function Models() {
  const [search, setSearch] = useState("");
  const [modality, setModality] = useState("");
  const query = useModels();

  const models = query.data ?? [];
  const modalities = [...new Set(models.map((model) => model.modality))].sort();
  const matches = models.filter(
    (model) => (modality === "" || model.modality === modality) && contains(model, search.trim().toLowerCase())
  );

  return (
    <div>
      <PageHeader title="Models" />

      <FilterRow>
        <input
          className="input"
          aria-label="Search models"
          placeholder="Search id, name, family…"
          value={search}
          onChange={(event) => setSearch(event.target.value)}
          style={{ maxWidth: 280 }}
        />
        <select
          className="select"
          aria-label="Modality"
          value={modality}
          onChange={(event) => setModality(event.target.value)}
          style={{ maxWidth: 180 }}
        >
          <option value="">All modalities</option>
          {modalities.map((option) => (
            <option key={option} value={option}>
              {option}
            </option>
          ))}
        </select>
      </FilterRow>

      {query.isPending && <Spinner />}
      {query.isError && <ErrorNote message={query.error.message} />}
      {query.data && (
        <Panel>
          <DataTable columns={COLUMNS} rows={matches} rowKey={(model) => model.id} empty="No models match the filter." />
        </Panel>
      )}
    </div>
  );
}

function contains(model: Model, text: string): boolean {
  return [model.id, model.display_name, model.family_id].some((value) => value?.toLowerCase().includes(text));
}
