import { useState } from "react";
import { api } from "../lib/api";
import { ago, bytes, can, duration, trigger } from "../lib/format";
import { href } from "../lib/route";
import type { Me, RunDetail as RD } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Dag } from "../components/Dag";
import { LogView } from "../components/LogView";
import { Card, Digest, Empty, ErrorBox, Pill, Stat } from "../components/ui";

interface SBOMSummary {
  digest: string;
  summary: { name: string; files: number; packages: number; created: string };
}

export function RunDetail({ id, attempt, me }: { id: string; attempt?: string; me: Me | null }) {
  const { data, error, reload } = useApi<RD>(`/v1/runs/${id}`, 2500);
  const sbom = useApi<SBOMSummary>(data?.run.sbom_digest ? `/v1/runs/${id}/sbom?summary=1` : null);
  const [node, setNode] = useState<string | undefined>();
  const [err, setErr] = useState<unknown>(null);
  if (!data) return <ErrorBox error={error} />;
  const { run, summary, graph, tasks, attempts } = data;
  const sel = node ?? (attempt ? attempts.find((a) => a.id === attempt)?.node : undefined) ?? tasks.find((t) => t.state === "FAILED")?.node ?? graph.order[graph.order.length - 1];
  const task = tasks.find((t) => t.node === sel);
  const job = graph.jobs.find((j) => j.id === sel);
  const nodeAttempts = attempts.filter((a) => a.node === sel);
  const shownAttempt = attempt && nodeAttempts.some((a) => a.id === attempt) ? attempt : nodeAttempts[nodeAttempts.length - 1]?.id;
  const active = ["QUEUED", "RUNNING"].includes(run.state);
  const act = async (fn: () => Promise<unknown>) => {
    setErr(null);
    try {
      const r = (await fn()) as { id?: string } | undefined;
      if (r?.id && r.id !== id) location.hash = href({ page: "run", id: r.id });
      reload();
    } catch (e) {
      setErr(e);
    }
  };
  const tests = tasks.reduce((n, t) => n + (t.tests?.tests ?? 0), 0);
  const failures = tasks.reduce((n, t) => n + (t.tests?.failures ?? 0) + (t.tests?.errors ?? 0), 0);
  return (
    <div className="page">
      <div className="crumbs">
        <a href={href({ page: "runs" })}>Runs</a> / <span className="mono">{id}</span>
      </div>
      <div className="title-row">
        <h1>
          {data.repo} <span className="muted mono">{summary.Commit.slice(0, 10)}</span>
        </h1>
        <Pill state={run.state} />
        <div className="actions">
          {can(me?.allowed, "run.cancel") && active && (
            <button className="danger" onClick={() => act(() => api(`/v1/runs/${id}/cancel`, { method: "POST", json: { expected_version: run.version, reason: "canceled from the workspace" } }))}>
              Cancel run
            </button>
          )}
          {can(me?.allowed, "run.submit") && !active && <button onClick={() => act(() => api(`/v1/runs/${id}/rerun`, { method: "POST", json: {} }))}>Rerun</button>}
          <a className="button" href={`/v1/evidence/${id}?download=1`} onClick={(e) => download(e, `/v1/evidence/${id}?download=1`, `${id}-evidence.json`)}>
            Evidence
          </a>
          {run.sbom_digest && (
            <a className="button" href={`/v1/runs/${id}/sbom`} onClick={(e) => download(e, `/v1/runs/${id}/sbom`, `${id}.spdx.json`)}>
              SBOM
            </a>
          )}
        </div>
      </div>
      <ErrorBox error={err} />
      <div className="stats">
        <Stat label="Jobs" value={`${summary.Done}/${summary.Jobs}`} hint={summary.Cached ? `${summary.Cached} from verified cache` : "all ran fresh"} />
        <Stat label="Tests" value={tests ? `${tests - failures}/${tests}` : "–"} hint={tests ? (failures ? `${failures} failing` : "all passing") : "no JUnit report"} tone={failures ? "bad" : tests ? "ok" : ""} />
        <Stat label="Duration" value={duration(summary.Seconds)} hint={`created ${ago(run.created_at)}`} />
        <Stat label="Trigger" value={<span className="trigger-val">{trigger(run.trigger_key)}</span>} hint={run.submitted_by ? `by ${run.submitted_by}` : undefined} />
      </div>
      <Card title="Job graph" actions={<span className="muted small mono">{graph.compiler} · graph <Digest value={run.graph_hash} /></span>}>
        <Dag jobs={graph.jobs} tasks={tasks} selected={sel} onSelect={setNode} />
      </Card>
      <div className="grid-2 wide-left">
        <Card title={<>Job <span className="mono">{sel}</span></>} actions={task && <Pill state={task.state} />}>
          {nodeAttempts.length > 1 && (
            <div className="tabs">
              {nodeAttempts.map((a) => (
                <a key={a.id} className={a.id === shownAttempt ? "on" : ""} href={href({ page: "run", id, attempt: a.id })} onClick={() => setNode(a.node)}>
                  epoch {a.epoch} · {a.outcome?.toLowerCase() ?? "running"}
                </a>
              ))}
            </div>
          )}
          {shownAttempt ? <LogView attempt={shownAttempt} /> : <Empty>This job has not started.</Empty>}
        </Card>
        <div className="stack">
          <Card title="Job details">
            {job && (
              <dl className="kv">
                <dt>Image</dt>
                <dd>
                  <code className="small wrap">{job.image}</code>
                </dd>
                <dt>Command</dt>
                <dd>
                  <code className="small">{job.argv.join(" ")}</code>
                </dd>
                <dt>Needs</dt>
                <dd>{job.needs.length ? job.needs.join(", ") : "–"}</dd>
                <dt>Resources</dt>
                <dd>
                  {job.resources}
                  {job.cache ? " · cacheable" : ""}
                </dd>
                <dt>Timeout</dt>
                <dd>{job.timeout_seconds}s</dd>
                {task?.reason && (
                  <>
                    <dt>Reason</dt>
                    <dd className="bad-text">{task.reason}</dd>
                  </>
                )}
                {task?.tests && (
                  <>
                    <dt>Tests</dt>
                    <dd>
                      {task.tests.tests} ran · {task.tests.failures} failed · {task.tests.errors} errors · {task.tests.skipped} skipped
                    </dd>
                  </>
                )}
              </dl>
            )}
            {task?.outputs && Object.keys(task.outputs).length > 0 && (
              <table className="table compact">
                <thead>
                  <tr>
                    <th>Output</th>
                    <th>Digest</th>
                    <th className="num">Size</th>
                  </tr>
                </thead>
                <tbody>
                  {Object.entries(task.outputs).map(([name, d]) => (
                    <tr key={name}>
                      <td>{name}</td>
                      <td>
                        <Digest value={d} />
                      </td>
                      <td className="num">{data.artifacts[d] ? bytes(data.artifacts[d].size) : "–"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </Card>
          <Card title="Supply chain">
            <dl className="kv">
              <dt>Snapshot</dt>
              <dd className="mono small">{data.snapshot.commit.slice(0, 16)}</dd>
              <dt>Source digest</dt>
              <dd>
                <Digest value={data.snapshot.source_digest} />
              </dd>
              <dt>Files</dt>
              <dd>
                {data.snapshot.files} files · {bytes(data.snapshot.bytes)}
              </dd>
              <dt>SBOM</dt>
              <dd>{sbom.data ? `SPDX 2.3 · ${sbom.data.summary.files} files · ${sbom.data.summary.packages} packages` : run.state === "SUCCEEDED" ? "made on first evidence export" : "only for succeeded runs"}</dd>
            </dl>
          </Card>
        </div>
      </div>
      <Card title="Timeline">
        <ol className="timeline">
          {data.events.slice(-40).map((e) => (
            <li key={e.seq}>
              <span className="muted mono small">{new Date(e.at).toLocaleTimeString()}</span>
              <span className="mono small">{e.type}</span>
              <span>{e.entity.replace(`${id}/`, "")}</span>
              <span className="muted">{e.detail}</span>
            </li>
          ))}
        </ol>
      </Card>
    </div>
  );
}

// download fetches with the bearer token, since a plain link cannot send it.
async function download(e: React.MouseEvent, path: string, name: string) {
  e.preventDefault();
  const blob = await api<unknown>(path).then((d) => new Blob([typeof d === "string" ? d : JSON.stringify(d, null, 2)], { type: "application/json" }));
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = name;
  a.click();
  URL.revokeObjectURL(a.href);
}
