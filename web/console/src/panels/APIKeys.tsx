import { useState } from "react";
import type {
  CreateProjectApiKeyRequest,
  ProjectAction,
  ProjectApiKey,
  ServiceAccount,
} from "@jiacheng2004/polaris";
import { useAPIKeys, useChange, useCreation, useServiceAccounts } from "../api/queries";
import { ActionPicker } from "../components/ActionPicker";
import { DataTable, type Column } from "../components/DataTable";
import { ConfirmDialog, FormDrawer, Modal } from "../components/Modal";
import { useToast } from "../components/Toast";
import { EmptyState, ErrorNote, Field, PageHeader, Panel, Spinner, Tag } from "../components/ui";
import { useConn } from "../state/connection";

export function APIKeys() {
  const { credentialID } = useConn();
  const toast = useToast();
  const [includeRevoked, setIncludeRevoked] = useState(false);
  const [issuing, setIssuing] = useState(false);
  const [issuedSecret, setIssuedSecret] = useState<string | null>(null);
  const [revokeTarget, setRevokeTarget] = useState<ProjectApiKey | null>(null);

  const accounts = useServiceAccounts();
  const keys = useAPIKeys(includeRevoked);
  const revoke = useChange((client, id: string) => client.revokeProjectApiKey(id));

  const activeAccounts = (accounts.data ?? []).filter((account) => account.revoked_at === null);

  const confirmRevoke = (key: ProjectApiKey) =>
    revoke.mutate(key.id, {
      onSuccess: () => toast.push("API key revoked", "success"),
      onError: (error) => toast.push(error.message, "error"),
    });

  const columns: Column<ProjectApiKey>[] = [
    {
      key: "key",
      header: "API key",
      render: (key) => (
        <div>
          <div className="table-primary">
            {key.name}
            {key.id === credentialID && <Tag tone="accent">current credential</Tag>}
          </div>
          <div className="meta table-id">{key.key_prefix}</div>
        </div>
      ),
    },
    {
      key: "principal",
      header: "Service account",
      mono: true,
      render: (key) => (
        <span className="table-principal" title={key.principal_id}>
          {accounts.data?.find((account) => account.id === key.principal_id)?.display_name ?? key.principal_id}
        </span>
      ),
    },
    {
      key: "actions",
      header: "Actions",
      render: (key) => <span className="num">{key.actions?.length ?? 0}</span>,
    },
    {
      key: "last-used",
      header: "Last used",
      mono: true,
      render: (key) => (key.last_used_at ? new Date(key.last_used_at).toLocaleString() : "never"),
    },
    {
      key: "expiry",
      header: "Expires",
      mono: true,
      render: (key) => (key.expires_at ? new Date(key.expires_at).toLocaleDateString() : "never"),
    },
    {
      key: "state",
      header: "State",
      render: (key) => <KeyState apiKey={key} />,
    },
    {
      key: "actions-menu",
      header: "",
      align: "right",
      render: (key) =>
        !key.revoked_at && (
          <button
            type="button"
            className="btn btn-danger btn-sm"
            disabled={key.id === credentialID || revoke.isPending}
            title={key.id === credentialID ? "The console uses this key" : undefined}
            onClick={() => setRevokeTarget(key)}
          >
            Revoke
          </button>
        ),
    },
  ];

  return (
    <div>
      <PageHeader
        title="API keys"
        actions={
          <button
            type="button"
            className="btn btn-primary btn-sm"
            onClick={() => setIssuing(true)}
            disabled={activeAccounts.length === 0}
          >
            Issue API key
          </button>
        }
      />

      <label className="inline-check filter-check">
        <input
          type="checkbox"
          checked={includeRevoked}
          onChange={(event) => setIncludeRevoked(event.target.checked)}
        />
        Show revoked keys
      </label>

      {(accounts.isPending || keys.isPending) && <Spinner label="Loading API keys" />}
      {accounts.isError && <ErrorNote title="Service accounts unavailable" message={accounts.error.message} />}
      {keys.isError && <ErrorNote message={keys.error.message} />}
      {keys.data && (
        <Panel>
          {accounts.data && activeAccounts.length === 0 && keys.data.length === 0 ? (
            <EmptyState
              title="Create a service account first"
              hint="An API key belongs to one service account and can do no more than that account."
            />
          ) : (
            <DataTable
              columns={columns}
              rows={keys.data}
              rowKey={(key) => key.id}
              empty="No API keys match this view."
            />
          )}
        </Panel>
      )}

      {issuing && (
        <IssueKeyForm
          accounts={activeAccounts}
          onIssued={(secret) => {
            setIssuing(false);
            setIssuedSecret(secret);
          }}
          onClose={() => setIssuing(false)}
        />
      )}

      {issuedSecret && <IssuedKeyDialog secret={issuedSecret} onClose={() => setIssuedSecret(null)} />}

      {revokeTarget && (
        <ConfirmDialog
          title="Revoke API key"
          body={
            <>
              Revoke <strong>{revokeTarget.name}</strong>? Requests with this key will fail. This cannot be
              undone.
            </>
          }
          confirmLabel="Revoke key"
          onConfirm={() => confirmRevoke(revokeTarget)}
          onClose={() => setRevokeTarget(null)}
        />
      )}
    </div>
  );
}

function IssueKeyForm({
  accounts,
  onIssued,
  onClose,
}: {
  accounts: ServiceAccount[];
  onIssued: (secret: string) => void;
  onClose: () => void;
}) {
  const create = useCreation((client, body: CreateProjectApiKeyRequest, options) =>
    client.createProjectApiKey(body, options)
  );
  const [name, setName] = useState("");
  const [account, setAccount] = useState(accounts[0]);
  const [actions, setActions] = useState<ProjectAction[]>(account?.actions ?? []);
  const [expiresAt, setExpiresAt] = useState("");
  const [expiryError, setExpiryError] = useState<string | null>(null);

  const selectAccount = (id: string) => {
    const selected = accounts.find((candidate) => candidate.id === id);
    setAccount(selected);
    setActions(selected?.actions ?? []);
  };

  const submit = () => {
    if (!account) return;
    const expiry = expiresAt === "" ? null : new Date(expiresAt);
    if (expiry && !(expiry.getTime() > Date.now())) {
      setExpiryError("The expiration must be in the future.");
      return;
    }
    setExpiryError(null);
    create.mutate(
      {
        name: name.trim(),
        principal_id: account.id,
        roles: account.roles,
        actions,
        expires_at: expiry?.toISOString(),
      },
      { onSuccess: (created) => onIssued(created.key) }
    );
  };

  return (
    <FormDrawer
      title="Issue API key"
      submitLabel="Issue key"
      canSubmit={name.trim() !== "" && account !== undefined && actions.length > 0}
      pending={create.isPending}
      error={expiryError ?? create.error?.message ?? null}
      onSubmit={submit}
      onClose={onClose}
    >
      <Field label="Name">
        <input
          className="input"
          value={name}
          onChange={(event) => setName(event.target.value)}
          maxLength={200}
          required
        />
      </Field>
      <Field label="Service account">
        <select
          className="select"
          value={account?.id}
          onChange={(event) => selectAccount(event.target.value)}
          required
        >
          {accounts.map(({ id, display_name }) => (
            <option key={id} value={id}>{display_name}</option>
          ))}
        </select>
      </Field>
      <Field label="Expiration (optional)">
        <input
          className="input mono"
          type="datetime-local"
          value={expiresAt}
          onChange={(event) => setExpiresAt(event.target.value)}
        />
      </Field>
      <ActionPicker value={actions} onChange={setActions} allowed={account?.actions ?? []} legend="Key actions" />
      <p className="meta form-hint">A key can only have actions of its service account.</p>
    </FormDrawer>
  );
}

function KeyState({ apiKey }: { apiKey: ProjectApiKey }) {
  if (apiKey.revoked_at) return <Tag>revoked</Tag>;
  if (apiKey.expires_at && Date.parse(apiKey.expires_at) <= Date.now()) return <Tag>expired</Tag>;
  return <Tag tone="accent">active</Tag>;
}

function IssuedKeyDialog({ secret, onClose }: { secret: string; onClose: () => void }) {
  const toast = useToast();

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret);
      toast.push("Key copied", "success");
    } catch {
      // Browsers only offer the clipboard on HTTPS pages and on localhost.
      toast.push("The browser refused access to the clipboard. Select the key and copy it.", "error");
    }
  };

  return (
    <Modal
      title="Store this key now"
      size="wide"
      footer={
        <button type="button" className="btn btn-primary btn-sm" onClick={onClose}>
          I stored the key
        </button>
      }
    >
      <p id="one-time-key-help" className="prose secret-warning">
        The console shows this key only once. After you close this dialog, it cannot be recovered.
      </p>
      <div className="secret-row">
        <input
          className="input mono secret-input"
          readOnly
          value={secret}
          aria-label="New API key"
          aria-describedby="one-time-key-help"
          onFocus={(event) => event.currentTarget.select()}
          autoComplete="off"
          spellCheck={false}
        />
        <button type="button" className="btn btn-sm" onClick={() => void copy()}>
          Copy
        </button>
      </div>
    </Modal>
  );
}
