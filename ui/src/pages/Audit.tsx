import { useMemo, useState } from "react";
import type { Event } from "../lib/types";
import { useApi } from "../lib/useApi";
import { Card, ErrorBox } from "../components/ui";

export function Audit() {
  const { data, error } = useApi<{ events: Event[] }>("/v1/events?limit=500", 4000);
  const [q, setQ] = useState("");
  const events = useMemo(() => [...(data?.events ?? [])].reverse().filter((e) => !q || `${e.type} ${e.actor} ${e.entity} ${e.detail ?? ""}`.includes(q)), [data, q]);
  return (
    <div className="page">
      <ErrorBox error={error} />
      <Card title="Audit log" actions={<input placeholder="Filter (type, actor, entity)" value={q} onChange={(e) => setQ(e.target.value)} />}>
        <table className="table compact">
          <thead>
            <tr>
              <th className="num">#</th>
              <th>Time</th>
              <th>Actor</th>
              <th>Event</th>
              <th>Entity</th>
              <th>Detail</th>
            </tr>
          </thead>
          <tbody>
            {events.slice(0, 300).map((e) => (
              <tr key={e.seq} className={/denied|failed|quarantined|rejected/.test(e.type) ? "warnrow" : ""}>
                <td className="num muted">{e.seq}</td>
                <td className="mono small">{new Date(e.at).toLocaleTimeString()}</td>
                <td>{e.actor}</td>
                <td className="mono small">{e.type}</td>
                <td className="mono small">{e.entity}</td>
                <td className="small">{e.detail}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Card>
    </div>
  );
}
