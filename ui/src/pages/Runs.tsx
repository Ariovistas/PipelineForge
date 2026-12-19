import { useMemo, useState } from "react";
import { api } from "../lib/api";
import { ago, can, duration, trigger } from "../lib/format";
import { href } from "../lib/route";
import type { Me, Repo, RunRow } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Card, Empty, ErrorBox, Pill } from "../components/ui";

export function Runs({ me }: { me: Me | null }) {
  const runs = useApi<{ runs: RunRow[] }>("/v1/runs", 3000);
  const repos = useApi<{ repos: Repo[] } | Repo[]>("/v1/repos");
  const [filter, setFilter] = useState("");
  const [state, setState] = useState("");
  const [msg, setMsg] = useState<string>("");
  const [err, setErr] = useState<unknown>(null);
  const repoList: Repo[] = Array.isArray(repos.data) ? repos.data : repos.data?.repos ?? [];
  const [repo, setRepo] = useState("");
  const rows = useMemo(
    () => (runs.data?.runs ?? []).filter((r) => (!state || r.State === state) && (!filter || `${r.ID} ${r.Repo} ${r.Trigger} ${r.Commit}`.includes(filter))),
    [runs.data, filter, state],
  );
  const submit = async () => {
    setErr(null);
    try {
      const r = await api<{ id: string }>("/v1/runs", { method: "POST", json: { repo: repo || repoList[0]?.name } });
      setMsg(`Queued ${r.id}`);
      runs.reload();
    } catch (e) {
      setErr(e);
    }
  };
  return (
    <div className="page">
      <Card
        title="Runs"
        actions={
          <>
            <input placeholder="Filter by id, repo, trigger or commit" value={filter} onChange={(e) => setFilter(e.target.value)} />
            <select value={state} onChange={(e) => setState(e.target.value)} aria-label="State">
              <option value="">Any state</option>
              {["QUEUED", "RUNNING", "SUCCEEDED", "FAILED", "CANCELED"].map((s) => (
                <option key={s}>{s}</option>
              ))}
            </select>
            {can(me?.allowed, "run.submit") && (
              <>
                <select value={repo} onChange={(e) => setRepo(e.target.value)} aria-label="Repository">
                  {repoList.map((r) => (
                    <option key={r.id} value={r.name}>
                      {r.name}
                    </option>
                  ))}
                </select>
                <button className="primary" onClick={submit} disabled={repoList.length === 0}>
                  Run pipeline
                </button>
              </>
            )}
          </>
        }
      >
        {msg && <div className="note">{msg}</div>}
        <ErrorBox error={err ?? runs.error} />
        {rows.length === 0 ? (
          <Empty>No runs match.</Empty>
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th>Run</th>
                <th>Repo</th>
                <th>Commit</th>
                <th>Trigger</th>
                <th>State</th>
                <th className="num">Jobs</th>
                <th className="num">Tests</th>
                <th className="num">Time</th>
                <th>Created</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.ID}>
                  <td>
                    <a className="mono" href={href({ page: "run", id: r.ID })}>
                      {r.ID}
                    </a>
                    {r.RerunOf && <span className="tag">rerun of {r.RerunOf}</span>}
                  </td>
                  <td>{r.Repo}</td>
                  <td className="mono small">{r.Commit.slice(0, 10)}</td>
                  <td className="small">{trigger(r.Trigger)}</td>
                  <td>
                    <Pill state={r.State} />
                  </td>
                  <td className="num">
                    {r.Done}/{r.Jobs}
                    {r.Cached ? <span className="tag">{r.Cached} cached</span> : null}
                  </td>
                  <td className="num">{r.Tests ? `${r.Tests - r.Failures}/${r.Tests}` : "–"}</td>
                  <td className="num">{duration(r.Seconds)}</td>
                  <td className="muted">{ago(r.CreatedAt)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Card>
    </div>
  );
}
