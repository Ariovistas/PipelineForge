import type { Problem } from "./types";

// The bearer token comes from the link `pfctl serve` prints
// (http://127.0.0.1:8059/#token=...). It is kept in sessionStorage for this
// tab only and is never written into the page or a URL other than the
// EventSource log stream, which cannot send headers.
const KEY = "pf.token";

export function takeTokenFromHash(loc: { hash: string }, store: Pick<Storage, "setItem">): string | null {
  const m = /(?:^#|&)token=([A-Za-z0-9_\-.]{16,200})/.exec(loc.hash);
  if (!m) return null;
  store.setItem(KEY, m[1]);
  return m[1];
}

export function token(): string {
  return sessionStorage.getItem(KEY) ?? "";
}

export function forgetToken(): void {
  sessionStorage.removeItem(KEY);
}

export class ApiError extends Error {
  status: number;
  problem: Problem;
  data: unknown;
  constructor(p: Problem, data?: unknown) {
    super(p.detail || p.title);
    this.status = p.status;
    this.problem = p;
    this.data = data;
  }
}

export async function api<T>(path: string, init: RequestInit & { json?: unknown } = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set("Authorization", `Bearer ${token()}`);
  let body = init.body;
  if (init.json !== undefined) {
    headers.set("Content-Type", "application/json");
    body = JSON.stringify(init.json);
  }
  const res = await fetch(path, { ...init, headers, body });
  const text = await res.text();
  const data = text ? safeJSON(text) : null;
  if (!res.ok) {
    const p = (data && typeof data === "object" ? data : {}) as Partial<Problem>;
    throw new ApiError({ title: p.title ?? res.statusText, status: res.status, detail: p.detail ?? text.slice(0, 300), code: p.code, correlation_id: p.correlation_id }, data);
  }
  return (data ?? text) as T;
}

function safeJSON(t: string): unknown {
  try {
    return JSON.parse(t);
  } catch {
    return t;
  }
}

export function streamURL(attempt: string): string {
  return `/v1/attempts/${encodeURIComponent(attempt)}/log-stream?token=${encodeURIComponent(token())}`;
}
