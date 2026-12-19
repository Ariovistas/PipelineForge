# Pipeline language (version 1)

A repository describes its pipeline in `.pipelineforge/pipeline.yml`. The
file is a strict YAML subset: block maps and lists, flow lists and maps,
plain and quoted scalars. Anchors, aliases, tags, merge keys and multiple
documents are refused rather than guessed at.

```yaml
version: 1
name: web-app
jobs:
  lint:
    image: registry.local/pf/toolchain@sha256:<64 hex>
    argv: ["sh", "scripts/lint.sh"]
  unit:
    needs: [lint]
    image: registry.local/pf/toolchain@sha256:<64 hex>
    argv: ["sh", "scripts/test.sh"]
    outputs: [{name: junit, path: out/junit.xml}]
  bundle:
    needs: [lint]
    image: registry.local/pf/toolchain@sha256:<64 hex>
    argv: ["sh", "scripts/bundle.sh"]
    cache: true
    outputs: [{name: bundle, path: out/bundle.txt}]
  package:
    needs: [unit, bundle]
    image: registry.local/pf/toolchain@sha256:<64 hex>
    argv: ["sh", "scripts/package.sh"]
    resources: medium
    timeout_seconds: 120
    outputs: [{name: site, path: out/index.html}]
```

## Fields

| Field | Required | Rules |
|---|---|---|
| `version` | yes | Must be `1` |
| `name` | no | Lowercase slug, up to 40 characters |
| `jobs` | yes | Map of job id to job. 1 to 100 jobs, at most 500 edges |
| `jobs.<id>` | | Id is a lowercase slug |
| `image` | yes | `registry/path@sha256:<64 hex>`. Tags such as `:latest` are refused |
| `argv` | yes | List of 1 to 64 strings, each up to 4096 bytes. No `${...}`, `$(...)` or `{{...}}` |
| `needs` | no | Up to 32 job ids. Unknown ids, self-dependencies and cycles are errors (a cycle comes with a witness path) |
| `outputs` | no | Up to 10 `{name, path}` entries. Paths are clean relative paths under `out/` |
| `timeout_seconds` | no | 1 to 1800, default 300 |
| `resources` | no | `small` (1 CPU, 1 GiB, default), `medium` (2 CPU, 2 GiB) or `large` (4 CPU, 4 GiB) |
| `cache` | no | `true` only for jobs that declare outputs and do not produce a `junit` report |

Anything else (`privileged`, `env`, `secrets`, `volumes`, `shell`, `run`, ...)
is an `unknown_field` or `unsupported_option` error. The runner executes
`argv` directly; there is no implicit shell.

## Special outputs

- An output named **`junit`** is parsed as JUnit XML after the job. Failures
  or errors fail the job; the totals are shown in the UI and recorded in
  evidence. The release gate requires at least one test.
- An output named **`site`** is what previews and staging serve. The staging
  smoke check looks for `<meta name="pf-health" content="ok">`.

## Error codes

Validation returns every problem at once, each with a path, a code and a
message. The CLI exits `2`; the API answers `422 {"valid": false, "issues": [...]}`.

`unsupported_version`, `unknown_field`, `unsupported_option`, `required`,
`type`, `invalid_job_id`, `invalid_name`, `invalid_image`, `unpinned_image`,
`invalid_arg`, `interpolation`, `unsafe_path`, `duplicate`,
`missing_dependency`, `self_dependency`, `cycle`, `invalid_resources`,
`cache_not_allowed`, `quota`, `no_jobs`.

## Determinism

The compiler sorts jobs, needs and outputs and hashes the canonical JSON
form together with the compiler version (`pipelineforge-compiler/0.2.0`).
Reordering jobs in the file does not change the graph hash; changing any
semantic field does. Try it in the web UI's **Pipeline editor** or with
`pfctl pipeline validate FILE`.
