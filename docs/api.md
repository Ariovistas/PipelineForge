# HTTP API

`pfctl serve` (or `pfd`) listens on `127.0.0.1:8059` by default. Binding a
non-loopback address needs `--allow-remote`. Every `/v1` route except the
webhook needs `Authorization: Bearer <token>`. Errors are
`application/problem+json` (RFC 9457) with `type`, `title`, `status`,
`code`, `detail` and a `correlation_id`.

| Status | Meaning | CLI exit |
|---|---|---|
| 400 / 404 / 422 | invalid input, not found, pipeline invalid | 2 |
| 401 | missing, unknown or disabled token | 3 |
| 403 | role or repository grant does not allow it | 3 |
| 409 | conflict (stale version, wrong candidate hash) | 3 |
| 429 | quota or capacity | 3 |
| 503 | dependency unavailable | 4 |

## Tokens

- **Bootstrap:** without `--token-file`, the server prints a one-time
  `pfb_...` admin token in its `Open:` link. With `--token-file`, the file's
  contents (24+ characters) are the admin token.
- **Users:** `POST /v1/admin/users/{name}/token` returns a `pft_...` token
  once. Only its SHA-256 hash is stored.
- The web UI takes the token from `#token=` once, keeps it in
  `sessionStorage` and removes it from the address bar.
- `?token=` is accepted only on `GET .../log-stream`, because browsers
  cannot set headers on `EventSource`.

## Roles

| Action | admin | maintainer | reviewer | operator | viewer |
|---|:-:|:-:|:-:|:-:|:-:|
| view | yes | yes | yes | yes | yes |
| run.submit | yes | yes | | | |
| run.cancel | yes | yes | | yes | |
| preview.manage | yes | yes | | | |
| release.propose | yes | yes | | | |
| release.approve | yes | | yes | | |
| release.deploy | yes | | | yes | |
| repo.manage, user.manage | yes | | | | |
| admin.operate | yes | | | yes | |

Maintainers can be limited to named repositories (`repos` on the user).

## Routes

| Method and path | Role | Notes |
|---|---|---|
| `GET /healthz`, `GET /readyz` | none | Liveness, and readiness (store readable, workspace writable) |
| `POST /v1/webhooks` | none | HMAC-SHA256 over the raw body; GitHub or `X-PF-*` headers |
| `GET /metrics` | view | Prometheus text format |
| `GET /v1/me` | view | `{principal: {name, role, via}, allowed: [...]}` |
| `GET /v1/overview` | view | Counts, capacity, staging, recent runs |
| `GET /v1/repos` | view | |
| `GET /v1/runs` / `POST /v1/runs` | view / run.submit | `POST {repo, rev?, trigger?}` returns 201 |
| `GET /v1/runs/{id}` | view | Run, graph, tasks, attempts, events, artifacts, snapshot, summary |
| `POST /v1/runs/{id}/cancel` | run.cancel | `{expected_version, reason}`; 409 if the run moved on |
| `POST /v1/runs/{id}/rerun` | run.submit | Same revision and stored graph |
| `GET /v1/runs/{id}/sbom` | view | SPDX 2.3 JSON; `?summary=1` for counts |
| `GET /v1/evidence/{id}` | view | Signed evidence; `?download=1` sets a filename |
| `GET /v1/attempts/{id}/logs` | view | Redacted text |
| `GET /v1/attempts/{id}/log-records` | view | JSON records, `?after=SEQ&limit=N` |
| `GET /v1/attempts/{id}/log-stream` | view | SSE: `record`, `gap`, `end`; resumes with `Last-Event-ID` |
| `POST /v1/pipelines/validate` | view | Body is YAML; 200 with graph or 422 with issues |
| `GET /v1/previews`, `POST /v1/previews/{repo}/{pr}/close` | view / preview.manage | |
| `GET /v1/pull-requests`, `GET /v1/deliveries` | view | Reconciler state and webhook deliveries |
| `GET /v1/releases` / `POST /v1/releases` | view / release.propose | `{run_id, artifact}` |
| `POST /v1/releases/{id}/approve` | release.approve | `{candidate_hash}`; never by the proposer |
| `POST /v1/releases/{id}/deploy` | release.deploy | Runs the staging smoke check |
| `GET /v1/staging`, `POST /v1/staging/rollback` | view / release.deploy | |
| `GET /v1/events` | view | Audit log, `?after=N&limit=N` |
| `GET /v1/admin/roles` | view | Role matrix |
| `GET/POST /v1/admin/users` | user.manage | `{name, role, repos}` |
| `POST /v1/admin/users/{name}/token` / `.../disable` | user.manage | |
| `GET /v1/admin/cache`, `GET /v1/admin/gc-plan` | admin.operate | |
| `GET /previews/{repo}/{pr}/`, `GET /staging/` | none | The served sites |

## Example

```sh
TOKEN=...   # from the Open: link or a user token
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8059/v1/runs | jq '.runs[0]'
curl -s -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"repo":"fixture-site"}' http://127.0.0.1:8059/v1/runs
curl -N "http://127.0.0.1:8059/v1/attempts/att_000301/log-stream?token=$TOKEN"
```
