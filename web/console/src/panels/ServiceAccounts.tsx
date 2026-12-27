import { useState } from "react";
import type { CreateServiceAccountRequest, ServiceAccount } from "@jiacheng2004/polaris";
import { useChange, useCreation, useServiceAccounts } from "../api/queries";
import { ActionPicker, WORKLOAD_ACTIONS } from "../components/ActionPicker";
import { DataTable, type Column } from "../components/DataTable";
import { ConfirmDialog, FormDrawer } from "../components/Modal";
import { useToast } from "../components/Toast";
import { ErrorNote, Field, PageHeader, Panel, Spinner, Tag } from "../components/ui";
import { useConn } from "../state/connection";

export function ServiceAccounts() {
  const { principalID } = useConn();
  const toast = useToast();
  const [creating, setCreating] = useState(false);
  const [includeRevoked, setIncludeRevoked] = useState(false);
  const [revokeTarget, setRevokeTarget] = useState<ServiceAccount | null>(null);

  const accounts = useServiceAccounts();
  const revoke = useChange((client, id: string) => client.revokeServiceAccount(id));

  const confirmRevoke = (account: ServiceAccount) =>
    revoke.mutate(account.id, {
      onSuccess: () => toast.push("Service account revoked", "success"),
      onError: (error) => toast.push(error.message, "error"),
    });

  const columns: Column<ServiceAccount>[] = [
    {
      key: "account",
      header: "Service account",
      render: (account) => (
        <div>
          <div className="table-primary">
            {account.display_name}
            {account.id === principalID && <Tag tone="accent">current account</Tag>}
          </div>
          <div className="meta table-id">{account.id}</div>
        </div>
      ),
    },
    {
      key: "roles",
      header: "Roles",
      render: (account) =>
        account.roles?.length ? account.roles.join(", ") : <span className="meta">none</span>,
    },
    {
      key: "actions",
      header: "Actions",
      render: (account) => <span className="num">{account.actions?.length ?? 0}</span>,
    },
    {
      key: "created",
      header: "Created",
      mono: true,
      render: (account) => new Date(account.created_at).toLocaleDateString(),
    },
    {
      key: "state",
      header: "State",
      render: (account) => (account.revoked_at ? <Tag>revoked</Tag> : <Tag tone="accent">active</Tag>),
    },
    {
      key: "actions-menu",
      header: "",
      align: "right",
      render: (account) =>
        !account.revoked_at && (
          <button
            type="button"
            className="btn btn-danger btn-sm"
            disabled={account.id === principalID || revoke.isPending}
            title={account.id === principalID ? "The console uses this account" : undefined}
            onClick={() => setRevokeTarget(account)}
          >
            Revoke
          </button>
        ),
    },
  ];

  return (
    <div>
      <PageHeader
        title="Service accounts"
        actions={
          <button type="button" className="btn btn-primary btn-sm" onClick={() => setCreating(true)}>
            New service account
          </button>
        }
      />

      <label className="inline-check filter-check">
        <input
          type="checkbox"
          checked={includeRevoked}
          onChange={(event) => setIncludeRevoked(event.target.checked)}
        />
        Show revoked accounts
      </label>

      {accounts.isPending && <Spinner label="Loading service accounts" />}
      {accounts.isError && <ErrorNote message={accounts.error.message} />}
      {accounts.data && (
        <Panel>
          <DataTable
            columns={columns}
            rows={accounts.data.filter((account) => includeRevoked || account.revoked_at === null)}
            rowKey={(account) => account.id}
            empty="Create one service account for each application that uses the gateway."
          />
        </Panel>
      )}

      {creating && <CreateAccountForm onClose={() => setCreating(false)} />}

      {revokeTarget && (
        <ConfirmDialog
          title="Revoke service account"
          body={
            <>
              Revoke <strong>{revokeTarget.display_name}</strong>? All of its API keys stop working. This cannot be
              undone.
            </>
          }
          confirmLabel="Revoke account"
          onConfirm={() => confirmRevoke(revokeTarget)}
          onClose={() => setRevokeTarget(null)}
        />
      )}
    </div>
  );
}

function CreateAccountForm({ onClose }: { onClose: () => void }) {
  const toast = useToast();
  const create = useCreation((client, body: CreateServiceAccountRequest, options) =>
    client.createServiceAccount(body, options)
  );
  const [name, setName] = useState("");
  const [roles, setRoles] = useState("");
  const [actions, setActions] = useState(WORKLOAD_ACTIONS);

  const submit = () =>
    create.mutate(
      { display_name: name.trim(), roles: splitList(roles), actions },
      {
        onSuccess: () => {
          toast.push("Service account created", "success");
          onClose();
        },
      }
    );

  return (
    <FormDrawer
      title="New service account"
      submitLabel="Create"
      canSubmit={name.trim() !== "" && actions.length > 0}
      pending={create.isPending}
      error={create.error?.message ?? null}
      onSubmit={submit}
      onClose={onClose}
    >
      <Field label="Display name">
        <input
          className="input"
          value={name}
          onChange={(event) => setName(event.target.value)}
          maxLength={200}
          required
        />
      </Field>
      <Field label="Roles (optional, separated by commas)">
        <input
          className="input mono"
          value={roles}
          onChange={(event) => setRoles(event.target.value)}
          placeholder="worker, production"
        />
      </Field>
      <ActionPicker value={actions} onChange={setActions} />
    </FormDrawer>
  );
}

function splitList(value: string): string[] {
  const entries = value.split(",").map((entry) => entry.trim());
  return [...new Set(entries.filter((entry) => entry !== ""))];
}
