---
name: next-hephaestus
description: Use Next-Hephaestus via MCP to run jobs and distributed PyTorch training, manage interactive DevPods, submit Argo pipelines, inspect tenant usage, and diagnose logs.
---

# Next-Hephaestus Compute Platform Skill

When a user asks to run local code, experiments, or model training on the remote Kubernetes cluster, use the `heph` MCP tools rather than asking the user for a `kubeconfig`.

## Standard Workflow

1. **Inspect Available Resources**:
   - Call `list_flavors` to inspect available CPU, HAMi vGPU, or exclusive GPU profiles.
   - Call `list_images` or run `heph images` to find allowed container images and their names.
   - Call `list_datasets` to inspect authorized read-only datasets (mounted at `/data/<dataset_name>`).
   - Call `get_quota` to check active queue usage and pending workloads.

2. **Submit Workloads**:
   - Ensure dependencies are declared (`pyproject.toml` for `uv` or `requirements.txt`).
   - Call `submit_job`:
     - For rapid iteration with uncommitted local edits, pass `include_dirty_diff: true` (keep diffs small — never include checkpoints or large data files).
     - For reproducible training runs, prefer a clean committed `HEAD`.
     - Use `kind: "job"` for single-node scripts and `kind: "pytorch"` with `workers` for distributed PyTorch training.
     - Prefer `uv run ...` so jobs reuse the persistent cluster dependency cache.

3. **Monitor & Diagnose**:
   - Call `get_job` to inspect whether a workload is queued/suspended by Kueue or running on Pods.
   - Call `get_job_logs` to diagnose OOM, missing packages, or NCCL/gloo issues, then fix locally and resubmit.
   - Call `cancel_job` for obsolete runs to release queue quota promptly.

## Interactive DevPods

Use `create_devpod` with an image and a flavor supporting `devpod`. Declare ports such as 8888 for Jupyter and 6006 for TensorBoard. Use `list_devpods` and `get_devpod` to observe admission and state. Run `heph dev shell <name>` for a terminal and `heph dev port-forward <name> 8888:8888` to expose a declared HTTP or WebSocket service on loopback. Open the URL printed by the command. Use `/workspace` for persistent files. Idle DevPods scale to zero and the next shell or proxy request resumes them. Use `delete_devpod` when the environment is no longer needed.

## Argo Pipelines

Call `submit_workflow` with sequential `steps`, a `dag` of tasks and dependencies, or `manifest_yaml` containing an Argo Workflow with local container, steps, and DAG templates. Choose a flavor supporting `workflow` and allowed images. For example, pass this DAG to the tool:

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

For code in Git, supply an authorized `repo_url` and the full `commit` hash. The optional `patch` is a bounded unified diff. Use `/workspace` for data passed between nodes. Inspect `get_workflow` for node status, then pass the node ID from its response to `get_workflow_logs`. Use `list_workflows` for discovery and `delete_workflow` to remove an obsolete workflow.

## Workload Storage

Use `heph volume list --json` to inspect persistent volumes and their workload references. Create a volume with `heph volume create cache --size 20Gi`. Specify `--storage-class` or `--access-mode` to select an operator-allowed profile. Use `heph volume resize cache --size 40Gi` if the class supports expansion, and `heph volume delete cache` once the volume is unused. The matching MCP tools are `list_volumes`, `create_volume`, `resize_volume`, and `delete_volume`. Suspended DevPods and queued workloads still hold volume references.

Pass repeatable `--mount` flags to `heph run` (including PyTorch), `heph dev create`, or `heph workflow submit`. Use `vol:cache:/cache[:ro]`, `dataset:demo-data:/data/demo:ro`, `s3://datasets/demo:/data/demo:ro`, or `ext-s3://archive/demo:/data/demo:ro`. Both S3 schemes prefetch into read-only pod-local directories. In MCP, pass `mounts` objects with `type` (`vol`, `dataset`, `s3`, or `ext-s3`), `name`, `mount_path`, and `read_only`. For S3, `name` is the platform prefix or the external source and prefix (for example, `archive/demo`).

Use `heph data ls [path]`, `heph data du [path]`, `heph data put <local_file_or_dir> <remote_path>`, `heph data get <remote_path> <local_path>`, and `heph data rm <path> [--recursive]` for tenant object storage. Uploads and downloads stream directly to S3 through time-limited signed URLs. Treat the URLs as credentials. The matching MCP tools are `list_data`, `data_usage`, and `delete_data`.

Use `heph secret set <name> --from-env-file <file>` or `heph secret set <name> KEY=VAL...` to create or replace a tenant vault secret. Inspect key names with `heph secret list` or MCP `list_secrets` and remove secrets with `heph secret delete <name>`. Workloads can inject a secret's keys with repeatable `--env-secret <name>` or MCP `env_secrets`. Keep secret values out of prompts and tool arguments.

Register external S3 with `heph data source add archive --endpoint https://s3.example.test --bucket my-bucket --secret archive-keys`. Store `ACCESS_KEY_ID` and `SECRET_ACCESS_KEY` in the referenced vault secret. The source supports `--prefix`, `--region`, and `--force-path-style=false`. Use `heph data source list` and `heph data source delete <name>` to manage registrations. External endpoints must be reachable under the tenant's network policy.

Queue durable exports with `heph data export --from workspace:/results --to s3://exports/run1`. Use `vol:<name>:/path` for a user volume, or `ext-s3://<source>/<prefix>` for an external destination. Check `heph data exports` or MCP `list_exports` for status, submit through MCP `export_data`, and retry failed attempts with `heph data export-retry <id>`. Exports copy regular files into the destination prefix and retries can overwrite objects from partial attempts. Pod-exit sync is best effort. Use an explicit export for durable output.

Platform prefetch mounts a workload-owned Secret containing short-lived, object-specific GET URLs into the init container. The control plane renews the manifest for queued and restarted workloads. For a platform export, a helper Job mounts the PVC read-only and streams files through Kubernetes exec to the control plane, which uploads into the immutable tenant ID prefix. Platform S3 credentials stay in the control plane and RustFS. External helpers receive only the named tenant vault credentials and use tenant pod egress. The helper runs as UID 65532 and needs read permission for exported files. A single-node PVC must be accessible to the helper pod. Set `object_storage.sync_image` when the default server image is unavailable to workload nodes.

DevPods and batch workloads mount the tenant workspace by default. Use `--no-workspace` or MCP `mount_workspace: false` to skip it, especially for batch workloads that must run on a different node from a single-writer workspace. Multi-replica PyTorch jobs require a ReadWriteMany workspace or the opt-out. Any additional PVC mounted across replicas must support shared access.

Use `--shm-size 1Gi` for memory-backed `/dev/shm` and `--scratch-size 10Gi` for pod-local `/scratch`. The matching MCP fields are `shm_size` and `scratch_size`. These mounts are sized per pod and disappear when the pod is removed.

## Tenant Usage

Use `get_usage` or `heph usage` to check active jobs, DevPods, and workflows alongside the tenant's default ClusterQueue, Cohort, and quota. Use `list_flavors` to find workloads and node isolation supported by each flavor.

Use `get_billing_summary` or `heph billing` to check the tenant's balance, spending, and usage breakdown. Amounts are integer micro-units, with 1,000,000 micro-units per currency unit. In prepaid mode, a suspended billing state blocks new workload submissions until the balance is restored.
