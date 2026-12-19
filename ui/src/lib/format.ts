export function short(digest: string | undefined, n = 12): string {
  if (!digest) return "";
  const i = digest.indexOf(":");
  return i >= 0 ? digest.slice(i + 1, i + 1 + n) : digest.slice(0, n);
}

export function ago(iso: string | undefined, now: number = Date.now()): string {
  if (!iso) return "";
  const s = Math.round((now - Date.parse(iso)) / 1000);
  if (Number.isNaN(s)) return "";
  if (s < 0) return "just now";
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

export function duration(sec: number): string {
  if (!sec || sec < 0) return "–";
  if (sec < 1) return `${Math.round(sec * 1000)} ms`;
  if (sec < 60) return `${sec.toFixed(1)} s`;
  const m = Math.floor(sec / 60);
  return `${m}m ${Math.round(sec - m * 60)}s`;
}

export function bytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / 1024 / 1024).toFixed(1)} MiB`;
}

export type Tone = "ok" | "bad" | "warn" | "busy" | "idle";

export function tone(state: string | undefined): Tone {
  switch ((state ?? "").toUpperCase()) {
    case "SUCCEEDED":
    case "DEPLOYED":
    case "HEALTHY":
    case "ACCEPTED":
    case "ACTIVE":
    case "READY":
    case "APPROVED":
    case "OPEN":
      return "ok";
    case "FAILED":
    case "QUARANTINED":
    case "DENIED":
    case "UNHEALTHY":
    case "INFRA_FAILED":
      return "bad";
    case "CANCELED":
    case "STALE":
    case "SKIPPED":
    case "ROLLED_BACK":
    case "SUPERSEDED":
    case "EXPIRED":
      return "warn";
    case "RUNNING":
    case "LEASED":
    case "QUEUED":
    case "PROPOSED":
    case "RETRY_WAIT":
    case "PENDING":
      return "busy";
    default:
      return "idle";
  }
}

// can reports whether the signed-in principal may take an action.
export function can(allowed: string[] | undefined, action: string): boolean {
  return !!allowed && allowed.includes(action);
}

// trigger turns a trigger key into words: "pr:21:<sha>" -> "PR #21 @ 8f839f84".
export function trigger(key: string | undefined): string {
  if (!key) return "";
  const pr = /^pr:(\d+):([0-9a-f]{7,40})$/.exec(key);
  if (pr) return `PR #${pr[1]} @ ${pr[2].slice(0, 8)}`;
  const push = /^push:([0-9a-f]{7,40})$/.exec(key);
  if (push) return `push @ ${push[1].slice(0, 8)}`;
  if (key.startsWith("rerun:")) return `rerun of ${key.slice(6)}`;
  if (key.startsWith("manual:run_")) return "manual";
  if (key.startsWith("manual:")) return `manual (${key.slice(7)})`;
  return key;
}
