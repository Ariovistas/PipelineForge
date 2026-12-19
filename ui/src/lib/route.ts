export type Route =
  | { page: "overview" }
  | { page: "runs"; repo?: string }
  | { page: "run"; id: string; attempt?: string }
  | { page: "editor" }
  | { page: "previews" }
  | { page: "releases" }
  | { page: "admin" }
  | { page: "audit" };

const ID = /^[a-z]+_[0-9a-z]{1,24}$/;

// parse reads routes like #/runs, #/runs/run_000012 and
// #/runs/run_000012/att_000014. Anything unknown goes to the overview.
export function parse(hash: string): Route {
  const parts = hash.replace(/^#\/?/, "").split("?")[0].split("/").filter(Boolean);
  switch (parts[0]) {
    case undefined:
    case "":
      return { page: "overview" };
    case "runs":
      if (parts[1] && ID.test(parts[1])) {
        return parts[2] && ID.test(parts[2]) ? { page: "run", id: parts[1], attempt: parts[2] } : { page: "run", id: parts[1] };
      }
      return { page: "runs" };
    case "editor":
    case "previews":
    case "releases":
    case "admin":
    case "audit":
      return { page: parts[0] };
    default:
      return { page: "overview" };
  }
}

export function href(r: Route): string {
  switch (r.page) {
    case "overview":
      return "#/";
    case "run":
      return r.attempt ? `#/runs/${r.id}/${r.attempt}` : `#/runs/${r.id}`;
    default:
      return `#/${r.page}`;
  }
}
