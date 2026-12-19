import { useState } from "react";
import { api } from "../lib/api";
import { ago, can } from "../lib/format";
import { href } from "../lib/route";
import type { Me, Overview, Release, RunRow, Staging } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Card, Digest, Empty, ErrorBox, Pill } from "../components/ui";

export function Releases({ me }: { me: Me | null }) {
  const rel = useApi<{ releases: Release[] }>("/v1/releases", 3000);
  const stg = useApi<Staging>("/v1/staging", 3000);
  const ov = useApi<Overview>("/v1/overview", 6000);
  const [err, setErr] = useState<unknown>(null);
  const [note, setNote] = useState("");
  const [run, setRun] = useState("");
  const act = async (label: string, fn: () => Promise<unknown>) => {
    setErr(null);
    setNote("");
    try {
      await fn();
      setNote(label);
      rel.reload();
      stg.reload();
    } catch (e) {
      setErr(e);
    }
  };
  const green: RunRow[] = (ov.data?.runs ?? []).filter((r) => r.State === "SUCCEEDED");
  const releases = rel.data?.releases ?? [];
  const s = stg.data;
  return (
    <div className="page">
      <ErrorBox error={err} />
      {note && <div className="note">{note}</div>}
      <div className="grid-2">
        <Card title="Staging" actions={s?.health && <Pill state={s.health} />}>
          {s?.generation ? (
            <>
              <dl className="kv">
                <dt>Generation</dt>
                <dd>{s.generation}</dd>
                <dt>Release</dt>
                <dd className="mono">{s.release_id}</dd>
                <dt>Digest</dt>
                <dd>
                  <Digest value={s.digest} />
                </dd>
                <dt>Previous</dt>
                <dd className="mono">{s.previous_release_id || "–"}</dd>
              </dl>
              <div className="row">
                <a className="button" href="/staging/" onClick={(e) => e.currentTarget.blur()} target="_blank" rel="noreferrer">
                  Open staging
                </a>
                {can(me?.allowed, "release.deploy") && s.previous_digest && (
                  <button className="danger" onClick={() => act("Rolled back to the previous release.", () => api("/v1/staging/rollback", { method: "POST", json: {} }))}>
                    Roll back
                  </button>
                )}
              </div>
            </>
          ) : (
            <Empty>Nothing deployed yet.</Empty>
          )}
          {s?.history && s.history.length > 0 && (
            <ol className="timeline compact">
              {[...s.history].reverse().map((h, i) => (
                <li key={i}>
                  <span className="mono small">gen {h.generation}</span>
                  <Pill state={h.kind === "failed" ? "FAILED" : h.kind === "rollback" ? "ROLLED_BACK" : "DEPLOYED"} label={h.kind} />
                  <span className="mono small">{h.release_id}</span>
                  <span className="muted small">
                    {h.actor} · {ago(h.at)}
                    {h.detail ? ` · ${h.detail}` : ""}
                  </span>
                </li>
              ))}
            </ol>
          )}
        </Card>
        <Card title="Propose a release">
          {can(me?.allowed, "release.propose") ? (
            <>
              <p className="muted small">Pick a green run. The release gate checks its tests, SBOM and outputs before a reviewer sees it; a different person must approve the exact candidate hash.</p>
              <div className="row">
                <select value={run} onChange={(e) => setRun(e.target.value)} aria-label="Run">
                  <option value="">Choose a succeeded run…</option>
                  {green.map((r) => (
                    <option key={r.ID} value={r.ID}>
                      {r.ID} · {r.Repo} · {r.Commit.slice(0, 8)}
                    </option>
                  ))}
                </select>
                <button className="primary" disabled={!run} onClick={() => act(`Proposed a release from ${run}.`, () => api("/v1/releases", { method: "POST", json: { run_id: run, artifact: "site" } }))}>
                  Propose
                </button>
              </div>
            </>
          ) : (
            <Empty>Your role ({me?.principal.role}) cannot propose releases.</Empty>
          )}
        </Card>
      </div>
      <Card title="Releases">
        {releases.length === 0 ? (
          <Empty>No releases yet.</Empty>
        ) : (
          <div className="releases">
            {releases.map((r) => (
              <article key={r.id} className="release">
                <header>
                  <span className="mono">{r.id}</span>
                  <Pill state={r.state} />
                  <span className="muted small">
                    from <a href={href({ page: "run", id: r.run_id })}>{r.run_id}</a> · proposed by {r.proposed_by} · {ago(r.created_at)}
                  </span>
                </header>
                <div className="release-body">
                  <dl className="kv">
                    <dt>Artifact</dt>
                    <dd>
                      {r.artifact} <Digest value={r.digest} />
                    </dd>
                    <dt>Candidate</dt>
                    <dd>
                      <Digest value={r.candidate_hash} n={20} />
                    </dd>
                    <dt>Approval</dt>
                    <dd>{r.approval ? `${r.approval.reviewer}, ${ago(r.approval.at)}` : "waiting for a reviewer"}</dd>
                    {r.fail_reason && (
                      <>
                        <dt>Failed</dt>
                        <dd className="bad-text">{r.fail_reason}</dd>
                      </>
                    )}
                  </dl>
                  {r.gate && (
                    <ul className="gate">
                      {r.gate.map((g) => (
                        <li key={g}>✓ {g}</li>
                      ))}
                    </ul>
                  )}
                </div>
                <footer className="row">
                  {r.state === "PROPOSED" && can(me?.allowed, "release.approve") && r.proposed_by !== me?.principal.name && (
                    <button className="primary" onClick={() => act(`Approved ${r.id}.`, () => api(`/v1/releases/${r.id}/approve`, { method: "POST", json: { candidate_hash: r.candidate_hash } }))}>
                      Approve this candidate
                    </button>
                  )}
                  {r.state === "PROPOSED" && r.proposed_by === me?.principal.name && <span className="muted small">Waiting for a different person to approve (two-person rule).</span>}
                  {r.state === "APPROVED" && can(me?.allowed, "release.deploy") && (
                    <button className="primary" onClick={() => act(`Deployed ${r.id} to staging.`, () => api(`/v1/releases/${r.id}/deploy`, { method: "POST", json: {} }))}>
                      Deploy to staging
                    </button>
                  )}
                </footer>
              </article>
            ))}
          </div>
        )}
      </Card>
    </div>
  );
}
