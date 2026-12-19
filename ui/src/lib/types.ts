// Shapes returned by the PipelineForge v1 API. Only the fields the
// workspace reads are listed.

export type RunState = "QUEUED" | "RUNNING" | "SUCCEEDED" | "FAILED" | "CANCELED" | string;

export interface RunRow {
  ID: string;
  Repo: string;
  State: RunState;
  GraphHash: string;
  Trigger: string;
  RerunOf: string;
  Commit: string;
  CreatedAt: string;
  Jobs: number;
  Done: number;
  Cached: number;
  Tests: number;
  Failures: number;
  Seconds: number;
}

export interface Repo {
  id: string;
  name: string;
  path: string;
  status: string;
  trusted_by?: string;
  created_at: string;
}

export interface GraphJob {
  id: string;
  image: string;
  argv: string[];
  needs: string[];
  outputs: { name: string; path: string; junit?: boolean }[];
  timeout_seconds: number;
  resources: string;
  cache?: boolean;
  level: number;
  spec_hash: string;
}

export interface Graph {
  compiler: string;
  version: number;
  name: string;
  graph_hash?: string;
  order: string[];
  jobs: GraphJob[];
}

export interface Task {
  key: string;
  run_id: string;
  node: string;
  state: string;
  epoch: number;
  retries: number;
  needs: string[];
  outputs?: Record<string, string>;
  resources?: string;
  cached?: boolean;
  reason?: string;
  tests?: { suites: number; tests: number; failures: number; errors: number; skipped: number; time_ms: number };
  updated_at: string;
}

export interface Attempt {
  id: string;
  task_key: string;
  node: string;
  epoch: number;
  runner_id: string;
  claimed_at: string;
  started_at?: string;
  finished_at?: string;
  outcome?: string;
  exit_code?: number;
  detail?: string;
  cached?: boolean;
  redactions?: number;
}

export interface Event {
  seq: number;
  at: string;
  actor: string;
  type: string;
  entity: string;
  detail?: string;
}

export interface Artifact {
  digest: string;
  size: number;
  media_type: string;
  verified_at?: string;
}

export interface Snapshot {
  id: string;
  commit: string;
  tree: string;
  source_digest: string;
  pipeline_digest: string;
  files: number;
  bytes: number;
}

export interface RunDetail {
  run: { id: string; state: RunState; version: number; trigger_key: string; graph_hash: string; sbom_digest?: string; submitted_by?: string; source?: string; pr?: number; created_at: string; finished_at?: string };
  repo: string;
  graph: Graph;
  tasks: Task[];
  attempts: Attempt[];
  events: Event[];
  artifacts: Record<string, Artifact>;
  snapshot: Snapshot;
  summary: RunRow;
}

export interface PreviewGeneration {
  generation: number;
  digest: string;
  run_id: string;
  namespace: string;
  state: string;
  created_at: string;
  retired_at?: string;
}

export interface Preview {
  key: string;
  repo_id: string;
  pr: number;
  desired: string;
  state: string;
  generation: number;
  expires_at: string;
  generations: PreviewGeneration[];
  updated_at: string;
}

export interface Release {
  id: string;
  run_id: string;
  repo_id: string;
  artifact: string;
  digest: string;
  candidate_hash: string;
  proposed_by: string;
  state: string;
  approval?: { reviewer: string; candidate_hash: string; at: string; expires_at: string };
  gate?: string[];
  fail_reason?: string;
  staging_generation?: number;
  created_at: string;
}

export interface StagingChange {
  generation: number;
  digest: string;
  release_id: string;
  kind: string;
  actor: string;
  detail?: string;
  at: string;
}

export interface Staging {
  generation: number;
  digest?: string;
  release_id?: string;
  previous_digest?: string;
  previous_release_id?: string;
  health?: string;
  history?: StagingChange[];
  updated_at?: string;
}

export interface PullRequest {
  key: string;
  repo_id: string;
  pr: number;
  state: string;
  head: string;
  sequence: number;
  run_id?: string;
  status: string;
  updated_at: string;
}

export interface Delivery {
  id: string;
  digest: string;
  event: string;
  action: string;
  repo_id: string;
  pr: number;
  sequence: number;
  state: string;
  reason?: string;
  count: number;
  at: string;
}

export interface Queue {
  ready: number;
  active: number;
  slots: number;
  oldest_ready_seconds: number;
  reserved_cpu: number;
  cpu_budget: number;
  reserved_mem_mib: number;
  mem_budget_mib: number;
}

export interface Overview {
  generated_at: string;
  repos: Repo[];
  repo_names: Record<string, string>;
  runs: RunRow[];
  queue: Queue;
  previews: Preview[];
  releases: Release[];
  pull_requests: PullRequest[];
  staging: Staging;
  counters: Record<string, number>;
  cache: { entries: number; partitions: Record<string, number> };
}

export interface Me {
  principal: { name: string; role: string; via: string; repos?: string[] };
  allowed: string[];
}

export interface User {
  name: string;
  role: string;
  repos?: string[];
  token_id?: string;
  disabled: boolean;
  created_at: string;
}

export interface LogRecord {
  seq: number;
  t: string;
  text: string;
  mark?: string;
}

export interface Issue {
  code: string;
  message: string;
  path: string;
}

export interface Problem {
  type?: string;
  title: string;
  status: number;
  detail?: string;
  code?: string;
  correlation_id?: string;
}
