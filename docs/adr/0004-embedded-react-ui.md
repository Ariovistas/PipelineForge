# ADR 0004: a React workspace embedded in the binary

**Status:** accepted

**Context.** The first version had one vanilla JS page. Operators need a run
graph, live logs, previews, releases and administration in one place.

**Decision.** Build the UI with React 19, TypeScript and Vite in `ui/`, and
commit the built output in `internal/api/ui` so `go build` alone produces a
working binary (`go:embed`). CI rebuilds the UI and fails if the committed
build is out of date. The UI uses only the public `/v1` API.

**Consequences.** No Node.js needed to run PipelineForge, only to change
the UI. The token stays in `sessionStorage`, never in local storage or
cookies.
