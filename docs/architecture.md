# Next-Hephaestus Architecture Specification

## 1. Purpose and Design Principles

Next-Hephaestus is a multi-tenant Kubernetes compute platform delivering Kubeflow-class workloads (interactive development, pipeline orchestration, and distributed model training) with a **development/compute separation** model and an **agent-native** workflow:

1. **Decoupled Two-Repo Architecture**: Next-Hephaestus is an independent platform exposing HTTP/SSE/WebSocket APIs, a CLI, and a stdio MCP server. [Codeg](https://github.com/spacering-net/codeg) integrates as a thin client (zero-modification MCP integration in Phase 1; lightweight OAuth + compute status UI in Phase 3).
2. **Minimalism — Compose Mature Primitives**: Scheduling, queueing, GPU sharing, distributed training, DAG orchestration, and storage reuse battle-tested cloud-native components (Kueue, HAMi, Kubeflow Training Operator, Argo Workflows, JuiceFS CSI, Gitea). The control plane focuses strictly on auth, tenant onboarding, workload rendering, and observability proxying.
3. **Zero `kubeconfig` Boundary**: Clients and agents never talk to the Kubernetes API Server directly. Every request authenticates via OAuth JWT against `hephaestus-server`.
4. **Internal Team First, External Multi-Tenant Ready**: Standard OIDC, strict per-user namespaces, JuiceFS `subdir` mount isolation, and disabled container service-account tokens ensure a clean path from internal ML teams to external multi-tenancy without architectural rewrites.
5. **No Per-Experiment Image Builds**: Workloads run on shared base images (PyTorch / Python / R + `uv` + `git`), pulling code via Git commit SHA + optional local unified diff patch and reusing JuiceFS dependency caches.

---

## 2. System Architecture

```mermaid
flowchart LR
    subgraph Local["User Machine (Codeg / Terminal)"]
        Agent["AI Agent
(Claude Code / Codex / ...)"]
        Heph["heph Binary
(CLI + stdio MCP Server)"]
        Repo["Local Git Repository"]
        Agent <-->|"stdio MCP"| Heph
        Heph -.read remote / HEAD / diff.-> Repo
    end

    subgraph Platform["Next-Hephaestus Control Plane (hephaestus-system)"]
        Gitea["Built-in Gitea
(Git Server + OIDC Provider)"]
        CP["hephaestus-server
(OIDC Auth / Tenant Onboarding / Workload API / Log & Exec Proxy)"]
    end

    subgraph K8s["Kubernetes Compute & Storage"]
        Kueue["Kueue
(Admission / Queueing / Gang Scheduling / ResourceTransformation)"]
        HAMi["HAMi vGPU
(Prod 1.33 Classic Mode / 1.36+ DRA Compat Mode)"]
        JFS["JuiceFS CSI
(Per-User subdir + Read-Only Dataset subdirs + uv Cache)"]

        subgraph UserNS["Per-User Namespace: u-<username>"]
            LQ["LocalQueue"]
            PVC["workspace-pvc + dataset-*(RO)"]
            Job["batch/Job & PyTorchJob"]
            DevPod["Interactive Dev Pod (Phase 2)"]
            Argo["Argo Workflow (Phase 2)"]
        end
    end

    Heph -->|"OAuth2 PKCE"| Gitea
    Heph -->|"HTTPS / SSE / WSS (Bearer JWT)"| CP
    CP -->|"JWKS Verification"| Gitea
    CP -->|"Scoped ServiceAccount (K8s API)"| UserNS
    CP -->|"Kueue Quota Queries"| Kueue
    Job --> LQ
    DevPod --> LQ
    Argo --> LQ
    Job -.mounts.-> PVC
    PVC --- JFS
    Kueue --> HAMi
```

---

## 3. Cluster Compatibility Matrix

| Environment | Kubernetes Version | GPU / Scheduling Stack | Storage | Notes |
| --- | --- | --- | --- | --- |
| **Dev / Test** | `v1.36.5+k3s1` | CPU-only profiles + Kueue (no GPU / no HAMi; optional HAMi Fake GPU / `nvml-mock` for admission tests) | `local-path` or test JuiceFS | Validates OIDC, tenant onboarding, Git+patch execution, Kueue queueing, CPU `PyTorchJob (gloo)`, SSE logs, and MCP end-to-end |
| **Production (Current)** | `v1.33.7` | **HAMi Classic Device Plugin mode** + Kueue `v0.16+` `ResourceTransformation` | JuiceFS CSI (`subdir` isolation) | Kubernetes 1.33 lacks DRA `DRAConsumableCapacity` (introduced 1.34 Alpha / 1.36 Beta), so classic HAMi Device Plugin mode is used |
| **Production (Future Upgrade)** | `v1.36+` | **HAMi 2.9+ DRA compatibility mode** + Kueue `ResourceTransformation` | JuiceFS CSI (`subdir` isolation) | Underlying HAMi switches to DRA compatibility mode with zero changes to control-plane code or Compute Profiles |

### 3.1 Unified HAMi + Kueue Resource Contract

Both classic HAMi Device Plugin mode (K8s 1.33) and HAMi DRA compatibility mode (K8s 1.36+) accept the exact same Pod extended resource requests:
- `nvidia.com/gpu`: number of vGPU instances
- `nvidia.com/gpumem`: GPU memory per vGPU (MiB)
- `nvidia.com/gpucores`: GPU compute percentage per vGPU (1–100)

In `kueue-manager-config` (`config.kueue.x-k8s.io/v1beta2`), `ResourceTransformation` multiplies per-vGPU requests by `nvidia.com/gpu` at admission time so Kueue enforces total memory and compute quotas before Pods enter the scheduler:

```yaml
apiVersion: config.kueue.x-k8s.io/v1beta2
kind: Configuration
integrations:
  frameworks:
    - batch/job
    - kubeflow.org/pytorchjob
    - pod
resources:
  transformations:
    - input: nvidia.com/gpumem
      strategy: Replace
      multiplyBy: nvidia.com/gpu
      outputs:
        nvidia.com/total-gpumem: "1"
    - input: nvidia.com/gpucores
      strategy: Replace
      multiplyBy: nvidia.com/gpu
      outputs:
        nvidia.com/total-gpucores: "1"
```

Production clusters should separate two Kueue `ResourceFlavor` node pools:
- **Shared vGPU Pool** (`next-hephaestus.io/gpu-pool=shared`): HAMi fractional slicing for interactive development and smaller jobs.
- **Exclusive GPU Pool** (`next-hephaestus.io/gpu-pool=exclusive`): whole-GPU allocation with Gang Scheduling for multi-GPU / multi-node `PyTorchJob` runs, preventing fragmentation starvation.

---

## 4. Built-in Gitea, OIDC Authentication, and Multi-Tenancy

### 4.1 Built-in Gitea (Git + OIDC)

- `deploy/base/gitea` deploys an internal Gitea instance by default alongside the control plane (replaceable by external GitLab or corporate OIDC via config).
- An idempotent bootstrap Job registers the public PKCE OAuth2 client (`next-hephaestus-cli`) in Gitea on startup.
- Authentication flow:
  1. `heph login` discovers OIDC parameters from `/api/v1/auth/config`, runs OAuth2 PKCE with a local loopback callback, and stores tokens in `~/.config/next-hephaestus/credentials.json` (`0600`).
  2. API calls carry `Authorization: Bearer <token>`.
  3. `hephaestus-server` verifies JWT signature (JWKS), `iss`, `aud`, and `exp`, then derives a sanitized RFC 1123 username.

### 4.2 Zero-`kubeconfig` Tenant Onboarding

The control plane runs with a scoped Kubernetes `ServiceAccount` and enforces namespace derivation on every request:

```text
namespace = fmt.Sprintf("u-%s", sanitizeUsername(claims.Username))
```

Clients can never specify or override the target namespace.

On first authenticated access, `internal/tenant` idempotently reconciles:
1. Namespace `u-<user>` labeled with `next-hephaestus.io/tenant: <user>`.
2. Kueue `LocalQueue` (default `default`) pointing to the configured `ClusterQueue`.
3. Personal workspace PVC (`workspace-pvc`) for outputs, checkpoints, and `uv`/`pip`/HF caches.
4. Authorized read-only dataset PV/PVCs (`dataset-<name>`).

### 4.3 JuiceFS Isolation & Pod Security Baseline

- **Never** mount the entire JuiceFS root into user Pods and rely solely on `volumeMounts.subPath`.
- In production, provision JuiceFS CSI static PVs with the **`subdir` mount option**:
  - Personal workspace: `subdir=/users/<username>` (`ReadWriteMany`)
  - Shared datasets: `subdir=/datasets/<dataset-name>` (`ReadOnlyMany`, mounted with `readOnly: true`)
- Every user workload Pod enforces:
  - `automountServiceAccountToken: false`
  - `privileged: false`, `allowPrivilegeEscalation: false`
  - No `hostNetwork`, `hostPID`, or `hostPath`

---

## 5. Code Synchronization and Execution Model

Reusable base images (`pytorch-cpu`, `pytorch-cu124`, `r-datascience`) ship CUDA/Python/R, `git`, and `uv`.

1. **Reproducible Runs (Clean Commit)**: `heph` sends the repository URL and `HEAD` commit SHA; the Pod's `InitContainer` clones and checks out that exact commit into `/workspace/src`.
2. **Fast Iteration (Commit + Local Diff Patch)**: With `--dirty` / `include_dirty_diff: true`, `heph` captures `git diff HEAD` (bounded by `server.max_patch_bytes`, default 1 MiB). The control plane mounts it via an owned `ConfigMap` (`OwnerReference` to the Job/`PyTorchJob`), and the `InitContainer` runs `git apply` without polluting Git commit history.
3. **Private Repository Auth**: When cloning from an authorized private host, the user's bearer token is placed in a short-lived owned `Secret` mounted **only** into the `InitContainer` (never the main container) and automatically purged on a 1-hour TTL as well as GC'd with the workload.
4. **Main Container Execution**: Runs in `/workspace/src` with `UV_CACHE_DIR=/workspace/.cache/uv`, `PIP_CACHE_DIR=/workspace/.cache/pip`, `HF_HOME=/workspace/.cache/huggingface`, and datasets mounted read-only at `/data/<dataset-name>`.

---

## 6. Configuration Model

`hephaestus-server` loads a single YAML config file (see [configs/server.example.yaml](../configs/server.example.yaml)) with fail-closed validation:
- `server`: listen address, graceful shutdown, `max_patch_bytes`
- `auth`: OIDC `issuer_url`, `client_id`, `audience`, claim names, optional dev-only `dev_static_tokens`
- `git`: `init_image`, `allowed_hosts`
- `tenant`: namespace prefix, Kueue API version / queues, personal PVC config (dynamic StorageClass or JuiceFS static `subdir`)
- `images`: allowlisted base image catalog
- `flavors`: Compute Profiles (CPU, memory, optional HAMi `gpu` / `gpu_mem_mib` / `gpu_cores`, `local_queue`, `supported_kinds`)
- `datasets`: shared dataset catalog (mount path, PVC name, JuiceFS `subdir`, `allowed_groups`)

---

## 7. Control Plane API Contract (Phase 1)

All `/api/v1/*` endpoints require `Authorization: Bearer <jwt>` except `/healthz` and `/api/v1/auth/config`. Errors return:

```json
{
  "error": {
    "code": "INVALID_ARGUMENT",
    "message": "flavor 'vgpu-999g' not found"
  }
}
```

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/healthz` | Liveness / readiness check (unauthenticated) |
| `GET` | `/api/v1/auth/config` | Public OIDC discovery parameters for `heph login` |
| `GET` | `/api/v1/me` | Return authenticated user info and ensure tenant resources exist |
| `GET` | `/api/v1/flavors` | List available compute profiles |
| `GET` | `/api/v1/datasets` | List datasets the caller is authorized to mount |
| `GET` | `/api/v1/quota` | Query `LocalQueue` and `ClusterQueue` usage and limits |
| `POST` | `/api/v1/jobs` | Submit a `batch/Job` (`kind: "job"`) or `PyTorchJob` (`kind: "pytorch"`) |
| `GET` | `/api/v1/jobs` | List workloads in the caller's namespace |
| `GET` | `/api/v1/jobs/{name}` | Get workload details, Pod statuses, and Kueue admission/pending reason |
| `DELETE` | `/api/v1/jobs/{name}` | Cancel and delete a workload |
| `GET` | `/api/v1/jobs/{name}/logs` | Fetch or SSE-stream Pod logs (`follow`, `pod`, `tail_lines`) |

---

## 8. `heph` CLI & stdio MCP Server Contract

### 8.1 CLI Subcommands
- `heph login --server <url>` — OAuth2 PKCE login with auto-discovered OIDC settings
- `heph whoami` — Verify identity and trigger tenant onboarding
- `heph flavors` / `heph datasets` / `heph quota` — Inspect cluster catalog and queue status
- `heph run --flavor <f> --image <img> [--kind job|pytorch] [--workers N] [--dataset d] [--dirty] -- <cmd...>` — Submit current Git repository
- `heph ps` / `heph logs <name> [-f] [--pod <p>] [--tail 200]` / `heph cancel <name>`
- `heph mcp` — Start the stdio MCP server

### 8.2 MCP Tools (`heph mcp`)

| Tool | Description | Key Parameters |
| --- | --- | --- |
| `get_quota` | Inspect queue quotas, active usage, and pending workloads | none |
| `list_flavors` | List available CPU / HAMi vGPU / exclusive GPU profiles | none |
| `list_datasets` | List authorized read-only datasets | none |
| `submit_job` | Submit a local Git repo (auto-detecting remote, HEAD, optional diff) as `Job` or `PyTorchJob` | `working_dir`, `flavor`, `image`, `command`, `kind?`, `workers?`, `datasets?`, `include_dirty_diff?`, `name?`, `env?` |
| `list_jobs` | List user jobs and admission/running states | `limit?` |
| `get_job` | Inspect job Pods, exit status, and Kueue admission condition | `name` |
| `get_job_logs` | Fetch recent logs for diagnostics (OOM, NCCL/gloo, dependency errors) | `name`, `pod?`, `tail_lines?` |
| `cancel_job` | Cancel and delete a job | `name` |

### 8.3 Using with Vanilla Codeg (Phase 1)

Configure `heph` in Codeg's MCP settings:

```json
{
  "command": "heph",
  "args": ["mcp"],
  "env": {
    "HEPH_SERVER": "https://hephaestus.internal.example.com"
  }
}
```

---

## 9. Repository Layout

```text
next-hephaestus/
├── cmd/
│   ├── server/                 # Control plane binary (hephaestus-server)
│   └── heph/                   # Local CLI + stdio MCP binary
├── internal/
│   ├── auth/                   # OIDC JWT verification & local PKCE credentials
│   ├── config/                 # Control-plane YAML config loader & validator
│   ├── tenant/                 # Idempotent Namespace / LocalQueue / PVC reconciler
│   ├── k8s/                    # Job & PyTorchJob renderer, status, quota, Secret TTL cleaner
│   ├── proxy/                  # Pod log fetching & SSE streaming proxy
│   ├── server/                 # HTTP router, auth middleware, API handlers
│   └── mcp/                    # HTTP client, local Git extractor, stdio MCP server
├── pkg/
│   └── api/                    # Shared request/response DTOs
├── configs/
│   └── server.example.yaml     # Sample control-plane configuration
├── deploy/
│   ├── base/
│   │   ├── gitea/              # Built-in Gitea deployment + idempotent OAuth2 bootstrap
│   │   └── control-plane/      # Control-plane Deployment, Service, scoped RBAC
│   └── overlays/
│       ├── dev-k3s-cpu/        # Dev k3s v1.36.5+k3s1 (CPU-only + Kueue + local-path)
│       └── prod-k8s-hami/      # Prod K8s v1.33.7 (Classic HAMi + Kueue + JuiceFS)
├── skills/
│   └── next-hephaestus/
│       └── SKILL.md            # Agent skill instructions
├── Dockerfile                  # Non-root multi-stage build for hephaestus-server
└── docs/
    ├── architecture.md         # This specification
    └── tasks.md                # Phased engineering roadmap & task checklist
```

---

## 10. Phased Delivery Roadmap

- **Phase 1 (End-to-End MVP — Completed)**: Built-in Gitea OIDC + Control Plane (tenant onboarding, `batch/Job` & `PyTorchJob`, Kueue quota, SSE logs) + `heph` CLI & stdio MCP + `dev-k3s-cpu` & `prod-k8s-hami` manifests.
- **Phase 2 (Interactive Dev & Pipelines)**:
  - Interactive Dev Pods (HAMi vGPU / CPU, WebSocket `pods/exec` terminal, TensorBoard/Jupyter port-forward proxy, idle scale-to-zero reaper).
  - Argo Workflows DAG submission, per-node status, and per-node log streaming.
- **Phase 3 (Codeg Thin Integration & External Multi-Tenant Hardening)**:
  - OAuth login (`codeg://` callback), automatic `heph mcp` + Skill injection, and minimalist Compute panel in the Codeg fork.
  - Default tenant `NetworkPolicy`, OIDC group-to-Cohort quota mapping, metering API, and whole-GPU/MIG external-tenant isolation profiles.
