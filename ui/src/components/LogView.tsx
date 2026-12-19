import { useEffect, useRef, useState } from "react";
import { streamURL } from "../lib/api";
import type { LogRecord } from "../lib/types";

// LogView follows an attempt's redacted log over Server-Sent Events. The
// browser resumes with Last-Event-ID after a dropped connection, so no
// record is shown twice and none is skipped.
export function LogView({ attempt }: { attempt: string }) {
  const [recs, setRecs] = useState<LogRecord[]>([]);
  const [status, setStatus] = useState("connecting");
  const box = useRef<HTMLPreElement>(null);
  useEffect(() => {
    setRecs([]);
    setStatus("connecting");
    const es = new EventSource(streamURL(attempt));
    const seen = new Set<number>();
    es.addEventListener("record", (ev) => {
      const r = JSON.parse((ev as MessageEvent).data) as LogRecord;
      if (seen.has(r.seq)) return;
      seen.add(r.seq);
      setRecs((xs) => [...xs, r]);
      setStatus("live");
    });
    es.addEventListener("gap", () => setRecs((xs) => [...xs, { seq: -1, t: "", text: "… older lines were not retained …", mark: "gap" }]));
    es.addEventListener("end", () => {
      setStatus("complete");
      es.close();
    });
    es.onerror = () => setStatus((s) => (s === "complete" ? s : "reconnecting"));
    return () => es.close();
  }, [attempt]);
  useEffect(() => {
    const el = box.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [recs]);
  return (
    <div className="logview">
      <div className="log-head">
        <span className="mono">{attempt}</span>
        <span className={`live ${status}`}>{status}</span>
      </div>
      <pre ref={box} className="log" aria-live="polite">
        {recs.length === 0 && <span className="muted">no output yet</span>}
        {recs.map((r, i) => (
          <div key={`${r.seq}-${i}`} className={`line ${r.mark ?? ""}`}>
            <span className="ln">{r.seq > 0 ? r.seq : ""}</span>
            <span>{r.mark === "end" ? "— end of log —" : r.mark === "truncated" ? "— log truncated at the size limit —" : r.text}</span>
          </div>
        ))}
      </pre>
    </div>
  );
}
