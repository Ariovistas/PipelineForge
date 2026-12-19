import type { GraphJob } from "./types";

export interface Node {
  id: string;
  x: number;
  y: number;
  level: number;
}
export interface Edge {
  from: string;
  to: string;
  path: string;
}
export interface Layout {
  nodes: Node[];
  edges: Edge[];
  width: number;
  height: number;
}

export const NODE_W = 150;
export const NODE_H = 44;
const GAP_X = 70;
const GAP_Y = 22;
const PAD = 16;

// layout places jobs in columns by level (longest path from a root) and
// orders each column by the mean row of its parents, which keeps edges
// short for the small graphs PipelineForge allows (<= 100 jobs).
export function layout(jobs: GraphJob[]): Layout {
  const byId = new Map(jobs.map((j) => [j.id, j]));
  const level = new Map<string, number>();
  const visit = (id: string, stack: Set<string>): number => {
    const known = level.get(id);
    if (known !== undefined) return known;
    if (stack.has(id)) throw new Error(`cycle at ${id}`);
    stack.add(id);
    const j = byId.get(id);
    const l = j && j.needs.length ? Math.max(...j.needs.filter((n) => byId.has(n)).map((n) => visit(n, stack) + 1), 0) : 0;
    stack.delete(id);
    level.set(id, l);
    return l;
  };
  jobs.forEach((j) => visit(j.id, new Set()));
  const cols: string[][] = [];
  for (const j of jobs) {
    const l = level.get(j.id)!;
    (cols[l] ??= []).push(j.id);
  }
  const row = new Map<string, number>();
  cols.forEach((col, ci) => {
    if (ci > 0) {
      const score = (id: string) => {
        const ps = byId.get(id)!.needs.map((n) => row.get(n) ?? 0);
        return ps.length ? ps.reduce((a, b) => a + b, 0) / ps.length : 0;
      };
      col.sort((a, b) => score(a) - score(b) || a.localeCompare(b));
    }
    col.forEach((id, i) => row.set(id, i));
  });
  const tallest = Math.max(1, ...cols.map((c) => c.length));
  const height = PAD * 2 + tallest * NODE_H + (tallest - 1) * GAP_Y;
  const nodes: Node[] = [];
  cols.forEach((col, ci) => {
    const colH = col.length * NODE_H + (col.length - 1) * GAP_Y;
    const top = (height - colH) / 2;
    col.forEach((id, i) => nodes.push({ id, level: ci, x: PAD + ci * (NODE_W + GAP_X), y: top + i * (NODE_H + GAP_Y) }));
  });
  const at = new Map(nodes.map((n) => [n.id, n]));
  const edges: Edge[] = [];
  for (const j of jobs) {
    for (const n of j.needs) {
      const a = at.get(n);
      const b = at.get(j.id);
      if (!a || !b) continue;
      const x1 = a.x + NODE_W;
      const y1 = a.y + NODE_H / 2;
      const x2 = b.x;
      const y2 = b.y + NODE_H / 2;
      const mx = (x1 + x2) / 2;
      edges.push({ from: n, to: j.id, path: `M${x1},${y1} C${mx},${y1} ${mx},${y2} ${x2},${y2}` });
    }
  }
  const width = PAD * 2 + cols.length * NODE_W + Math.max(0, cols.length - 1) * GAP_X;
  return { nodes, edges, width, height };
}
