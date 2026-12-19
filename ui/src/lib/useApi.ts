import { useCallback, useEffect, useState } from "react";
import { api } from "./api";

// useApi loads a path and reloads it every `every` ms while the tab is
// visible. `reload` refetches at once (after an action).
export function useApi<T>(path: string | null, every = 0) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [tick, setTick] = useState(0);
  const reload = useCallback(() => setTick((t) => t + 1), []);
  useEffect(() => {
    if (!path) return;
    let live = true;
    api<T>(path)
      .then((d) => {
        if (live) {
          setData(d);
          setError(null);
        }
      })
      .catch((e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [path, tick]);
  useEffect(() => {
    if (!every) return;
    const id = setInterval(() => {
      if (document.visibilityState === "visible") reload();
    }, every);
    return () => clearInterval(id);
  }, [every, reload]);
  return { data, error, reload };
}
