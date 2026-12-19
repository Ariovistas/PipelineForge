# Kubernetes manifests (included, not applied)

These manifests show how PipelineForge would run on a cluster. They were
written and checked for shape only; nobody has applied them to a real cluster
as part of this project. Everything in the project runs locally without them.

| File | What it is |
|---|---|
| `namespace.yaml` | `pipelineforge` namespace with the restricted Pod Security level |
| `secret.example.yaml` | Placeholder admin token. Replace the value before use; it is deliberately not a usable token |
| `pvc.yaml` | 5 GiB volume for state, artifacts, logs and cache |
| `deployment.yaml` | One replica (the JSON store is single-writer), non-root, read-only root filesystem, probes on `/healthz` and `/readyz` |
| `service.yaml` | ClusterIP service on port 8059 |
| `networkpolicy.yaml` | Ingress only from pods labelled `pipelineforge-client: "true"`; egress to DNS and HTTPS for git fetches |

Apply in order, after editing `secret.example.yaml`:

```sh
kubectl apply -f namespace.yaml
kubectl apply -f secret.example.yaml   # after replacing the placeholder
kubectl apply -f pvc.yaml -f deployment.yaml -f service.yaml -f networkpolicy.yaml
kubectl -n pipelineforge port-forward svc/pipelineforge 8059:8059
```

Why one replica: the store is a single JSON file with atomic renames and
fenced leases, which is right for a laptop or a small team but is not a
shared database. Moving to Postgres is listed under "Not yet" in the README.
