import { useEffect, useState } from "react";
import { forgetToken, takeTokenFromHash, token } from "./lib/api";
import { href, parse, type Route } from "./lib/route";
import type { Me } from "./lib/types";
import { useApi } from "./lib/useApi";
import { Admin } from "./pages/Admin";
import { Audit } from "./pages/Audit";
import { Editor } from "./pages/Editor";
import { Overview } from "./pages/Overview";
import { Previews } from "./pages/Previews";
import { Releases } from "./pages/Releases";
import { RunDetail } from "./pages/RunDetail";
import { Runs } from "./pages/Runs";

const NAV: { page: Route["page"]; label: string }[] = [
  { page: "overview", label: "Overview" },
  { page: "runs", label: "Runs" },
  { page: "editor", label: "Pipeline editor" },
  { page: "previews", label: "Previews" },
  { page: "releases", label: "Releases" },
  { page: "admin", label: "Administration" },
  { page: "audit", label: "Audit log" },
];

function useRoute(): Route {
  const [r, setR] = useState(() => parse(location.hash));
  useEffect(() => {
    const on = () => setR(parse(location.hash));
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  return r;
}

export function App() {
  const [ready] = useState(() => {
    if (takeTokenFromHash(location, sessionStorage)) history.replaceState(null, "", location.pathname + "#/");
    return true;
  });
  const route = useRoute();
  const me = useApi<Me>(ready && token() ? "/v1/me" : null);
  if (!token() || (me.error && (me.error as { status?: number }).status === 401)) return <SignIn />;
  const active = route.page === "run" ? "runs" : route.page;
  return (
    <div className="shell">
      <aside className="side">
        <div className="brand">
          <svg viewBox="0 0 32 32" width="28" height="28" aria-hidden>
            <rect width="32" height="32" rx="7" fill="#13294b" />
            <circle cx="9" cy="10" r="3" fill="#7cc4ff" />
            <circle cx="9" cy="22" r="3" fill="#7cc4ff" />
            <circle cx="23" cy="16" r="3.4" fill="#ffd166" />
            <path d="M11.6 11.3 20.2 15M11.6 20.7 20.2 17" stroke="#cfe3ff" strokeWidth="2" strokeLinecap="round" />
          </svg>
          <div>
            <b>PipelineForge</b>
            <div className="muted small">operator workspace</div>
          </div>
        </div>
        <nav>
          {NAV.map((n) => (
            <a key={n.page} href={href({ page: n.page } as Route)} className={active === n.page ? "on" : ""}>
              {n.label}
            </a>
          ))}
        </nav>
        <div className="who">
          {me.data && (
            <>
              <div>{me.data.principal.name}</div>
              <div className="muted small">
                {me.data.principal.role} · {me.data.principal.via}
              </div>
            </>
          )}
          <button
            className="small"
            onClick={() => {
              forgetToken();
              location.hash = "#/";
              location.reload();
            }}
          >
            Sign out
          </button>
        </div>
      </aside>
      <main className="main">
        {route.page === "overview" && <Overview />}
        {route.page === "runs" && <Runs me={me.data} />}
        {route.page === "run" && <RunDetail key={route.id} id={route.id} attempt={route.attempt} me={me.data} />}
        {route.page === "editor" && <Editor />}
        {route.page === "previews" && <Previews me={me.data} />}
        {route.page === "releases" && <Releases me={me.data} />}
        {route.page === "admin" && <Admin me={me.data} />}
        {route.page === "audit" && <Audit />}
      </main>
    </div>
  );
}

function SignIn() {
  return (
    <div className="signin">
      <div className="card">
        <h1>PipelineForge</h1>
        <p>This workspace needs a token. Open the link that pfctl serve printed:</p>
        <pre className="code-inline">http://127.0.0.1:8059/#token=…</pre>
        <p className="muted small">
          Or ask an admin for a personal token (pfctl user token NAME) and open this page with #token=YOUR_TOKEN. The token stays in this browser tab only.
        </p>
      </div>
    </div>
  );
}
