import { useModels, useProjectUsage } from "../api/queries";
import { ErrorNote, PageHeader, Panel, Spinner } from "../components/ui";
import { useConn } from "../state/connection";
import { BarList, StatTile, TimeSeries, fmtInt, fmtPct, fmtUSD } from "../viz/charts";
import { requestsPerDay, topByCost } from "../viz/usage";
import { summarizeProviders } from "./Providers";

const USAGE_DAYS = 14;

export function Overview() {
  const { canAdministerProject } = useConn();
  return (
    <div>
      <PageHeader title="Overview" />
      <div className="stack-lg">
        {canAdministerProject && <RecentUsage />}
        <Catalog />
      </div>
    </div>
  );
}

function RecentUsage() {
  const byDay = useProjectUsage(USAGE_DAYS, "day");
  const byModel = useProjectUsage(USAGE_DAYS, "model");

  if (byDay.isPending) return <Spinner label="Loading usage" />;
  if (byDay.isError) return <ErrorNote title="Usage analytics unavailable" message={byDay.error.message} />;

  const { totals, rows } = byDay.data;
  const errorRate = totals.requests > 0 ? totals.errors / totals.requests : 0;
  return (
    <>
      <div className="grid">
        <div className="col-3">
          <StatTile
            label={`Requests · ${USAGE_DAYS}d`}
            value={totals.requests}
            spark={rows.map((row) => row.requests)}
          />
        </div>
        <div className="col-3">
          <StatTile label={`Tokens · ${USAGE_DAYS}d`} value={totals.total_tokens} />
        </div>
        <div className="col-3">
          <StatTile
            label={`Est. cost · ${USAGE_DAYS}d`}
            value={totals.cost_usd}
            format={fmtUSD}
            spark={rows.map((row) => row.cost_usd)}
          />
        </div>
        <div className="col-3">
          <StatTile
            label="Error rate"
            value={errorRate}
            format={fmtPct}
            tone={errorRate >= 0.05 ? "var(--status-critical)" : undefined}
          />
        </div>
      </div>

      <div className="grid">
        <Panel className="col-8" title={`Requests · last ${USAGE_DAYS} days`}>
          <TimeSeries label="requests" points={requestsPerDay(rows)} />
        </Panel>
        <Panel className="col-4" title="Top models by cost">
          {byModel.isPending && <Spinner />}
          {byModel.isError && <ErrorNote message={byModel.error.message} />}
          {byModel.data && <BarList items={topByCost(byModel.data.rows, 6)} format={fmtUSD} />}
        </Panel>
      </div>
    </>
  );
}

const count = (n: number, noun: string) => `${fmtInt(n)} ${noun}${n === 1 ? "" : "s"}`;

function Catalog() {
  const models = useModels();

  if (models.isPending) return <Spinner label="Loading the model catalog" />;
  if (models.isError) return <ErrorNote title="Model catalog unavailable" message={models.error.message} />;

  const providers = summarizeProviders(models.data);
  const modelCount = providers.reduce((sum, provider) => sum + provider.modelCount, 0);
  return (
    <Panel title="Provider catalog">
      <div className="stack-sm">
        <div className="status-summary">
          <span className="meta" style={{ textTransform: "none" }}>
            {count(providers.length, "provider")} · {count(modelCount, "model")}
          </span>
        </div>
        <div className="scroll-x">
          <div className="health-strip">
            {providers.map((provider) => (
              <div key={provider.name} className="health-card">
                <div className="health-card-head">
                  <span className="health-card-title">{provider.name}</span>
                  <span className="num" style={{ fontSize: 12, color: "var(--text-2)" }}>
                    {provider.modelCount}
                  </span>
                </div>
                <div className="meta">configured models</div>
              </div>
            ))}
          </div>
        </div>
      </div>
    </Panel>
  );
}
