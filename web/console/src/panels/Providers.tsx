import type { Model } from "@jiacheng2004/polaris";
import { useModels } from "../api/queries";
import { EmptyState, ErrorNote, PageHeader, Spinner, Tag } from "../components/ui";

export interface ProviderSummary {
  name: string;
  modelCount: number;
  statuses: string[];
  modalities: string[];
}

/** Groups the configured models by provider. Aliases are other names of these models. */
export function summarizeProviders(models: Model[]): ProviderSummary[] {
  const groups = new Map<string, Model[]>();
  for (const model of models) {
    if (model.resolves_to) continue;
    const provider = model.provider || model.id.split("/", 1)[0] || "unknown";
    groups.set(provider, [...(groups.get(provider) ?? []), model]);
  }
  return [...groups]
    .map(([name, group]) => ({
      name,
      modelCount: group.length,
      statuses: distinct(group.map((model) => model.status)),
      modalities: distinct(group.map((model) => model.modality)),
    }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

function distinct(values: Array<string | undefined>): string[] {
  return [...new Set(values.filter((value) => value !== undefined && value !== ""))].sort() as string[];
}

export function Providers() {
  const models = useModels();
  const providers = summarizeProviders(models.data ?? []);

  return (
    <div>
      <PageHeader title="Providers" />
      {models.isPending && <Spinner />}
      {models.isError && <ErrorNote title="Provider catalog unavailable" message={models.error.message} />}
      {models.data && providers.length === 0 && (
        <EmptyState title="No providers configured" hint="Add a provider and its models to the gateway configuration." />
      )}
      {providers.length > 0 && (
        <div className="grid">
          {providers.map((provider) => (
            <ProviderCard key={provider.name} provider={provider} />
          ))}
        </div>
      )}
    </div>
  );
}

function ProviderCard({ provider }: { provider: ProviderSummary }) {
  const { name, modelCount, statuses, modalities } = provider;
  return (
    <div className="col-4">
      <div className="panel" style={{ padding: "16px" }}>
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginBottom: 12 }}>
          <span style={{ fontWeight: 600, fontSize: 14 }}>{name}</span>
          {statuses.length > 0 && <Tag>{statuses.length === 1 ? statuses[0] : "mixed"}</Tag>}
        </div>
        <div className="num" style={{ fontSize: 24 }}>{modelCount}</div>
        <div className="meta">configured models</div>
        <div className="meta" style={{ marginTop: 12, textTransform: "none" }}>
          {modalities.join(" · ")}
        </div>
      </div>
    </div>
  );
}
