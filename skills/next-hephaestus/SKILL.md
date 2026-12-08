---
name: next-hephaestus
description: Use Next-Hephaestus via MCP to run jobs and distributed PyTorch training, manage interactive DevPods, submit Argo pipelines, inspect tenant usage, and diagnose logs.
---

# Next-Hephaestus Compute Platform Skill

When a user asks to run local code, experiments, or model training on the remote Kubernetes cluster, use the `heph` MCP tools rather than asking the user for a `kubeconfig`.

## MCP Transports

Run `heph login [url]` to sign in to a self-hosted server and `heph logout` to clear local credentials. Use `heph config get`, `heph config set KEY=VALUE`, and `heph config unset KEY` to manage `server`, `default_flavor`, and `default_image`. Install this skill with `heph skills install -a claude-code,codex,gemini` or let the CLI detect installed agents by omitting `-a`.

Use local stdio `heph mcp` for jobs that need Git checkout inspection or local patch extraction. Run `heph sync <devpod> [local_dir] [--watch [--delete]]` from the CLI to send local workspace changes.

Sync defaults to `/workspace` and accepts a subdirectory with `--dest`. It respects `.gitignore` and skips `.git`. Watch mode uploads new and modified files and preserves remote copies by default. Run `heph sync <devpod> [local_dir] --watch --delete` to remove previously uploaded paths when they are deleted locally. The DevPod image needs a shell, tar, and standard Linux file utilities.

The server exposes Streamable HTTP MCP at `/mcp` for compute, volumes, data, secret metadata, and billing. Add it to Claude Code with `claude mcp add --transport http next-hephaestus https://<server>/mcp`. The server advertises its OAuth issuer through protected resource metadata when configured. Send an OAuth Bearer JWT for `auth.mcp_audience` when configured, or `auth.audience` by default. Browser session cookies cannot authenticate MCP calls. Remote `submit_job` takes a `git` object with `repo_url`, `commit_sha`, and an optional `patch` prepared by the client.

## Standard Workflow

For a private repository, `heph run` looks up the checkout's normalized HTTPS
origin with the local Git helper. Use `--working-dir <checkout>` with
`heph workflow submit` to do the same. With stdio MCP, opt in using
`use_local_git_credential: true` and `working_dir` on `submit_job` or
`submit_workflow`. The MCP process needs the local Git helper environment.
Missing credentials fall back to the Hephaestus login token. Keep Git usernames
and secrets out of tool arguments. External private clones require operator
approval in both `git.allowed_hosts` and `git.credential_hosts` and HTTPS on port 443.

Hard rules for Git credentials, on every transport:

- Never ask a user for a plaintext token, and never put one in tool arguments,
  request bodies, or commands.
- Before submitting against an external private repository, call
  `list_git_credentials` (or run `heph git-credential list`). A host bound there
  clones without any token passing through you.
- When the host is unbound, guide the user to bind once: `heph secret set
  <name> username=... token=...` then `heph git-credential add <host> --secret
  <name>` (or the Git tab of the web console). Do not accept the token yourself.
- Workload main containers carry no Git credentials: `git pull`/`git push`
  against private repositories does not work inside a pod. Deliver code through
  the clone at submission or the DevPod create-time checkout, and outputs
  through artifacts or storage.

1. **Inspect Available Resources**:
   - Call `list_flavors` to inspect available CPU, HAMi vGPU, or exclusive GPU profiles.
   - Call `list_images` or run `heph images` to find allowed container images and their names.
   - Call `list_datasets` to inspect authorized read-only datasets (mounted at `/data/<dataset_name>`).
   - Call `get_quota` to check active queue usage and pending workloads.

2. **Submit Workloads**:
   - Ensure dependencies are declared (`pyproject.toml` for `uv` or `requirements.txt`).
   - Call `submit_job`:
     - In local stdio MCP, pass `include_dirty_diff: true` to iterate on uncommitted local edits. Keep diffs small and omit checkpoints and large data files.
     - For reproducible training runs, prefer a clean committed `HEAD`.
     - Use `replicas` (default 1) to request multiple pods for a distributed workload; there is no separate kind.
     - Prefer `uv run ...` so jobs reuse the persistent cluster dependency cache.

3. **Monitor & Diagnose**:
   - Call `get_job` to inspect whether a workload is queued/suspended by Kueue or running on Pods.
   - Call `get_job_metrics` with the job `name` to inspect CPU, memory, and GPU samples.
   - Call `get_job_training_metrics` with the job `uid` to read its TFEvent training curves (loss, accuracy) after it starts; follow a page's `next` cursor for more points.
   - Call `get_job_logs` to diagnose OOM, missing packages, or NCCL/gloo issues, then fix locally and resubmit.
   - Call `cancel_job` for obsolete runs to release queue quota promptly.

## Interactive DevPods

Use `create_devpod` with an image and a flavor supporting `devpod`. Declare ports such as 8888 for Jupyter and 6006 for TensorBoard. Use `list_devpods` and `get_devpod` to observe admission and state. Run `heph dev shell <name>` for a terminal and `heph dev port-forward <name> 8888:8888` to expose a declared HTTP or WebSocket service on loopback. For bounded non-interactive commands, call `exec_in_devpod` with an argument array. Use `/workspace` for persistent files.

A DevPod can clone a repository at create time: pass `git` (`repo_url`, `commit_sha`; patch is
not supported) on `create_devpod`, or run `heph dev create` from a checkout, which attaches the
origin and current commit (`--no-git` opts out). The checkout lands at `/workspace/devpods/<name>`
— the DevPod info's `git_path` — and restarts, resizes, and stop/start cycles reuse it when the
origin still matches and the requested commit is HEAD or an ancestor of it (your own commits
survive); anything else re-clones fresh.
Private hosts need a `list_git_credentials` binding or local credential, exactly like Jobs.

An idle-stopped DevPod resumes on the next shell, exec, or proxy request. Use `start_devpod` after `stop_devpod` to resume a manual stop. Billing holds block access and lifecycle actions that resume or resize a DevPod until the tenant balance recovers. Use `update_devpod` with `name` and `flavor` to change flavor and `delete_devpod` when the environment is no longer needed.

Use `heph dev get <name> [--show-metrics]` to inspect policy, stop reason, and optional CPU, memory, and GPU samples. Call `get_devpod_metrics` with the DevPod `name` to fetch the samples via MCP. Create a DevPod with `--on-idle off` to disable auto-stop. Use `heph dev update <name> --on-idle stop --idle-timeout-minutes 15` to enable it on an existing DevPod. In MCP, set `on_idle` on `create_devpod` or `update_devpod`. A `heph.yaml` launch profile can set `on_idle`, `idle_timeout_minutes`, and `max_runtime_minutes`.

Use `--on-idle delete`, or `on_idle: "delete"` in MCP, for disposable sandboxes: the DevPod is deleted once it stays idle, while `/workspace` is retained. Set `--max-runtime` (`max_runtime_minutes` in MCP) to stop a DevPod after that many running minutes even while it is busy. A DevPod stopped for `max_runtime` resumes only through `start_devpod` or `heph dev start`, which restarts its runtime clock. Leave the limit unset to use the platform default.

Use `--profile <name>` with `heph run` or `heph dev create` to apply a named entry under `profiles:` in `heph.yaml`. Use `--profile-file <path>` to select a different file. Explicit flags override profile values, and `--env` overrides matching keys.

Set `setup` to a shell script to run once when `heph dev create --profile <name>` creates a DevPod. It runs after the DevPod is ready and before any `heph sync`, so keep it independent of project files. Set `run` to the shell command submitted by `heph run --profile <name>`. Pass an explicit command after `--` to override `run`. Jobs run only `run`, so put dependency installation in `run` or the job image. Both fields run under `/bin/sh -c`.

To iterate without queueing a Job, run `heph dev exec --sync <name> -- <command>` to upload the current directory to the working directory (`-w`, default `/workspace`) before the command. Run `heph run --dev <name> --profile <name>` to upload it and stream `run` in the DevPod until it ends. With `--dev`, only the profile flags and an explicit command after `--` apply; flags that describe a Job are rejected.

## Argo Pipelines

Use `heph workflow submit --spec pipeline.json --profile <name>` to load defaults from `heph.yaml`. The same profile flags work with `--manifest`. Explicit flags override profile defaults. When the spec supplies a flavor or image, that value also takes precedence over the profile default.

Call `submit_workflow` with sequential `steps`, a `dag` of named tasks and dependencies, or `manifest_yaml` containing an Argo Workflow with local container, steps, and DAG templates. Choose a flavor supporting `workflow` and an allowed image. Pass this DAG to the tool or save it as JSON for `heph workflow submit --spec pipeline.json`.

```json
{
  "name": "train-eval",
  "flavor": "cpu-small",
  "image": "pytorch-cpu",
  "dag": [
    {"name": "train", "command": ["python", "train.py"]},
    {"name": "evaluate", "command": ["python", "evaluate.py"], "dependencies": ["train"]}
  ]
}
```

For Git-backed code, set an authorized `repo_url` and the full `commit` hash. The optional `patch` is a bounded unified diff. Each task gets its own checkout. Write shared outputs under `/workspace` and use `datasets` for authorized read-only inputs.

Use `list_workflows` or `heph workflow ps` to find runs. Get a node ID from `get_workflow` or `heph workflow get <name>`, then pass it to `get_workflow_logs` or run `heph workflow logs <name> --node <id> --follow`. Use `cancel_workflow` or `heph workflow cancel <name>` to terminate a run and keep its record. Use `delete_workflow` or `heph workflow delete <name>` to remove it.

## Workload Storage

Register data with `heph artifact create training --type dataset --description "Preprocessed clicks" --tags clicks,preprocessed` or `heph artifact create weights --type model`. Tags are lowercase labels that make an artifact findable; change the description or tags later with `heph artifact update training --tags clicks,raw`. Search artifacts with `heph artifact ls --type dataset --q click --tag clicks --visibility public`, which lists one row per artifact with its versions and pages with `--limit` and `--offset`. Like the other group-scoped reads it acts under one group, `--group` or your default: it lists your personal artifacts, that group's artifacts and public artifacts, so name the group to see another group's artifacts. Allocate another version with `heph artifact create training --new-version --type dataset`. Populate a private version through a writable binding, or use `heph artifact import training --version 1 --source workspace:incoming/training`. Import accepts registered `ext-s3://source/prefix` sources as well. Wait for the returned import Job to finish before publishing.

Pass repeatable `--bind` flags to `heph run`, `heph dev create`, or `heph workflow submit`. Use `artifact:me/training@v1:/data:rw` to write or `:ro` to read. Use `artifact:<owner>/training@v1:/data:ro` for a public version or `run:<job-name>:/history:ro` for a retained Job working directory. Public and run bindings reject `:rw`. For Git-backed multi-replica jobs, write retained outputs under `HEPH_RUN_DIR`. The workload MCP tools accept `bindings` objects with `type`, `source`, `mount_path`, and `mode`.

Use `heph artifact publish training --version 1` to request publication, then check for `approved` in `heph artifact ls` after the copy finishes. Use `heph artifact delete training` to withdraw it. The registry MCP tools are `list_artifacts`, `create_artifact`, `update_artifact`, `publish_artifact`, and `delete_artifact`. `list_artifacts` returns one page (`artifacts`, `total`), filtered by `type`, `q`, `tag`, and `visibility` and paged with `limit` and `offset`. It acts under one group, `group` or your default, and lists your personal artifacts, that group's artifacts and public artifacts. `create_artifact` and `update_artifact` take `description` and `tags`. Call `new_artifact_version` with the artifact `id` to allocate a private version. Call `import_artifact` with `id`, `version`, and `source` to populate it. Use the artifact ID returned by list or create for these operations, publication, and deletion. `get_artifact` reads one artifact by ID, `save_job_artifact` stores a finished job's run directory as the artifact's next version, and `retry_archive_recovery` resumes an import paused after repeated archive failures. `update_artifact` keeps a description or tags you omit; an empty `tags` list removes every tag.

Use `heph volume list --json` to inspect persistent volumes and their workload references. Create a volume with `heph volume create cache --size 20Gi`. Specify `--storage-class` or `--access-mode` to select an operator-allowed profile. Use `heph volume resize cache --size 40Gi` if the class supports expansion, and `heph volume delete cache` once the volume is unused. The matching MCP tools are `list_volumes`, `create_volume`, `resize_volume`, and `delete_volume`. Suspended DevPods and queued workloads still hold volume references.

Pass repeatable `--mount` flags to `heph run` (including PyTorch), `heph dev create`, or `heph workflow submit`. Use `vol:cache:/cache[:ro]`, `dataset:demo-data:/data/demo:ro`, `s3://datasets/demo:/data/demo:ro`, or `ext-s3://archive/demo:/data/demo:ro`. Both S3 schemes prefetch into read-only pod-local directories. In MCP, pass `mounts` objects with `type` (`vol`, `dataset`, `s3`, or `ext-s3`), `name`, `mount_path`, and `read_only`. For S3, `name` is the platform prefix or the external source and prefix (for example, `archive/demo`).

Use `heph data ls [path]`, `heph data du [path]`, `heph data put <local_file_or_dir> <remote_path>`, `heph data get <remote_path> <local_path>`, and `heph data rm <path> [--recursive]` for tenant object storage. Uploads and downloads stream directly to S3 through time-limited signed URLs. Treat the URLs as credentials. The matching MCP tools are `list_data`, `data_usage`, and `delete_data`. The wait tools `wait_for_job`, `wait_for_workflow`, and `wait_for_devpod` accept `timeout_seconds` from 1 to 300 and return the workload's latest status when the timeout passes.

Use `heph secret set <name> --from-env-file <file>` or `heph secret set <name> KEY=VAL...` to create or replace a tenant vault secret. Inspect key names with `heph secret list` or MCP `list_secrets` and remove secrets with `heph secret delete <name>`. Workloads can inject a secret's keys with repeatable `--env-secret <name>` or MCP `env_secrets`. Keep secret values out of prompts and tool arguments.

Register external S3 with `heph data source add archive --endpoint https://s3.example.test --bucket my-bucket --secret archive-keys`. Store `ACCESS_KEY_ID` and `SECRET_ACCESS_KEY` in the referenced vault secret. The source supports `--prefix`, `--region`, and `--force-path-style=false`. Use `heph data source list` and `heph data source delete <name>` to manage registrations. Call `list_storage_sources` to discover the registered external sources via MCP. External endpoints must be reachable under the tenant's network policy.

Queue durable exports with `heph data export --from workspace:/results --to s3://exports/run1`. Use `vol:<name>:/path` for a user volume, or `ext-s3://<source>/<prefix>` for an external destination. Check `heph data exports` or MCP `list_exports` for status, submit through MCP `export_data`, and retry failed attempts with `heph data export-retry <id>` or MCP `retry_export` with the export `id`. Exports copy regular files into the destination prefix and retries can overwrite objects from partial attempts. Pod-exit sync is best effort. Use an explicit export for durable output.

Platform prefetch mounts a workload-owned Secret containing short-lived, object-specific GET URLs into the init container. The control plane renews the manifest for queued and restarted workloads. For a platform export, a helper Job mounts the PVC read-only and streams files through Kubernetes exec to the control plane, which uploads into the immutable tenant ID prefix. Platform S3 credentials stay in the control plane and RustFS. External helpers receive only the named tenant vault credentials and use tenant pod egress. The helper runs as UID 65532 and needs read permission for exported files. A single-node PVC must be accessible to the helper pod. Set `object_storage.sync_image` when the default server image is unavailable to workload nodes.

DevPods and batch workloads mount the tenant workspace by default. Use `--no-workspace` or MCP `mount_workspace: false` to skip it, especially for batch workloads that must run on a different node from a single-writer workspace. Multi-replica PyTorch jobs require a ReadWriteMany workspace or the opt-out. Any additional PVC mounted across replicas must support shared access.

Use `--shm-size 1Gi` for memory-backed `/dev/shm` and `--scratch-size 10Gi` for pod-local `/scratch`. The matching MCP fields are `shm_size` and `scratch_size`. These mounts are sized per pod and disappear when the pod is removed.

## Tenant Usage

Call `whoami` or run `heph whoami` to check the authenticated user and tenant.

Use `get_usage` or `heph usage` to check active jobs, DevPods, and workflows alongside the tenant's default ClusterQueue, Cohort, and quota. Use `list_flavors` to find workloads and node isolation supported by each flavor.

Use `get_billing_summary` or `heph billing` to check the tenant's balance, spending, and usage breakdown. Amounts are integer micro-units, with 1,000,000 micro-units per currency unit. In prepaid mode, a suspended billing state blocks new workload submissions until the balance is restored.

Use `list_events` or `heph events --after <id> --json` to read tenant workload completions, DevPod stops, and billing transitions in ascending cursor order. Save the last processed `id` and pass it as `after` on the next call. Use `heph events --after <id> --follow --json` to receive one JSON event per line as events arrive.
