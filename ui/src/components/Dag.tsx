import { layout, NODE_H, NODE_W } from "../lib/dag";
import { tone } from "../lib/format";
import type { GraphJob, Task } from "../lib/types";

export function Dag({ jobs, tasks, selected, onSelect, fit }: { jobs: GraphJob[]; tasks?: Task[]; selected?: string; onSelect?: (id: string) => void; fit?: boolean }) {
  let l;
  try {
    l = layout(jobs);
  } catch (e) {
    return <div className="error">{String(e)}</div>;
  }
  const state = new Map((tasks ?? []).map((t) => [t.node, t]));
  const job = new Map(jobs.map((j) => [j.id, j]));
  return (
    <div className="dag-wrap">
      <svg className="dag" viewBox={`0 0 ${l.width} ${l.height}`} width="100%" style={{ maxWidth: l.width, minWidth: fit ? 0 : Math.min(l.width, 640) }} role="img" aria-label="Job graph">
        <defs>
          <marker id="arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="7" markerHeight="7" orient="auto">
            <path d="M0,0 L8,4 L0,8 z" className="arrowhead" />
          </marker>
        </defs>
        {l.edges.map((e) => (
          <path key={`${e.from}-${e.to}`} d={e.path} className="edge" markerEnd="url(#arrow)" />
        ))}
        {l.nodes.map((n) => {
          const t = state.get(n.id);
          const j = job.get(n.id);
          const cls = `node ${t ? tone(t.state) : "idle"} ${selected === n.id ? "sel" : ""}`;
          return (
            <g key={n.id} className={cls} transform={`translate(${n.x},${n.y})`} onClick={() => onSelect?.(n.id)} tabIndex={0} role="button" aria-label={`${n.id} ${t?.state ?? ""}`}>
              <rect width={NODE_W} height={NODE_H} rx={9} />
              <text x={12} y={18} className="node-title">
                {n.id.length > 17 ? n.id.slice(0, 16) + "…" : n.id}
              </text>
              <text x={12} y={34} className="node-sub">
                {t ? t.state.toLowerCase().replace(/_/g, " ") : j?.resources ?? "small"}
                {t?.cached ? " · cache" : j?.cache && !t ? " · cacheable" : ""}
                {t?.tests ? ` · ${t.tests.tests} tests` : ""}
              </text>
            </g>
          );
        })}
      </svg>
    </div>
  );
}
