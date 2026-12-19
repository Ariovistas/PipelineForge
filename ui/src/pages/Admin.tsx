import { useState } from "react";
import { api } from "../lib/api";
import { ago, bytes, can } from "../lib/format";
import type { Me, User } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Card, Empty, ErrorBox, Pill } from "../components/ui";

interface Roles {
  roles: string[];
  permissions: Record<string, string[]>;
}
interface GCPlan {
  keep: number;
  delete: string[] | null;
  bytes: number;
  protected_reasons: string[];
}

export function Admin({ me }: { me: Me | null }) {
  const admin = can(me?.allowed, "user.manage");
  const users = useApi<{ users: User[] }>(admin ? "/v1/admin/users" : null);
  const roles = useApi<Roles>("/v1/admin/roles");
  const ops = can(me?.allowed, "admin.operate");
  const cache = useApi<{ counters: Record<string, number>; disk: { entries: number; partitions: Record<string, number> } }>(ops ? "/v1/admin/cache" : null);
  const gc = useApi<GCPlan>(ops ? "/v1/admin/gc-plan" : null);
  const [name, setName] = useState("");
  const [role, setRole] = useState("viewer");
  const [issued, setIssued] = useState<{ user: string; token: string } | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const run = async (fn: () => Promise<unknown>) => {
    setErr(null);
    try {
      await fn();
      users.reload();
    } catch (e) {
      setErr(e);
    }
  };
  return (
    <div className="page">
      <ErrorBox error={err} />
      {issued && (
        <div className="note">
          New token for <b>{issued.user}</b> (shown once, only its hash is stored): <code className="wrap">{issued.token}</code>
          <button className="small" onClick={() => setIssued(null)}>
            Hide
          </button>
        </div>
      )}
      <div className="grid-2 wide">
        <Card title="People and roles">
          {!admin ? (
            <Empty>Only an admin can manage people. You are signed in as {me?.principal.name} ({me?.principal.role}).</Empty>
          ) : (
            <>
              <table className="table compact">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Role</th>
                    <th>Token</th>
                    <th>Status</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {(users.data?.users ?? []).map((u) => (
                    <tr key={u.name}>
                      <td>{u.name}</td>
                      <td>
                        {u.role}
                        {u.repos?.length ? <span className="tag">{u.repos.length} repos</span> : null}
                      </td>
                      <td className="mono small">{u.token_id ? `${u.token_id}…` : "–"}</td>
                      <td>
                        <Pill state={u.disabled ? "DENIED" : "ACTIVE"} label={u.disabled ? "disabled" : "active"} />
                      </td>
                      <td className="num">
                        {!u.disabled && (
                          <>
                            <button className="small" onClick={() => run(async () => setIssued(await api<{ user: string; token: string }>(`/v1/admin/users/${u.name}/token`, { method: "POST", json: {} })))}>
                              New token
                            </button>
                            <button className="small danger" onClick={() => run(() => api(`/v1/admin/users/${u.name}/disable`, { method: "POST", json: {} }))}>
                              Disable
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              <form
                className="row"
                onSubmit={(e) => {
                  e.preventDefault();
                  run(() => api("/v1/admin/users", { method: "POST", json: { name, role } }).then(() => setName("")));
                }}
              >
                <input placeholder="new user (lowercase)" value={name} onChange={(e) => setName(e.target.value)} />
                <select value={role} onChange={(e) => setRole(e.target.value)} aria-label="Role">
                  {(roles.data?.roles ?? []).map((r) => (
                    <option key={r}>{r}</option>
                  ))}
                </select>
                <button className="primary" disabled={!name}>
                  Add
                </button>
              </form>
            </>
          )}
        </Card>
        <Card title="Who can do what">
          {roles.data && (
            <table className="table compact matrix">
              <thead>
                <tr>
                  <th>Action</th>
                  {roles.data.roles.map((r) => (
                    <th key={r}>{r}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {Object.entries(roles.data.permissions)
                  .sort()
                  .map(([act, who]) => (
                    <tr key={act}>
                      <td className="mono small">{act}</td>
                      {roles.data!.roles.map((r) => (
                        <td key={r} className={who.includes(r) ? "yes" : "no"}>
                          {who.includes(r) ? "●" : "·"}
                        </td>
                      ))}
                    </tr>
                  ))}
              </tbody>
            </table>
          )}
        </Card>
      </div>
      {ops && (
        <div className="grid-2 even">
          <Card title="Build cache">
            <dl className="kv">
              <dt>Signed entries</dt>
              <dd>{cache.data?.disk.entries ?? 0}</dd>
              <dt>Hits / misses</dt>
              <dd>
                {cache.data?.counters.cache_hits_total ?? 0} / {cache.data?.counters.cache_misses_total ?? 0}
              </dd>
              <dt>Rejected</dt>
              <dd>{cache.data?.counters.cache_rejected_total ?? 0} (tampered, foreign or missing blobs)</dd>
              <dt>Partitions</dt>
              <dd className="small">
                {Object.entries(cache.data?.disk.partitions ?? {})
                  .map(([k, v]) => `${k}: ${v}`)
                  .join(", ") || "–"}
              </dd>
            </dl>
          </Card>
          <Card title="Garbage collection (dry run)">
            {gc.data && (
              <dl className="kv">
                <dt>Kept</dt>
                <dd>{gc.data.keep} blobs</dd>
                <dt>Would delete</dt>
                <dd>
                  {gc.data.delete?.length ?? 0} blobs · {bytes(gc.data.bytes)}
                </dd>
                <dt>Rule</dt>
                <dd className="small">{gc.data.protected_reasons.join("; ")}</dd>
              </dl>
            )}
            <p className="muted small">Apply with pfctl admin gc --apply. Backups: pfctl admin backup --out FILE, then admin verify and admin restore.</p>
          </Card>
        </div>
      )}
      <p className="muted small">Signed in as {me?.principal.name} via {me?.principal.via} · page loaded {ago(new Date().toISOString())}</p>
    </div>
  );
}
