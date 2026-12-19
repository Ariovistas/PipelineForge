import { ago, duration, trigger } from "../lib/format";
import { href } from "../lib/route";
import type { Overview as O } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Card, Digest, Empty, ErrorBox, Meter, Pill, Stat } from "../components/ui";

export function Overview() {
  const { data, error } = useApi<O>("/v1/overview", 3000);
  if (!data) return <ErrorBox error={error} />;
  const runs = data.runs ?? [];
  const recent = runs.slice(0, 8);
  const finished = runs.filter((r) => ["SUCCEEDED", "FAILED"].includes(r.State));
  const green = finished.filter((r) => r.State === "SUCCEEDED").length;
  const rate = finished.length ? Math.round((green / finished.length) * 100) : 0;
  const c = data.counters ?? {};
  const hits = c.cache_hits_total ?? 0;
  const misses = c.cache_misses_total ?? 0;
  const openPreviews = (data.previews ?? []).filter((p) => p.state === "READY");
  const q = data.queue;
  return (
    <div className="page">
      <div className="stats">
        <Stat label="Success rate" value={`${rate}%`} hint={`${green} of ${finished.length} finished runs`} tone={rate >= 80 ? "ok" : "warn"} />
        <Stat label="Queue" value={q.ready} hint={`${q.active} running · oldest ${duration(q.oldest_ready_seconds)}`} />
        <Stat label="Cache hit rate" value={hits + misses ? `${Math.round((hits / (hits + misses)) * 100)}%` : "–"} hint={`${data.cache?.entries ?? 0} signed entries`} />
        <Stat label="Staging" value={`gen ${data.staging?.generation ?? 0}`} hint={data.staging?.health ? data.staging.health.toLowerCase() : "nothing deployed"} tone={data.staging?.health === "HEALTHY" ? "ok" : ""} />
      </div>
      <div className="grid-2">
        <Card className="scroll-x" title="Recent runs" actions={<a href={href({ page: "runs" })}>All runs →</a>}>
          {recent.length === 0 ? (
            <Empty>No runs yet. Submit one with pfctl run submit, or open a pull request.</Empty>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>Run</th>
                  <th>Repo</th>
                  <th>Trigger</th>
                  <th>State</th>
                  <th className="num">Jobs</th>
                  <th>When</th>
                </tr>
              </thead>
              <tbody>
                {recent.map((r) => (
                  <tr key={r.ID}>
                    <td>
                      <a className="mono" href={href({ page: "run", id: r.ID })}>
                        {r.ID}
                      </a>
                    </td>
                    <td>{r.Repo}</td>
                    <td className="small">{trigger(r.Trigger)}</td>
                    <td>
                      <Pill state={r.State} />
                    </td>
                    <td className="num">
                      {r.Done}/{r.Jobs}
                      {r.Cached ? <span className="tag">{r.Cached} cached</span> : null}
                    </td>
                    <td className="muted">{ago(r.CreatedAt)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Card>
        <div className="stack">
          <Card title="Capacity">
            <Meter label="CPU reserved" used={q.reserved_cpu} total={q.cpu_budget} />
            <Meter label="Memory reserved (MiB)" used={q.reserved_mem_mib} total={q.mem_budget_mib} />
            <Meter label="Runner slots busy" used={q.active} total={q.slots} />
          </Card>
          <Card title="Staging" actions={<a href={href({ page: "releases" })}>Releases →</a>}>
            {data.staging?.generation ? (
              <dl className="kv">
                <dt>Release</dt>
                <dd className="mono">{data.staging.release_id}</dd>
                <dt>Digest</dt>
                <dd>
                  <Digest value={data.staging.digest} />
                </dd>
                <dt>Health</dt>
                <dd>
                  <Pill state={data.staging.health} />
                </dd>
                <dt>Rollback to</dt>
                <dd className="mono">{data.staging.previous_release_id || "–"}</dd>
              </dl>
            ) : (
              <Empty>Nothing deployed yet.</Empty>
            )}
          </Card>
          <Card title="Previews" actions={<a href={href({ page: "previews" })}>Previews →</a>}>
            {openPreviews.length === 0 ? (
              <Empty>No open pull request previews.</Empty>
            ) : (
              <ul className="list">
                {openPreviews.map((p) => (
                  <li key={p.key}>
                    <a href={`/previews/${data.repo_names[p.repo_id] ?? p.repo_id}/${p.pr}/`} target="_blank" rel="noreferrer">
                      {data.repo_names[p.repo_id]} #{p.pr}
                    </a>
                    <span className="muted"> gen {p.generation}</span>
                  </li>
                ))}
              </ul>
            )}
          </Card>
        </div>
      </div>
      <Card title="Signals">
        <div className="signals">
          {Object.entries(c)
            .sort()
            .map(([k, v]) => (
              <div key={k} className="signal">
                <span className="mono small">{k.replace(/_total$/, "").replace(/_/g, " ")}</span>
                <b>{v}</b>
              </div>
            ))}
          {Object.keys(c).length === 0 && <Empty>No counters yet.</Empty>}
        </div>
      </Card>
    </div>
  );
}
