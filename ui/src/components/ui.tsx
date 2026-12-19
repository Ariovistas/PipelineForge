import type { ReactNode } from "react";
import { tone } from "../lib/format";

export function Pill({ state, label }: { state: string | undefined; label?: string }) {
  return <span className={`pill ${tone(state)}`}>{label ?? (state ?? "").toLowerCase().replace(/_/g, " ")}</span>;
}

export function Card({ title, actions, children, className }: { title?: ReactNode; actions?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={`card ${className ?? ""}`}>
      {(title || actions) && (
        <header className="card-head">
          <h2>{title}</h2>
          {actions && <div className="actions">{actions}</div>}
        </header>
      )}
      {children}
    </section>
  );
}

export function Stat({ label, value, hint, tone: t }: { label: string; value: ReactNode; hint?: ReactNode; tone?: string }) {
  return (
    <div className={`stat ${t ?? ""}`}>
      <div className="stat-label">{label}</div>
      <div className="stat-value">{value}</div>
      {hint && <div className="stat-hint">{hint}</div>}
    </div>
  );
}

export function Meter({ used, total, label }: { used: number; total: number; label: string }) {
  const pct = total > 0 ? Math.min(100, Math.round((used / total) * 100)) : 0;
  return (
    <div className="meter" title={`${label}: ${used} of ${total}`}>
      <div className="meter-row">
        <span>{label}</span>
        <span className="mono">
          {used} / {total}
        </span>
      </div>
      <div className="meter-bar">
        <div style={{ width: `${pct}%` }} />
      </div>
    </div>
  );
}

export function Digest({ value, n = 12 }: { value?: string; n?: number }) {
  if (!value) return <span className="muted">–</span>;
  const i = value.indexOf(":");
  const shown = i >= 0 ? value.slice(i + 1, i + 1 + n) : value.slice(0, n);
  return (
    <code className="digest" title={value}>
      {shown}
    </code>
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <p className="empty">{children}</p>;
}

export function ErrorBox({ error }: { error: unknown }) {
  if (!error) return null;
  const msg = error instanceof Error ? error.message : String(error);
  return (
    <div className="error" role="alert">
      {msg}
    </div>
  );
}
