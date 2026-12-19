import { api } from "../lib/api";
import { ago, can } from "../lib/format";
import { href } from "../lib/route";
import type { Delivery, Me, Overview, Preview, PullRequest } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Card, Digest, Empty, ErrorBox, Pill } from "../components/ui";
import { useState } from "react";

export function Previews({ me }: { me: Me | null }) {
  const ov = useApi<Overview>("/v1/overview", 4000);
  const pv = useApi<{ previews: Preview[] }>("/v1/previews", 4000);
  const prs = useApi<{ pull_requests: PullRequest[] }>("/v1/pull-requests", 4000);
  const dl = useApi<{ deliveries: Delivery[] }>("/v1/deliveries", 4000);
  const [err, setErr] = useState<unknown>(null);
  const names = ov.data?.repo_names ?? {};
  const close = async (p: Preview) => {
    setErr(null);
    try {
      await api(`/v1/previews/${names[p.repo_id] ?? p.repo_id}/${p.pr}/close`, { method: "POST", json: {} });
      pv.reload();
    } catch (e) {
      setErr(e);
    }
  };
  const previews = pv.data?.previews ?? [];
  return (
    <div className="page">
      <ErrorBox error={err ?? pv.error} />
      <Card title="Pull request previews">
        {previews.length === 0 ? (
          <Empty>No previews. Open a pull request (or send a signed webhook) and a green run publishes one.</Empty>
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th>Pull request</th>
                <th>State</th>
                <th className="num">Gen</th>
                <th>Digest</th>
                <th>From run</th>
                <th>Expires</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {previews.map((p) => {
                const g = p.generations.find((x) => x.generation === p.generation);
                const name = names[p.repo_id] ?? p.repo_id;
                return (
                  <tr key={p.key}>
                    <td>
                      {p.state === "READY" ? (
                        <a href={`/previews/${name}/${p.pr}/`} target="_blank" rel="noreferrer">
                          {name} #{p.pr}
                        </a>
                      ) : (
                        `${name} #${p.pr}`
                      )}
                    </td>
                    <td>
                      <Pill state={p.state} />
                    </td>
                    <td className="num">{p.generation}</td>
                    <td>
                      <Digest value={g?.digest} />
                    </td>
                    <td>{g && <a className="mono" href={href({ page: "run", id: g.run_id })}>{g.run_id}</a>}</td>
                    <td className="muted">{p.state === "READY" ? new Date(p.expires_at).toLocaleString() : "–"}</td>
                    <td className="num">
                      {p.state === "READY" && can(me?.allowed, "preview.manage") && (
                        <button className="small" onClick={() => close(p)}>
                          Close
                        </button>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </Card>
      <div className="grid-2">
        <Card title="Pull requests (desired state)">
          {(prs.data?.pull_requests ?? []).length === 0 ? (
            <Empty>No pull requests seen yet.</Empty>
          ) : (
            <table className="table compact">
              <thead>
                <tr>
                  <th>PR</th>
                  <th>State</th>
                  <th>Head</th>
                  <th className="num">Seq</th>
                  <th>Status</th>
                </tr>
              </thead>
              <tbody>
                {prs.data!.pull_requests.map((p) => (
                  <tr key={p.key}>
                    <td>
                      {names[p.repo_id] ?? p.repo_id} #{p.pr}
                    </td>
                    <td>
                      <Pill state={p.state} />
                    </td>
                    <td className="mono small">{p.head.slice(0, 10)}</td>
                    <td className="num">{p.sequence}</td>
                    <td className="small">{p.status}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Card>
        <Card title="Webhook deliveries">
          {(dl.data?.deliveries ?? []).length === 0 ? (
            <Empty>No deliveries yet. Point your Git host at POST /v1/webhooks with the secret from pfctl webhook secret.</Empty>
          ) : (
            <table className="table compact">
              <thead>
                <tr>
                  <th>Delivery</th>
                  <th>Action</th>
                  <th>State</th>
                  <th className="num">Seen</th>
                  <th>When</th>
                </tr>
              </thead>
              <tbody>
                {dl.data!.deliveries.map((d) => (
                  <tr key={d.id} title={d.reason}>
                    <td className="mono small">{d.id}</td>
                    <td>
                      {d.action || d.event}
                      {d.pr ? ` #${d.pr}` : ""}
                    </td>
                    <td>
                      <Pill state={d.state} />
                      {d.reason && <div className="muted small">{d.reason}</div>}
                    </td>
                    <td className="num">{d.count}</td>
                    <td className="muted">{ago(d.at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Card>
      </div>
    </div>
  );
}
