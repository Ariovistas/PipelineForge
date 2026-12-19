# Operations runbook

All commands take `--data DIR` (default `$PF_DATA`, then `~/.pipelineforge`).
Add `--json` for machine-readable output. Nothing here talks to the network.

## Start and stop

```sh
pfctl serve --worker                    # API, web UI, worker and reconcilers on 127.0.0.1:8059
pfctl serve --worker --token-file F     # fixed admin token (24+ characters, file mode 0600)
pfctl healthcheck                       # exit 0 when /healthz answers
```

`Ctrl+C` stops the server; running attempts lose their lease and the reaper
retries them on the next start. For containers see the README's Docker
section. The container binds `0.0.0.0` inside, so publish it on the host's
loopback only.

## People and tokens

```sh
pfctl user add ana --role maintainer --repo fixture-site
pfctl user token ana          # prints a pft_ token once; only its hash is kept
pfctl user disable ana        # old tokens stop working at once (401)
pfctl user list               # never prints tokens, only an id prefix
```

Rotate a token by issuing a new one; the old hash is replaced.

## Webhooks

```sh
pfctl webhook secret          # shared secret for the Git host (keys/webhook.secret)
pfctl webhook list            # ACCEPTED / STALE / QUARANTINED with reasons
pfctl prs                     # desired PR state the reconciler works toward
pfctl reconcile               # one reconcile pass (the server runs it continuously)
```

A quarantined delivery started nothing. Look at its reason: a signature
mismatch usually means the secret differs between the Git host and
`keys/webhook.secret`, or a proxy changed the body.

To rotate the secret, stop the server, replace `keys/webhook.secret` with a
new random value (32+ bytes), update the Git host, and start again.

## Backups

```sh
pfctl admin backup --out pf-backup.tar.gz
pfctl admin verify pf-backup.tar.gz           # exit 5 if anything is missing or damaged
pfctl admin restore pf-backup.tar.gz --to /srv/pf-restored
pfctl --data /srv/pf-restored run list
```

A backup holds `db/`, every referenced artifact, `keys/`, the cache, logs,
snapshots and staging. It contains the evidence signing key and the webhook
secret, so store it like a secret. `restore` refuses a non-empty target.
Verify every backup before you rely on it.

## Garbage collection

```sh
pfctl admin gc                    # dry run: what would be kept and deleted
pfctl admin gc --apply --grace 1h # delete unreferenced blobs older than the grace period
```

Task outputs, SBOMs, releases, staging, previews and cache entries keep
their blobs. Take a verified backup before the first `--apply`.

## Monitoring

`GET /metrics` (any signed-in role) serves Prometheus text. Useful series:

| Metric | Watch for |
|---|---|
| `pipelineforge_runs{state}` / `pipelineforge_tasks{state}` | queue growth, many `FAILED` |
| `pipelineforge_reserved_cpu` vs `pipelineforge_cpu_budget` | pool saturation |
| `pipelineforge_fencing_rejections_total` | runners losing leases (overloaded host, clock trouble) |
| `pipelineforge_cache_rejected_total` | tampered or damaged cache entries |
| `pipelineforge_webhook_quarantined_total` | wrong secret, or someone probing the endpoint |
| `pipelineforge_webhook_stale_total` | out-of-order deliveries (normal in small numbers) |
| `pipelineforge_staging_generation` | unexpected deploys or rollbacks |

`pfctl events` (or the **Audit log** screen) shows every state change with
actor and time.

## Incidents

| Symptom | First steps |
|---|---|
| A job is stuck `RUNNING` | Its lease expires (30s by default) and the reaper retries it. Check `pfctl run timeline RUN` for `attempt.lost` and `task.retry_wait` |
| Evidence will not verify (exit 5) | Treat the run as untrusted. `pfctl evidence verify` names what changed. Do not approve releases from it |
| Staging smoke check failed | The release is `FAILED` and staging kept its previous generation. Fix and propose again, or `pfctl release rollback --confirm` |
| Preview stuck `CLEANUP_BLOCKED` | The folder's owner record did not match, so nothing was deleted. Inspect `previews/` by hand |
| Disk filling | `pfctl admin gc`, then prune old snapshots and logs after a backup |
