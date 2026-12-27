import { useState } from "react";
import type { CreateHardBudgetRequest, HardBudget } from "@jiacheng2004/polaris";
import { formatNanos, nanosToDecimal, nanosToUSD, usdToNanos } from "../api/money";
import { useChange, useCreation, useHardBudgets } from "../api/queries";
import { DataTable, type Column } from "../components/DataTable";
import { ConfirmDialog, FormDrawer } from "../components/Modal";
import { useToast } from "../components/Toast";
import { ErrorNote, Field, PageHeader, Panel, Spinner, Tag } from "../components/ui";

type BudgetWindow = HardBudget["window"];

const WINDOWS: BudgetWindow[] = ["daily", "monthly", "lifetime"];

export function Budgets() {
  const toast = useToast();
  /** The open form: for a new budget, or for an existing one. */
  const [form, setForm] = useState<{ budget?: HardBudget } | null>(null);
  const [archiveTarget, setArchiveTarget] = useState<HardBudget | null>(null);

  const budgets = useHardBudgets();
  const archive = useChange((client, budget: HardBudget) => client.archiveHardBudget(budget.id, budget.version));

  const confirmArchive = (budget: HardBudget) =>
    archive.mutate(budget, {
      onSuccess: () => toast.push("Hard budget archived", "success"),
      onError: (error) => toast.push(error.message, "error"),
    });

  const columns: Column<HardBudget>[] = [
    {
      key: "name",
      header: "Policy",
      render: (budget) => (
        <div>
          <div className="table-primary">{budget.name}</div>
          <div className="meta table-id">{budget.id}</div>
        </div>
      ),
    },
    {
      key: "mode",
      header: "Mode",
      render: () => <Tag tone="accent">hard</Tag>,
    },
    {
      key: "limit",
      header: "USD limit",
      align: "right",
      mono: true,
      render: (budget) => nanosToUSD(budget.limit_nanos),
    },
    {
      key: "nanos",
      header: "Nano-USD",
      align: "right",
      mono: true,
      render: (budget) => formatNanos(budget.limit_nanos),
    },
    {
      key: "window",
      header: "Window",
      render: (budget) => <span className="meta">{budget.window}</span>,
    },
    {
      key: "usage",
      header: "Current window",
      align: "right",
      render: ({ usage }) =>
        usage && (
          <div>
            <strong>{nanosToUSD(usage.remaining_nanos)} remaining</strong>
            <div className="meta">
              {nanosToUSD(usage.spent_nanos)} spent · {nanosToUSD(usage.reserved_nanos)} held
            </div>
          </div>
        ),
    },
    {
      key: "actions",
      header: "",
      align: "right",
      render: (budget) => (
        <div className="table-actions">
          <button
            type="button"
            className="btn btn-sm"
            disabled={archive.isPending}
            onClick={() => setForm({ budget })}
          >
            Edit
          </button>
          <button
            type="button"
            className="btn btn-danger btn-sm"
            disabled={archive.isPending}
            onClick={() => setArchiveTarget(budget)}
          >
            Archive
          </button>
        </div>
      ),
    },
  ];

  return (
    <div>
      <PageHeader
        title="Hard budgets"
        actions={
          <button type="button" className="btn btn-primary btn-sm" onClick={() => setForm({})}>
            New hard budget
          </button>
        }
      />

      <p className="prose page-intro">
        The gateway reserves the expected cost of a request before it calls a provider, and settles the
        actual cost afterwards. Every budget in this list applies.
      </p>

      {budgets.isPending && <Spinner label="Loading hard budgets" />}
      {budgets.isError && <ErrorNote message={budgets.error.message} />}
      {budgets.data && (
        <Panel>
          <DataTable
            columns={columns}
            rows={budgets.data}
            rowKey={(budget) => budget.id}
            empty="This project has no hard budgets."
          />
        </Panel>
      )}

      {form && <BudgetForm budget={form.budget} onClose={() => setForm(null)} />}

      {archiveTarget && (
        <ConfirmDialog
          title="Archive hard budget"
          body={
            <>
              Archive <strong>{archiveTarget.name}</strong>? It no longer limits new requests. Requests that
              are already running still count against it.
            </>
          }
          confirmLabel="Archive budget"
          onConfirm={() => confirmArchive(archiveTarget)}
          onClose={() => setArchiveTarget(null)}
        />
      )}
    </div>
  );
}

function BudgetForm({ budget, onClose }: { budget?: HardBudget; onClose: () => void }) {
  const toast = useToast();
  const save = useCreation((client, body: CreateHardBudgetRequest, options) =>
    budget
      ? client.updateHardBudget(budget.id, { ...body, expected_version: budget.version })
      : client.createHardBudget(body, options)
  );
  const [name, setName] = useState(budget?.name ?? "");
  const [limit, setLimit] = useState(budget ? nanosToDecimal(budget.limit_nanos) : "");
  const [window, setWindow] = useState<BudgetWindow>(budget?.window ?? "monthly");
  const [limitError, setLimitError] = useState<string | null>(null);

  const submit = () => {
    let limitNanos: string;
    try {
      limitNanos = usdToNanos(limit);
    } catch (error) {
      setLimitError((error as Error).message);
      return;
    }
    setLimitError(null);
    save.mutate(
      { name: name.trim(), limit_nanos: limitNanos, window },
      {
        onSuccess: () => {
          toast.push(budget ? "Hard budget changed" : "Hard budget created", "success");
          onClose();
        },
      }
    );
  };

  return (
    <FormDrawer
      title={budget ? "Edit hard budget" : "New hard budget"}
      submitLabel={budget ? "Save changes" : "Create hard budget"}
      canSubmit={name.trim() !== "" && limit.trim() !== ""}
      pending={save.isPending}
      error={limitError ?? save.error?.message ?? null}
      onSubmit={submit}
      onClose={onClose}
    >
      <Field label="Policy name">
        <input
          className="input"
          value={name}
          onChange={(event) => setName(event.target.value)}
          maxLength={200}
          required
        />
      </Field>
      <Field label="USD limit">
        <input
          className="input mono"
          type="text"
          inputMode="decimal"
          value={limit}
          onChange={(event) => setLimit(event.target.value)}
          placeholder="250.00"
          aria-describedby="budget-limit-hint"
          required
        />
      </Field>
      <p id="budget-limit-hint" className="meta form-hint">
        Up to nine decimal places. The amount is stored without rounding.
      </p>
      <Field label="Accounting window">
        <select
          className="select"
          value={window}
          onChange={(event) => setWindow(event.target.value as BudgetWindow)}
          disabled={budget !== undefined}
        >
          {WINDOWS.map((option) => (
            <option key={option} value={option}>{option}</option>
          ))}
        </select>
      </Field>
      {budget && (
        <p className="meta form-hint">
          What was already spent counts against the new limit. For another window, archive this budget and
          create a new one.
        </p>
      )}
    </FormDrawer>
  );
}
