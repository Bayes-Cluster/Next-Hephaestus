---
name: next-hephaestus
description: Submit local code to the Next-Hephaestus Kubernetes compute platform via MCP to run single-node jobs, distributed PyTorch training, inspect queue quotas, and diagnose logs.
---

# Next-Hephaestus Compute Platform Skill

When a user asks to run local code, experiments, or model training on the remote Kubernetes cluster, use the `heph` MCP tools rather than asking the user for a `kubeconfig`.

## Standard Workflow

1. **Inspect Available Resources**:
   - Call `list_flavors` to inspect available CPU, HAMi vGPU, or exclusive GPU profiles.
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
