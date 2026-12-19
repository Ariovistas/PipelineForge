# Example webhook deliveries

GitHub-shaped bodies for the four events PipelineForge acts on. `@HEAD@` is a
placeholder for a commit SHA in the registered repository; the walkthrough
script fills it in from the demo repository.

| File | Event header | What PipelineForge does |
|---|---|---|
| `pr-opened.json` | `pull_request` | Records PR #42, queues a run for its head and opens a preview when it passes |
| `pr-synchronize.json` | `pull_request` | Newer sequence for the same PR: supersedes the older run |
| `pr-closed.json` | `pull_request` | Marks the PR closed and tears the preview down |
| `push-main.json` | `push` | A push to `refs/heads/main` queues a run |

Run them end to end against a throwaway demo (no network, no Git host):

```sh
scripts/webhook-walkthrough.sh
```

`pfctl webhook send FILE --event E --delivery ID` signs the body with the
local webhook secret (HMAC-SHA256, same header format as GitHub) and feeds it
through the same code path as `POST /v1/webhooks`. Add `--tamper` to change one
byte after signing and watch the delivery get quarantined.

## Pointing a real Git host at it (included, not applied)

This project was only exercised with local, signed test deliveries. To try a
real GitHub repository you would:

1. Expose `POST /v1/webhooks` through a tunnel or reverse proxy you control.
   The server binds loopback by default; keep it that way and proxy to it.
2. In the repository's **Settings > Webhooks**, set the payload URL to that
   address, content type `application/json`, and the secret printed by
   `pfctl webhook secret`.
3. Pick the **Pull requests** and **Pushes** events.

GitHub's headers (`X-GitHub-Event`, `X-GitHub-Delivery`,
`X-Hub-Signature-256`) and PipelineForge's own `X-PF-*` headers are both
accepted. Deliveries without a valid signature are quarantined and never
start work.
