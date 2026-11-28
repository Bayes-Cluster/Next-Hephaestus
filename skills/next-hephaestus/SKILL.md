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

## Tenant Usage

Use `get_usage` or `heph usage` to check active jobs, DevPods, and workflows alongside the tenant's default ClusterQueue, Cohort, and quota. Use `list_flavors` to find workloads and node isolation supported by each flavor.

Use `get_billing_summary` or `heph billing` to check the tenant's balance, spending, and usage breakdown. Amounts are integer micro-units, with 1,000,000 micro-units per currency unit. In prepaid mode, a suspended billing state blocks new workload submissions until the balance is restored.
