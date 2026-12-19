import { useEffect, useState } from "react";
import { api, ApiError } from "../lib/api";
import type { Graph, Issue } from "../lib/types";
import { Dag } from "../components/Dag";
import { Card, ErrorBox } from "../components/ui";

const IMG = "f1ece170ab47cb1800d2eb8aa678534c816e4fa5f7eba88f04dc8f5aac0ae80e";
const SAMPLE = `# .pipelineforge/pipeline.yml
version: 1
name: web-app
jobs:
  lint:
    image: registry.local/pf/toolchain@sha256:${IMG}
    argv: ["sh", "scripts/lint.sh"]
  typecheck:
    image: registry.local/pf/toolchain@sha256:${IMG}
    argv: ["sh", "scripts/typecheck.sh"]
  unit:
    needs: [lint, typecheck]
    image: registry.local/pf/toolchain@sha256:${IMG}
    argv: ["sh", "scripts/test.sh"]
    outputs: [{name: junit, path: out/junit.xml}]
  bundle:
    needs: [lint]
    image: registry.local/pf/toolchain@sha256:${IMG}
    argv: ["sh", "scripts/bundle.sh"]
    cache: true
    outputs: [{name: bundle, path: out/bundle.txt}]
  e2e:
    needs: [bundle]
    image: registry.local/pf/toolchain@sha256:${IMG}
    argv: ["sh", "scripts/e2e.sh"]
    resources: medium
  package:
    needs: [unit, e2e]
    image: registry.local/pf/toolchain@sha256:${IMG}
    argv: ["sh", "scripts/package.sh"]
    resources: medium
    outputs:
      - name: site
        path: out/index.html
`;

interface Result {
  valid: boolean;
  graph?: Graph;
  issues?: Issue[];
}

// The editor never saves anything: the pipeline lives in the repository at
// .pipelineforge/pipeline.yml. It compiles the text with the same compiler
// the scheduler uses and shows the graph or the exact problems.
export function Editor() {
  const [src, setSrc] = useState(() => sessionStorage.getItem("pf.editor") ?? SAMPLE);
  const [res, setRes] = useState<Result | null>(null);
  const [err, setErr] = useState<unknown>(null);
  useEffect(() => {
    sessionStorage.setItem("pf.editor", src);
    const t = setTimeout(async () => {
      try {
        setRes(await api<Result>("/v1/pipelines/validate", { method: "POST", body: src, headers: { "Content-Type": "text/yaml" } }));
        setErr(null);
      } catch (e) {
        if (e instanceof ApiError && e.status === 422) {
          setRes(e.data as Result);
          setErr(null);
        } else setErr(e);
      }
    }, 350);
    return () => clearTimeout(t);
  }, [src]);
  return (
    <div className="page">
      <div className="grid-2 editor">
        <Card title="Pipeline" actions={<button onClick={() => setSrc(SAMPLE)}>Reset sample</button>}>
          <textarea className="code" wrap="off" spellCheck={false} value={src} onChange={(e) => setSrc(e.target.value)} aria-label="Pipeline YAML" />
          <p className="muted small">Pipelines live in the repository at .pipelineforge/pipeline.yml. Images must be pinned by digest; shells, secrets, host mounts and privileged options are refused.</p>
        </Card>
        <div className="stack">
          <ErrorBox error={err} />
          <Card title={res?.valid ? "Compiles" : "Problems"} actions={res && <span className={`pill ${res.valid ? "ok" : "bad"}`}>{res.valid ? "valid" : `${res.issues?.length ?? 0} ${res.issues?.length === 1 ? "issue" : "issues"}`}</span>}>
            {res?.valid && res.graph ? (
              <>
                <Dag jobs={res.graph.jobs} fit />
                <p className="muted small mono hash-line">
                  {res.graph.jobs.length} jobs · {res.graph.jobs.reduce((n, j) => n + j.needs.length, 0)} edges · {res.graph.graph_hash}
                </p>
              </>
            ) : (
              <ul className="issues">
                {(res?.issues ?? []).map((i, k) => (
                  <li key={k}>
                    <code>{i.code}</code> <span className="mono small muted">{i.path}</span>
                    <div>{i.message}</div>
                  </li>
                ))}
              </ul>
            )}
          </Card>
        </div>
      </div>
    </div>
  );
}
