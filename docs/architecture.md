# Next-Hephaestus Architecture Specification

## 1. Purpose and Design Principles

Next-Hephaestus is a multi-tenant Kubernetes compute platform delivering Kubeflow-class workloads (interactive development, pipeline orchestration, and distributed model training) with a **development/compute separation** model and an **agent-native** workflow:

1. **Decoupled Two-Repo Architecture**: Next-Hephaestus is an independent platform exposing HTTP/SSE/WebSocket APIs, a CLI, and a stdio MCP server. [Codeg](https://github.com/spacering-net/codeg) integrates as a thin client (zero-modification MCP integration in Phase 1; lightweight OAuth + compute status UI in Phase 3).
2. **Minimalism — Compose Mature Primitives**: Scheduling, queueing, GPU sharing, distributed training, DAG orchestration, and storage reuse battle-tested cloud-native components (Kueue, HAMi, JobSet, Argo Workflows, JuiceFS CSI, Gitea). The control plane focuses strictly on auth, tenant onboarding, workload rendering, and observability proxying.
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
            Job["Job (one JobSet-backed kind)"]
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
    - jobset.x-k8s.io/jobset
    - pod
    - deployment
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

- The Helm chart (`charts/next-hephaestus`, `gitea.enabled`) deploys an internal Gitea instance by default alongside the control plane (replaceable by external GitLab or corporate OIDC via config).
- Idempotent initContainers in the Gitea pod prepare `app.ini`, migrate the database schema and register the public PKCE OAuth2 client (`next-hephaestus-cli`) on startup.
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

## 7. Control Plane API Contract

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
| `POST` | `/api/v1/jobs` | Submit a job (one JobSet-backed kind; `replicas` defaults to 1) |
| `GET` | `/api/v1/jobs` | List workloads in the caller's namespace |
| `GET` | `/api/v1/jobs/{name}` | Get workload details, Pod statuses, and Kueue admission/pending reason |
| `DELETE` | `/api/v1/jobs/{name}` | Cancel and delete a workload |
| `GET` | `/api/v1/jobs/{name}/logs` | Fetch or SSE-stream Pod logs (`follow`, `pod`, `tail_lines`). For resumable SSE use `format=records` with one `pod`, omit `tail_lines`, and pass the last emitted `cursor` on reconnect. With `follow=false`, a successful read ends with a `complete` event. |
| `POST`, `GET` | `/api/v1/devpods` | Create or list interactive DevPods |
| `GET`, `DELETE` | `/api/v1/devpods/{name}` | Inspect or delete a DevPod |
| `GET` | `/api/v1/devpods/{name}/exec` | Open a WebSocket shell |
| HTTP / WS | `/api/v1/devpods/{name}/proxy/{port}[/{rest...}]` | Forward traffic to a declared port |
| `POST`, `GET` | `/api/v1/workflows` | Submit or list Argo Workflows |
| `GET`, `DELETE` | `/api/v1/workflows/{name}` | Inspect nodes or delete a workflow |
| `GET` | `/api/v1/workflows/{name}/wait` | Wait for `Succeeded`, `Failed`, or `Error`. Requires integer `timeout_seconds` from 1 to 25. Returns HTTP 200 with the latest observed state when the wait window expires after a successful read. |
| `GET` | `/api/v1/workflows/{name}/logs` | Fetch or stream logs by node ID, name, or display name (`node`, `follow`, `tail_lines`) |
| `POST` | `/api/v1/workflows/{name}/terminate` | Request Argo termination and retain the workflow record |
| `GET` | `/api/v1/usage` | Report tenant active workload counts, default queue quota, cohort, and configured isolation profiles |
| `GET` | `/api/v1/storage-classes` | List the StorageClass profiles a tenant may create a volume in (`name`, `access_modes`, `allow_expansion`, `default`, `description`) |
| `POST` | `/api/v1/tokens` | Issue an API token. The body is `{"name":"ci","scope":["rest","mcp"],"expires_in":2592000}`; the response carries the token once |
| `GET` | `/api/v1/tokens` | List the caller's live API tokens |
| `DELETE` | `/api/v1/tokens/{id}` | Revoke one of the caller's API tokens | |

### 7.1 Interactive DevPods

DevPods run as single-replica Deployments using Kueue's Deployment integration. Port declarations constrain proxy access to TCP ports 1024–65535; the whitelist lives on a Deployment annotation, so `PATCH /api/v1/devpods/{name}` swaps preview ports without recreating the pod, and a flavor resize restates the effective set on it. The terminal exchanges JSON `stdin` and `stdout` messages with base64 `data`, and `resize` messages with `width` and `height`. The HTTP proxy removes the API prefix from upstream requests and keeps API credentials out of application requests. Use the CLI loopback proxy for applications that serve root-relative URLs.

The idle reaper sets the Deployment's replica count to zero after the configured idle period. Exec and port proxy requests resume the Deployment and return HTTP 409 while the replacement Pod is getting ready. Traffic and terminal activity refresh the Deployment annotation. `/workspace` persists across scale-down and deletion. Files outside the workspace belong to the individual Pod.

### 7.2 Argo Workflows

The dynamic Kubernetes client submits `argoproj.io/v1alpha1` Workflows. A submission accepts sequential `steps`, a `dag` with task `dependencies`, or an Argo YAML/JSON manifest. Manifests support local container, DAG, and steps templates with explicit commands and literal environment entries. The server rejects other fields and supplies tenant metadata, flavor resources, Kueue Pod queue labels, workspace and authorized dataset mounts, and optional Git inputs. Commands share the tenant workspace, with one ephemeral Git checkout per task.

Use the Argo 3.7 emissary controller across the tenant namespaces. The generated pod spec disables token automount and mounts a projected, namespace-scoped executor credential only in Argo's `init` and `wait` containers. The executor can create and patch `workflowtaskresults` in that namespace. Node logs read the `main` container of Pods identified by the workflow's owner UID and Argo node ID. Configure Argo to retain inline node status for this API.

### 7.3 Tenant Isolation and Usage

In production, tenant onboarding reconciles ingress and egress policy with same-namespace traffic, cluster DNS, external HTTPS, and configured Git or egress CIDRs. Set `cluster_cidrs` to the Pod, Service, node, and other internal ranges in the deployment. The public and explicitly allowed egress rules exclude those ranges and cloud metadata addresses. For Argo, set `api_server_cidrs` to exact Kubernetes API addresses as observed by the CNI and configure the matching port. Enforcement depends on the CNI's Service translation behavior, and Kubernetes policies allow traffic from a Pod's node and combine additively. Verify the cluster's effective routes and policies before onboarding external users.

The first mapped OIDC group in lexical order selects the tenant's ClusterQueue across its LocalQueues. The optional cohort mapping checks the configured ClusterQueue's Cohort. Unmatched users use the configured default and flavor-specific queue mappings. When group membership changes the expected target of an existing LocalQueue, onboarding fails closed until an administrator migrates the queue.

Flavor `isolation_profile` supports `shared-vgpu`, `exclusive-gpu`, and `mig`. An operator can specify `runtime_class`, `node_selector`, and `tolerations`. MIG flavors request the configured NVIDIA `mig_resource`. Usage is a point-in-time view of queued, pending, and running workloads and Kueue's default queue counters. It does not report historical compute time.

### 7.4 Groups, Membership, and Default Selection

Tenants belong to groups through `group_members` rows with the role `admin` or `member`, and each tenant can select one of its memberships as the default group. Removing a membership also clears a default selection that used it.

A group has a `display_name` of up to 80 characters, an optional `description` of up to 500 characters, and an `id` that never changes. Neither text field accepts a NUL character: such a request is refused with `400 INVALID_ARGUMENT` on creation and on update. An administrator creates a group by display name alone and the server derives its ID, so that each group can name a `lq-<group>` queue:

- The ID is the name spelled as a DNS-1123 label: its letters and digits in lower case, joined by hyphens, at most 20 characters. `Vision Lab` becomes `vision-lab`.
- While another group already has that ID, the next number is appended: `vision-lab-2`. Groups may therefore share a display name, and requests that arrive at the same time never share an ID.
- A name without letters or digits, such as one written in Chinese, gets a random eight-character ID.

Renaming a group changes what it is shown by and never how it is addressed: submissions, `allowed_groups` in the configuration, artifact owners and `lq-<group>` queues all use the ID. Group lists, the dashboard's group switcher, billing and job history show the display name.

| Method | Path | Role | Description |
| --- | --- | --- | --- |
| `GET` | `/api/v1/groups` | User | The caller's memberships (`id`, `display_name`, `role`, `default`), ordered by display name |
| `PUT` | `/api/v1/groups/{id}/default` | Member | Select one of the caller's memberships as the default group |
| `GET` | `/api/v1/groups/{id}` | Group admin | One group with its members (`tenant_id`, `username`, `role`) |
| `PUT` | `/api/v1/groups/{id}/members/{tenant}` | Group admin | Add the tenant to the group or change its role. The body is `{"role":"admin"}` or `{"role":"member"}` |
| `DELETE` | `/api/v1/groups/{id}/members/{tenant}` | Group admin | Remove the tenant from the group |
| `GET` | `/api/v1/admin/groups` | Admin | Every group with its members, ordered by display name |
| `POST` | `/api/v1/admin/groups` | Admin | Create a group. The body is `{"display_name":"Vision Lab","description":"Legged robots"}`; the response is the group with the ID the server derived |
| `PATCH` | `/api/v1/admin/groups/{id}` | Admin | Rename a group or change its description, ClusterQueue, cohort or dataset allowlist. The ID never changes, and the queue and cohort are checked against the cluster |
| `GET` | `/api/v1/admin/options` | Admin | The ClusterQueues of the cluster with their cohorts, the default queue an unbound group routes to, and the isolation profiles a tenant or a flavor can be restricted to |

Members are addressed by tenant ID, the `id` returned by `/api/v1/me` and `/api/v1/admin/tenants`.

A group's binding is checked when it is saved. A named `cluster_queue` must be a ClusterQueue of the cluster and a `cohort` must be the cohort of the queue the group is left on, including the default queue or the queue it already had; otherwise the request fails with `400 INVALID_ARGUMENT` and nothing is saved. A patch that sets neither field, such as a rename, needs no cluster access. The reconciler makes the same check each time it uses a binding, so a queue that moves to another cohort afterwards still fails closed. A binding saved earlier is kept as it is when its queue leaves the cluster or its cohort: the console shows it marked as no longer available until an administrator rebinds the group. `cluster_queues` arrives as name and cohort pairs because a cohort is only valid together with the queue it belongs to.

A database written before display names is upgraded on startup: every group it holds keeps its ID and is shown by that ID until an administrator renames it.

Group admins hold the `admin` role in that group. Platform admins (`role == admin`) manage every group. A member without the admin role receives `403 FORBIDDEN`. A caller outside the group receives `404 NOT_FOUND`, the same as for a missing group. A roster read or membership change locks the group and confirms the caller's role inside the same operation, so a role revoked while a request is in flight denies that request. Group routes only read and write the persistent store. They do not require an active tenant and do not reconcile tenant resources, except that group admins must be active to manage members. Group creation, renames and membership changes are audited as `group.create`, `group.update`, `group.member.set`, and `group.member.remove` with the acting username.

### 7.5 API Tokens

An API token is a credential a tenant issues for a headless client, such as a CI pipeline or an agent.

- `POST /api/v1/tokens` issues one. The body is `{"name":"ci","scope":["rest","read:rest","mcp"],"expires_in":2592000}`. Provide at least one supported scope, each at most once. `expires_in` is the lifetime in seconds, from 60 to 31536000 (one year). The response carries the token once, under `token`, with `Cache-Control: no-store`. It is not shown again and cannot be recovered.
- `GET /api/v1/tokens` lists the caller's live tokens: `id`, `name`, `scope`, `expires_at` and `created_at`.
- `DELETE /api/v1/tokens/{id}` revokes one of the caller's tokens.

A token is `heph_` followed by 43 characters: 256 random bits in base64. The `api_tokens` table keeps the SHA-256 hash of a token with its tenant, name, scope, expiry and revocation time. The token itself is never stored. The prefix tells a token from other credentials once one leaks into a log or a repository.

Each token belongs to the tenant that issued it. No other tenant and no administrator lists or revokes it: another tenant's token answers `404 NOT_FOUND`, the same as a missing, expired or already revoked token. Token routes read and write the persistent store alone, so they require neither an active tenant nor cluster access. A mutation made with a browser session holds to the same-origin rule. Creation and revocation are audited as `token.create` and `token.revoke`, by token ID, name and scope.

Send the token in the `Authorization: Bearer` header. The server checks the token and its tenant on every request, including each remote MCP request. The tenant must be active and the operation must pass the existing group and resource authorization checks. An expired or revoked token fails the next authentication, including for an already connected MCP client. Work admitted before revocation can finish.

`rest` grants the REST operations in the server's allowlist, and `read:rest` grants its GET and HEAD subset. `mcp` grants the remote MCP tools in its allowlist, including workload submission and cancellation. PATs cannot manage tokens or group membership, invoke platform administration, or open DevPod interactive shell and app proxy sessions; by deliberate policy a `rest` token may run non-interactive DevPod commands (`POST /devpods/{name}/exec`, `sync`) and presign data transfers, and an `mcp` token may call `exec_in_devpod` and `list_secrets` (metadata only). New routes and tools require explicit inclusion. For repository authentication, pass the repository credential separately using `X-Heph-Git-Token`.

---

## 8. `heph` CLI & stdio MCP Server Contract

### 8.1 CLI Subcommands
- `heph login --server <url>` — OAuth2 PKCE login with auto-discovered OIDC settings
- `heph whoami` — Verify identity and trigger tenant onboarding
- `heph flavors` / `heph datasets` / `heph quota` — Inspect cluster catalog and queue status
- `heph run --flavor <f> --image <img> [--replicas N] [--dataset d] [--dirty] -- <cmd...>` — Submit current Git repository
- `heph run --dev studio [--profile train] -- <cmd...>` — Upload the current directory to a DevPod and stream the command there instead of submitting
- `heph ps` / `heph logs <name> [-f] [--pod <p>] [--tail 200]` / `heph cancel <name>`
- `heph dev create --name studio --flavor cpu-small --image pytorch-cpu --port 8888` / `heph dev ls` / `heph dev shell studio` / `heph dev exec --sync studio -- <cmd...>` / `heph dev port-forward studio 8888:8888` / `heph dev delete studio`
- `heph workflow submit --manifest pipeline.yaml --flavor cpu-small` (or `--spec request.json`) / `heph workflow ps` / `heph workflow get <name>` / `heph workflow logs <name> --node train -f` / `heph workflow cancel <name>` / `heph workflow delete <name>`
- `heph usage` — Show active workload counts, quota, cohort, and configured isolation profiles
- `heph mcp` — Start the stdio MCP server

### 8.2 MCP Tools (`heph mcp`)

| Tool | Description | Key Parameters |
| --- | --- | --- |
| `get_quota` | Inspect queue quotas, active usage, and pending workloads | none |
| `list_flavors` | List available CPU / HAMi vGPU / exclusive GPU profiles | none |
| `list_datasets` | List authorized read-only datasets | none |
| `submit_job` | Submit a local Git repo (auto-detecting remote, HEAD, optional diff) as a `Job` | `working_dir`, `flavor`, `image`, `command`, `replicas?`, `datasets?`, `include_dirty_diff?`, `name?`, `env?` |
| `list_jobs` | List user jobs and admission/running states | `limit?` |
| `get_job` | Inspect job Pods, exit status, and Kueue admission condition | `name` |
| `get_job_logs` | Fetch recent logs for diagnostics (OOM, NCCL/gloo, dependency errors) | `name`, `pod?`, `tail_lines?` |
| `cancel_job` | Cancel and delete a job | `name` |
| `create_devpod`, `list_devpods`, `get_devpod`, `delete_devpod` | Create and manage interactive development environments | `flavor`, `image`, `name?`, `ports?` on create. `name` on get and delete. |
| `update_devpod`, `stop_devpod`, `start_devpod`, `wait_for_devpod` | Retune a DevPod, stop or resume it, and wait for it to settle | `ports?` (omit keeps, empty clears, no restart) and `flavor` (restarts) on update. `name` on the rest. |
| `submit_workflow`, `list_workflows`, `get_workflow`, `cancel_workflow`, `delete_workflow` | Submit and manage Argo pipelines | `manifest_yaml`, `steps`, or `dag` on submit. `name` on get, cancel, and delete. |
| `get_workflow_logs` | Read recent logs from workflow nodes | `name`, `node?`, `tail_lines?` |
| `get_usage` | Inspect active workloads and mapped quota | none |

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

## 9. Phase 4 Architecture: Multi-IdP OAuth BFF, Embedded Web Dashboard & HAMi-Aware Billing

Phase 4 adds a single-binary operations and self-service Web Console plus a production-ready metering and credit billing engine, adopting proven patterns from Coder (embedded SPA + cookie-isolated workspace app proxy), Sealos (idempotent 1-minute metering loop + append-only ledger + arrears state machine), and HAMi/Kueue (fractional vGPU accounting).

### 9.1 Authentication vs. Tenant Governance (Multi-IdP Ready)

Next-Hephaestus strictly separates **Authentication** (identity verification) from **Authorization** (compute tenant governance):

- **Recommended Identity Topology**: External corporate IdPs (Keycloak, Okta, LDAP, GitHub, Feishu, etc.) attach to Gitea as external Authentication Sources, while Gitea remains the OIDC broker and Git server for Next-Hephaestus. Private Git repo cloning continues working without token exchange glue.
- **Immutable Tenant Anchor (`tenants` table)**:
  - Keyed by `(issuer, subject)` so display-name or email changes in an external IdP never orphan a tenant's Kubernetes namespace (`u-<slug>`) or JuiceFS `workspace-pvc`.
  - Tracks platform governance fields:
    - `status`: `active` | `pending_approval` | `suspended` (controlled by `tenant.auto_approve`, preventing arbitrary SSO users from consuming GPU quota before admin approval).
    - `role`: `admin` | `member` (bootstrapped via configured `auth.admin_usernames` / `auth.admin_groups` and editable by admins).
    - Optional per-tenant overrides: `cluster_queue`, `cohort`, `allowed_datasets`, `isolation_profile`, and pre-provisioned records matched on first SSO sign-in.
- **Pluggable User Directory Adapter (`internal/directory/`)**:
  - When a built-in Gitea Admin Token is configured, the control plane inspects each Gitea user's `source_id`:
    - **Local users (`source_id == 0`)**: Admins can create, reset password, toggle active state, and delete directly from the Web Dashboard.
    - **External IdP users (`source_id != 0`)**: Displayed as `External SSO`; password and identity deletion remain in the external IdP while the Dashboard governs approval, suspension, quotas, datasets, and roles, with a direct link to Gitea's Authentication Sources page.
  - When no Gitea Admin Token is configured (generic OIDC mode), the Dashboard operates purely over the `tenants` table.

### 9.2 Persistent Storage (`internal/store/`)

- Single relational store supporting:
  - **SQLite** (default, pure-Go `modernc.org/sqlite` — zero CGO so cross-compiled static Linux binaries remain trivial).
  - **PostgreSQL** (`pgx/v5`, configured via `storage.driver: postgres` + `storage.dsn` for HA multi-replica production deployments).
- Core tables (managed by idempotent startup SQL migrations):
  - `tenants` — `(issuer, subject)` identity anchor, `namespace`, `username`, `email`, `auth_source`, `status`, `role`, quota/dataset overrides, `billing_state`, `warning_since`, `balance_micros`.
  - `sessions` — salted SHA-256 hashed browser session tokens, `(issuer, subject)`, encrypted/scoped metadata, `expires_at`.
  - `api_tokens` — API tokens by the SHA-256 hash of the token, with `tenant_id`, `name`, `scope_json`, `expires_at` and `revoked_at`. The token itself is never stored.
  - `usage_buckets` — idempotent metering buckets keyed by `(workload_uid, bucket_start)` storing tenant, namespace, workload kind/name, flavor, CPU millis, memory MiB, HAMi vGPU fraction (`0..N`), storage GiB, and billed `cost_micros`.
  - `ledger_entries` — append-only financial ledger (`id`, `tenant_id`, `entry_type`: `topup|grant|charge|refund|adjustment`, `amount_micros`, `balance_after_micros`, `reference_id`, `note`, `created_by`, `created_at`).
  - `billing_orders` — payment-gateway-agnostic top-up/voucher orders (`id`, `tenant_id`, `provider`, `external_id`, `amount_micros`, `status`: `pending|paid|failed|refunded`, `created_at`, `paid_at`).
  - `audit_logs` — administrative and workload mutation audit trail (`actor`, `action`, `target`, `detail_json`, `created_at`).

### 9.3 Web BFF OAuth2 Sessions & DevPod Proxy Isolation

- **Browser Login (`/auth/login`, `/auth/callback`, `/auth/logout`)**:
  - Performs server-side OAuth2 Authorization Code + PKCE against the configured OIDC issuer (Gitea) and issues an `HttpOnly`, `SameSite=Lax` (and `Secure` on HTTPS) session cookie `heph_session` whose SHA-256 hash is stored in `sessions`.
  - Existing CLI/MCP clients continue using `Authorization: Bearer <jwt>` unchanged; the auth middleware transparently accepts either Bearer JWT or valid `heph_session` cookie (with CSRF `Origin`/`Sec-Fetch-Site` validation on cookie-authenticated mutations).
- **DevPod Proxy Cookie Isolation (Coder Pattern)**:
  - Before forwarding any HTTP or WebSocket request to a DevPod port (`/api/v1/devpods/{name}/proxy/{port}/...` or wildcard subdomain host), the proxy **strips** `heph_session`, `heph_app_token`, and `Authorization` headers so code inside the DevPod cannot steal control-plane credentials.
  - When `web.proxy_wildcard_domain` is configured (e.g., `*.apps.hephaestus.example.com`), DevPod apps resolve on isolated per-app origins (`<port>--<devpod>--<user>.apps...`) authenticated via a short-lived HMAC-signed app cookie (`heph_app_token`) issued by `/auth/app-redirect` after verifying the primary `heph_session` and tenant ownership.
  - When no wildcard domain is configured (local/k3s dev), path-based proxying accepts `heph_session` while still stripping all auth cookies/headers upstream.

### 9.4 HAMi-Aware Metering & Credit Billing Engine (`internal/billing/`)

- **1-Minute Idempotent Metering Loop**:
  - Runs on a 1-minute ticker inside `hephaestus-server`, scanning running `next-hephaestus`-managed Pods across `u-*` namespaces.
  - **HAMi Fractional vGPU Accounting**: Because standard whole-GPU tools overbill fractional HAMi Pods (`nvidia.com/gpu: 1` with `nvidia.com/gpucores: 25`), Next-Hephaestus computes effective GPU share per container directly from HAMi resource requests:
    - `mem_fraction = gpumem / card_memory_mib` (configured per flavor or card profile)
    - `core_fraction = gpucores / 100`
    - `effective_vgpu = max(mem_fraction, core_fraction)` (or `nvidia.com/gpu` when exclusive).
  - Writes one row per `(workload_uid, bucket_start)` with `ON CONFLICT DO NOTHING` — restarts never double-bill.
  - Optionally scrapes HAMi Prometheus endpoints (`hami-scheduler` allocation + `hami-device-plugin` real utilization) to surface Allocation vs. Actual Utilization in the Admin GPU view.
- **Pricing Model (Integer Micro-Credits)**:
  - All monetary values use `int64` micro-units (`1,000,000 = 1.00` currency unit / credit) to eliminate floating-point rounding drift.
  - **Flavor-first pricing**: uses the flavor's `hourly_rate_micros` if configured; otherwise falls back to configurable per-unit rates (`cpu_core_hour_micros`, `memory_gib_hour_micros`, `gpu_hour_micros`, `storage_gib_day_micros`).
- **Dual Billing Modes**:
  - **`showback` (default for internal teams)**: meters usage, computes cost attribution, generates per-tenant/team reports and CSV exports, never blocks workloads.
  - **`prepaid` (for external multi-tenant clusters)**: deducts accrued bucket charges into `ledger_entries` and drives a 3-state arrears machine:
    1. `normal` (`balance >= 0`)
    2. `warning` (`balance < 0` within `grace_period_minutes`) — displays warning banner; blocks new submissions if configured.
    3. `suspended` (`balance < 0` past grace period) — rejects new Job/DevPod/Workflow submissions (`402 PAYMENT_REQUIRED`) and scales running DevPods to `0` replicas (preserving JuiceFS `/workspace` data). Any top-up or admin grant restoring `balance >= 0` immediately transitions the tenant back to `normal`.
- **Payment Decoupling**:
  - Supports admin credit grants/adjustments, redeemable voucher/top-up orders, and a signed generic webhook endpoint (`POST /api/v1/billing/webhooks/{provider}`) so Stripe, Alipay, or WeChat Pay adapters plug in without touching the billing ledger.

### 9.5 Embedded Minimalist Web Dashboard (`web/` + `internal/webui/`)

- **Frontend Stack**: Vite + React 19 + TypeScript (strict) + Tailwind CSS v4 + **shadcn/ui** (`https://ui.shadcn.com/`, Radix UI primitives + `lucide-react`) + `@xterm/xterm` (`xterm.js`) for in-browser DevPod terminals.
- **Single-Binary Embedding**: Compiled static output (`web/dist/`) is embedded into `hephaestus-server` via Go `//go:embed`, served at `/` with SPA history fallback (leaving `/api/*`, `/auth/*`, and `/healthz` to Go handlers).
- **Minimalist Information Architecture** (no marketing copy or verbose descriptions):
  - **User Workspace**:
    - *Overview*: tenant namespace, Kueue quota gauges, credit balance / monthly spend, active workload counts.
    - *Jobs*: table of `Job` rows (one JobSet-backed kind), status & Kueue admission badges, log drawer (SSE live tail), cancel action.
    - *DevPods*: create/delete DevPods, one-click **Web Terminal** (`xterm.js` over `/api/v1/devpods/{name}/exec`), one-click **TensorBoard / Jupyter Proxy** links (cookie-authenticated).
    - *Workflows*: Argo Workflows list, visual DAG node status graph, per-node log viewer, delete action.
    - *Billing*: current balance, usage breakdown by workload/flavor, append-only ledger history, CSV export.
  - **Admin Console** (visible only to `role == admin`):
    - *Users & Tenants*: unified directory showing `Local` vs `External SSO` users, create/reset/delete local Gitea users, approve/suspend SSO tenants, assign `role`, `cluster_queue`/`cohort`, `datasets`, quick link to Gitea Authentication Sources.
    - *Cluster & GPUs*: node readiness/taints/allocatable resources, HAMi vGPU allocation vs. real utilization (when metrics configured), Kueue `ClusterQueue` / `LocalQueue` pending & admitted workloads.
    - *Billing & Rate Card*: active billing mode (`showback`/`prepaid`), rate card overview, grant/top-up tenant credits, global usage & revenue summary, CSV export.
    - *Audit Log*: filterable admin and tenant mutation history.
- **Natural Units in Forms**: The API keeps its exact values and the forms speak in units people read.
  - A rate is typed as a decimal amount per hour with at most six decimal places and sent as integer `micros`. The stored `micros` come back as the same amount.
  - A CPU size, a memory size and a volume size are a number with a unit (cores or millicores; MiB, GiB or TiB) and are sent as a Kubernetes quantity. A saved quantity is shown with the unit it was saved in.
  - A flavor's `node_selector` and `tolerations` are edited as label and toleration rows instead of JSON, in the same advanced section.
  - A ClusterQueue, a cohort, an isolation profile or a StorageClass is picked from what the server lists (`/api/v1/admin/options`, `/api/v1/storage-classes`), and the server checks the submitted value again. A saved value the server no longer lists stays selectable and is marked, so an existing binding or profile still reads as it was saved.

### 9.6 Phase 4 Control Plane API Additions

| Method | Path | Role | Description |
| --- | --- | --- | --- |
| `GET` | `/auth/login` | Public | Initiate OAuth2 PKCE browser sign-in |
| `GET` | `/auth/callback` | Public | Exchange code, upsert tenant, set `heph_session` cookie |
| `POST` | `/auth/logout` | User | Revoke session and clear cookie |
| `GET` | `/auth/app-redirect` | User | Issue scoped `heph_app_token` cookie for wildcard DevPod proxy |
| `GET` | `/api/v1/billing/summary` | User | Balance, billing mode/state, current period spend, breakdown |
| `GET` | `/api/v1/billing/ledger` | User | Paginated ledger entries |
| `GET` | `/api/v1/billing/usage` | User | Detailed usage buckets (`from`, `to`, `format=json\|csv`) or daily totals (`aggregate=daily` with JSON) |
| `POST` | `/api/v1/billing/webhooks/{provider}` | Signed | Idempotent external payment settlement callback |
| `GET` | `/api/v1/admin/tenants` | Admin | Merged list of platform tenants + Gitea directory (`Local` / `External SSO`) |
| `POST` | `/api/v1/admin/users` | Admin | Create local Gitea user + pre-provision tenant |
| `PATCH` | `/api/v1/admin/tenants/{id}` | Admin | Approve/suspend tenant, update role, storage limits, or restrict the tenant to an isolation profile listed by `/api/v1/admin/options` |
| `DELETE` | `/api/v1/admin/users/{username}` | Admin | Delete local Gitea user (`source_id == 0` only) |
| `GET` | `/api/v1/admin/cluster` | Admin | Node resources, taints, HAMi vGPU metrics, Kueue queues |
| `GET` | `/api/v1/admin/billing/summary` | Admin | Cluster-wide billing totals, per-tenant breakdown, CSV export |
| `POST` | `/api/v1/admin/billing/credits` | Admin | Grant, top up, or adjust a tenant's credit balance |
| `GET` | `/api/v1/admin/audit` | Admin | Paginated audit log |

Billing usage defaults to the current UTC month through the time of the request. Optional RFC3339 bounds include `from` and exclude `to`. With `aggregate=daily`, JSON contains a `daily` array sorted by UTC midnight. Each point has `day`, `cost_micros`, and `gpu_hours` and totals only the usage within the requested bounds. CSV always exports detailed buckets.

---

## 10. Phase 5–7 Architecture: Storage Framework, Agentic-Native Compute Loop & Custom Codeg Integration

### 10.1 Product Principles & Explicit Non-Goals

- **Agentic-Native First**: `MCP` + `heph` CLI (`--json`) + customized **Codeg** (`Bayes-Cluster/codeg`, desktop + stock upstream `codeg-ios`/`codeg-android` mobile compatibility) are the primary interfaces. The embedded Web Dashboard remains strictly an **Admin Console + minimal read-only visibility surface** (no new heavy Web creation forms).
- **Batteries-Included, Pluggable Storage Framework**: Just as Next-Hephaestus ships built-in Gitea while supporting external OIDC/Git, it ships built-in S3 object storage (**RustFS**, Apache 2.0) while supporting any external S3/OSS/R2/SeaweedFS/Ceph RGW endpoint and any Kubernetes `StorageClass` (`RWO` or `RWX`).
- **Zero Duplication of IM Push Channels**: Instead of building a separate WeChat/Feishu/Telegram push stack in `hephaestus-server`, the control plane emits persisted, deduplicated platform events (`GET /api/v1/events` + SSE `/api/v1/events/stream`) that customized **Codeg** subscribes to and relays through Codeg's existing `chat_channel` backends (`weixin`, `lark`, `telegram`) and desktop notifications.
- **Deferred Scope**: Model Serving, Team/Org multi-level hierarchies, and per-GB storage metering/billing (Phase 5 enforces self-service storage via Kubernetes `ResourceQuota` + `StorageClass` allowlists instead).

### 10.2 StorageClass-Agnostic Four-Tier Storage & Self-Service Volumes (Phase 5)

| Tier | Lifecycle | Backing Implementation | User Self-Service | Primary Use |
| :--- | :--- | :--- | :--- | :--- |
| **Default `/workspace`** | Persistent | Any K8s `StorageClass` PVC (managed per tenant) | Read/write (non-deletable) | Daily code, dev environment state |
| **User Volumes (`vol:<name>`)** | Persistent | Tenant-namespace K8s PVC (`hephaestus.dev/managed-by=user-volume`) | `heph volume create/list/resize/delete` | Project disks, HF caches, multi-job RWX pools |
| **Object Storage (`s3://...`)** | Persistent | Built-in **RustFS** (`deploy/base/object-storage/`) or external S3 | `heph data ls/put/get/rm/du/export` | Large datasets, checkpoints, local↔cluster transfer |
| **Fast Ephemeral (`/dev/shm`, `/scratch`)** | Pod-ephemeral | `emptyDir: Memory` & bounded node-local `emptyDir` | Declared per workload (capped by flavor/config) | PyTorch DataLoader SHM, high-IOPS local scratch |

Key contracts and guardrails:
1. **No JuiceFS Hardcoding**: Replace JuiceFS-specific config/reconciler fields (`JuiceFSSubdir`, static CSI assumptions) with generic `StorageClass` / `Volume` abstractions while keeping optional CSI mount options extensible.
2. **`/workspace` RWO/RWX Contract**: DevPods mount `/workspace` by default; batch `Job`, `PyTorchJob`, and `Argo Workflow` submissions support `mount_workspace: false` to avoid stalling on `RWO` storage across nodes/replicas. Cross-node multi-replica mounts require `RWX`, and bound PVCs are never mutated in place.
3. **StorageClass Allowlist & `ResourceQuota`**: Admins declare allowed user `StorageClass` profiles (`access_modes`, `allow_expansion`). Tenant namespaces enforce K8s `ResourceQuota` (`requests.storage` and `persistentvolumeclaims`) with global defaults and per-tenant overrides. Volume deletion fails fast if referenced by any active or suspended workload.
4. **Immutable `tenant.ID` S3 Isolation & External SigV4**: Built-in/external S3 tenant prefixes are keyed strictly by immutable `tenant.ID` (`tenants/<tenant.ID>/...`), never mutable `username`. Tenant `NetworkPolicy` grants narrow egress only to the built-in RustFS service port. Presigned URLs for direct client↔S3 transfers are signed against the client-reachable external `public_endpoint` so SigV4 `Host` verification succeeds.
5. **Secrets Vault & Unified `--mount`**: Tenant Secrets (`heph secret set/list/delete`) live as labeled K8s Secrets in the tenant namespace and inject via `envFrom`/`secretKeyRef`; MCP exposes metadata-only `list_secrets` (never plaintext secret values). Workloads accept unified mounts (`vol:<name>:/path[:ro]`, `dataset:<name>:/path:ro`, `s3://<path>:/path:ro`, `ext-s3://<source>/<path>:/path:ro`). Reliable output write-back uses explicit durable exports (`POST /api/v1/exports` / `heph data export`, retriable and DB-tracked), while pod-exit sync is explicitly best-effort due to the 5s termination grace window.
6. **Multi-InitContainer Workflow Fix**: Argo Workflow rendering cleanly composes multiple init containers (e.g., Git clone + S3 prefetch) and aggregates template volumes without overwriting prior entries.

### 10.3 Agentic-Native Compute Loop, Wake Policy & Dynamic Governance (Phase 6)

1. **Three-State DevPod Stop/Wake Machine (Fixes Billing Wake Bypass)**:
   - Stop reasons are explicitly partitioned into `idle`, `manual`, `max_runtime`, and `billing_hold`.
   - Auto-wake on exec/proxy is permitted **only** when stopped for `idle`. `manual` and `max_runtime` require explicit `start`; `billing_hold` blocks all wake, exec, proxy, start, and resize paths until credit recovery.
   - Adds `stop`, `start`, and `resize` (flavor swap preserving `/workspace` and mounted volumes) across API, CLI, and MCP.
2. **Non-TTY `exec_in_devpod`**:
   - Separate from interactive TTY WebSocket (`internal/proxy/interactive.go`), provides non-TTY `argv` command execution returning structured `{stdout, stderr, exit_code, truncated, timed_out}` with strict timeout and byte caps for LLM safety.
3. **Metrics-Aware Idle Reaper, `heph sync`, Profiles & Remote `/mcp`**:
   - Collects real CPU/RAM (and GPU/HAMi/DCGM when available) metrics for workload inspection and idle detection. Missing or failed metric scrapes **never** trigger idle reaping.
   - `heph sync <devpod> [dir] [--watch]` streams `.gitignore`-aware incremental changes from local workspace into `/workspace` (keeping local Git diff extraction strictly client-side).
   - `heph.yaml` / named Profiles package common flavor/image/mount/secret presets.
   - A profile's `setup` runs once via non-interactive exec after `heph dev create` brings up a DevPod (a failed setup is reported and the DevPod is kept for inspection), and its `run` is the `/bin/sh -c` command submitted by `heph run` unless an explicit command follows `--`. Jobs do not run `setup`.
   - `heph dev exec --sync <name> -- <cmd>` uploads the current directory to the working directory (`-w`, default `/workspace`) before the command, and `heph run --dev <name>` does the same for a profile's `run`, streaming its output instead of submitting a Job. Flags that describe a Job are rejected with `--dev`. The DevPod dashboard detail offers the sync command for copying.
   - Control plane exposes Streamable HTTP `/mcp` authenticated via resource-scoped OAuth Bearer tokens alongside local stdio `heph mcp`.
4. **Versioned Dynamic Catalog & Deduplicated Event Stream**:
   - Images, Flavors, and Rate Cards can be managed dynamically in the persistent store (YAML config remains bootstrap seed/fallback). Pricing changes create immutable rate versions; workloads pin their rate version ID at admission and `resize` so live price edits never drift in-flight billing.
   - `platform_events` records deduplicated state-transition events (job succeeded/failed, workflow failed, DevPod idle-stopped, idle-deleted, and max-runtime, billing warning/suspended) with monotonic cursor IDs, served via `GET /api/v1/events?after=<id>` and SSE `GET /api/v1/events/stream`.

### 10.4 Custom Codeg Integration, Mobile Compatibility & Production GPU Readiness (Phase 7)

1. **SRN Replacement & Minimal Upstream Diff (`Bayes-Cluster/codeg`)**:
   - Replaces upstream Codeg's bottom-left SRN account entry with **Hephaestus Account** (login/logout, active cluster, balance, quotas, profiles) via an isolated module and thin UI mount points to minimize rebase/merge conflicts with `spacering-net/codeg`.
   - Unifies `$XDG_CONFIG_HOME` credential storage and OAuth refresh token flow between `codeg` and `heph`. Codeg Web mode Hephaestus login is scoped to single-owner self-hosted deployments.
   - Adds `HephaestusEventBridge` subscribing to `/api/v1/events/stream` with persisted cursor state and forwarding notifications directly through Codeg's existing desktop notifications and `chat_channel` backends (`weixin`, `lark`, `telegram`).
2. **Stock Mobile App Compatibility & Fork Release Pipeline**:
   - Preserves `src-tauri/src/web/router.rs` HTTP/WebSocket contracts with regression tests so stock `codeg-ios` and `codeg-android` clients continue controlling customized desktop/`codeg-server` instances seamlessly.
   - Repoints `src-tauri/tauri.conf.json` updater away from `spacering-net/codeg` to `Bayes-Cluster/codeg` releases (or disables auto-update until fork signing keys are configured).
3. **Production GPU Cluster Acceptance**:
   - Ships the `values-prod-gpu.yaml` scenario (HTTPS/TLS Ingress, wildcard proxy, external/built-in S3, PostgreSQL, Prometheus/DCGM, HAMi vGPU + whole-GPU flavors, StorageClass allowlists) and `scripts/verify-prod-gpu.sh` (supporting `--cpu-only` on dev k3s and full HAMi vGPU + NCCL PyTorchJob + billing + event-bridge verification on production K8s 1.33 GPU clusters).

---

---

## 11. Phase 8 Architecture: Full Kubeflow Decoupling (`JobSet`), CNI-Agnostic In-Cluster Git & Rendered `heph` CLI

Phase 8 removes the last Kubeflow dependency (`PyTorchJob` / `training-operator`), makes managed Gitea cloning reliable across any CNI, and elevates `heph` from raw JSON dumps to a polished, human-first terminal interface.

### 11.1 Distributed Workloads via Kubernetes SIG `JobSet` (Zero Kubeflow)

> History of the Phase 8 migration; the current model submits every job as one
> JobSet-backed `Job` kind without the user-facing `kind: "jobset"` split and
> without `spec.coordinator` (the server injects `MASTER_ADDR` itself).

- Replace `kubeflow.org/v1` `PyTorchJob` with Kubernetes SIG-Apps **`jobset.x-k8s.io/v1alpha2` `JobSet`** (`kind: "jobset"`).
- **Zero backward compatibility**: remove `KindPyTorch`, `--workers`, `kubeflow.org/pytorchjobs` RBAC, and `training-operator` prerequisites from API, CLI, MCP, overlays, and acceptance scripts.
- **Unified replica model**: `replicas` (`--replicas N`, default `1`) creates a single `replicatedJob: worker` with `completionMode: Indexed`, `parallelism: N`, `completions: N`, `spec.suspend: true` (for native Kueue Gang Scheduling via `kueue.x-k8s.io/queue-name`), `network.enableDNSHostnames: true`, `network.publishNotReadyAddresses: true`, and `coordinator: {replicatedJob: worker, jobIndex: 0, podIndex: 0}`.
- **Framework-agnostic container & env contract**:
  - Main container name is `workload` across `Job`, `JobSet`, and `DevPod`.
  - Every `JobSet` Pod receives standard distributed env vars via Downward API:
    - `WORLD_SIZE`, `NNODES` = `N`
    - `RANK`, `NODE_RANK` = `metadata.annotations['batch.kubernetes.io/job-completion-index']` (`0..N-1`)
    - `MASTER_ADDR` = `<name>-worker-0-0.<name>.<ns>.svc.cluster.local` (`127.0.0.1` for one replica, with DNS hostnames off)
    - `MASTER_PORT` = `29500`
  - Works identically for PyTorch (`torchrun`), JAX (`jax.distributed.initialize`), DeepSpeed, Megatron-LM, MPI, and arbitrary multi-node scripts.

### 11.2 CNI-Agnostic Networking & Managed Gitea In-Cluster Cloning

- The framework depends **only** on standard Kubernetes `networking.k8s.io/v1` `NetworkPolicy` and standard `Ingress` (never Cilium/Calico/Istio CRDs).
- To eliminate Ingress VIP hairpinning failures under Cilium, Calico, MetalLB, or cloud load balancers, managed Gitea configures an explicit **in-cluster clone endpoint** (e.g., `http://gitea.hephaestus-system.svc.cluster.local:3000` in dev, TLS-enabled internal Service in prod) alongside its `service_namespace`, `service_pod_labels`, and `service_port`:
  - `internal/tenant/network.go` automatically adds a narrow tenant `NetworkPolicy` egress rule to the managed Gitea Service Pods and port .
  - Users keep the public Gitea URL as their local Git `origin`; on `Job`, `JobSet`, and `Workflow` submission, the server validates the public origin, maps it to the internal clone endpoint, and binds OAuth private-repo token forwarding strictly to the authorized managed Gitea route (with `http.followRedirects=false` and init-only Secret mount).

### 11.3 Machine0-Style Rendered `heph` CLI & Global `--json`

- Promote `--json` to a **global persistent flag** on the root `heph` command so scripts, CI (`scripts/verify-prod-gpu.sh`), and automation can request raw JSON on any subcommand.
- Render all default outputs cleanly for humans using `github.com/charmbracelet/lipgloss` (automatic TTY color profile + `NO_COLOR` support, clean plain-text fallback when piped):
  - **Tables** for list commands (`flavors`, `images`, `datasets`, `ps`, `dev ls`, `volume list`, `secret list`, `data ls`, `data exports`, `data source list`, `workflow ls`, `events`) with aligned columns, colored status badges, human-formatted prices (`$0.07/hr`), sizes (`20 GiB`), relative timestamps, and clean empty-state messages.
  - **Key-value summary cards** for detail & mutation commands (`whoami`, `billing`, `quota`, `usage`, `workflow get`, `run`, `dev create/stop/start/resize`, `volume create/resize`, `secret set`, `data export`).
- Ensure every subcommand (`dev create`, `workflow submit`, `data source add`, etc.) has concise, accurate `--help` descriptions.

---

---

## 12. Phase 9 Architecture: Self-Hosted CLI UX, Per-DevPod Idle Policy & Zero-Friction Agent Onboarding

Phase 9 refines day-to-day CLI ergonomics for self-hosted deployments, promotes DevPod idle governance from a static creation-only default to an explicit per-DevPod lifecycle policy, and removes manual setup friction for local coding agents.

### 12.1 Self-Hosted Login, User Config & Domain-Grouped CLI

- **Self-Hosted `heph login [url]` & `heph logout`**:
  - `heph login` accepts an optional positional `[url]` argument (precedence: positional arg → `--server` → `HEPH_SERVER` → saved config `server` → saved credentials `server_url`).
  - When invoked without a URL in an interactive TTY, `heph login` prompts for the server URL (showing any previously saved URL as default, and defaulting bare hostnames to `https://` while preserving explicit `http://`). Non-TTY invocations without a URL fail fast with actionable usage text.
  - On success, `heph login` persists the server URL, prints an identity summary card (or JSON with `--json`), and pairs with `heph logout` to remove local credentials cleanly.
- **Persistent User Defaults (`heph config get / set / unset`)**:
  - Stores user-level defaults (`server`, `default_flavor`, `default_image`) at `$XDG_CONFIG_HOME/next-hephaestus/config.yaml` (precedence: CLI flags > `heph.yaml` launch profile > user config > server defaults).
- **Machine0-Inspired Information Hierarchy**:
  - Root `heph --help` groups subcommands by workflow domain (`Core Workloads`, `Interactive Dev`, `Storage & Data`, `Pipelines & Secrets`, `Agent & Account`, `Configuration`) with concise usage examples.
  - Lip Gloss rendering adds thin box-framed tables, estimated monthly pricing (`~$/month`) on `heph flavors`, `--` empty placeholders, actionable empty-state hints (suggesting the next command), and a strictly TTY-only progress indicator (never emitted in pipes or `--json`).

### 12.2 Explicit Per-DevPod Idle Policy & Live Inspection

- **Explicit `on_idle` Policy (`stop` | `delete` | `off`)**:
  - Extends `CreateDevPodRequest` and `PATCH /api/v1/devpods/{name}` (`UpdateDevPodRequest`) so users can explicitly enable (`--on-idle stop --idle-timeout-minutes N`) or disable (`--on-idle off`) idle auto-stop at creation time or on an existing DevPod without `0` silently falling back to the server default.
  - The existing metrics-aware idle reaper (`internal/k8s/devpod_reaper.go`) skips DevPods marked `on_idle=off`, stops idle DevPods marked `on_idle=stop` after `idle_timeout_minutes` while preserving `/workspace` and emitting `devpod.idle_stopped`, and deletes idle DevPods marked `on_idle=delete`. An idle deletion is committed by a stop: under the resource version the reaper decided on, the Deployment is scaled to zero with the stop reason `idle_deleted` and a pending `devpod.idle_deleted`, which takes the DevPod from its user at once. The marker on the Deployment is the durable record of the event: whichever replica leads writes it next and only then garbage-collects the stopped Deployment, by its instance UID. Deletion retains `/workspace`. A concurrent update that wins against the guard leaves the DevPod untouched and records nothing, so the event never describes a DevPod that survived. A removal before the stop is never reported as the idle deletion; one after it is only the garbage collection of a deletion the stop already established. Until the collection the DevPod is not served: nothing lists, wakes or changes it, and its name stays taken. An explicit removal is pinned to the instance and the version it read, so it cannot overtake a stop landing in between; on a DevPod the reaper has already stopped it writes the owed event first, and is refused while the store cannot take it. An unavailable store therefore leaves the event and the collection pending on the Deployment instead of losing either; only a Deployment removed from outside the API before its event is written takes the event with it. An instance is stopped for deletion once, so a repeated write does not duplicate the event.
- **Maximum Runtime (`max_runtime_minutes`)**:
  - `CreateDevPodRequest` and `UpdateDevPodRequest` accept `max_runtime_minutes`; `0` resolves to the platform default `server.devpod_max_runtime_minutes`, and the result is capped by `server.devpod_max_runtime_limit_minutes`. Both are administrator runtime settings. A resolved value of `0` means unlimited.
  - The limit is measured from `started_at`, which is set at creation and at every start (explicit `start` or idle auto-wake), so stopped time does not count. The reaper enforces it before the idle check regardless of activity, metrics, or idle policy, then stops the Deployment with `stop_reason: max_runtime` and emits `devpod.max_runtime_stopped`.
  - `on_idle` and `max_runtime_minutes` are available on `heph dev create`/`heph dev update` (`--max-runtime` aliases `--max-runtime-minutes`), `heph.yaml` profiles, MCP `create_devpod`/`update_devpod`, and the dashboard create/edit dialogs. The dashboard lists idle and runtime countdowns and stop-reason badges.
- **DevPod Detail & Update Commands**:
  - Adds `heph dev get <name>` (with optional `--show-metrics` surfacing live CPU/memory/GPU telemetry from `/api/v1/devpods/{name}/metrics`) and `heph dev update <name>` (`--flavor`, `--on-idle`, `--idle-timeout-minutes`, `--max-runtime-minutes`), which carries every DevPod update through the same `PATCH` endpoint.
  - Exposes `update_devpod` (and `on_idle` on `create_devpod`) over MCP.

### 12.3 Zero-Friction Agent Onboarding (`heph skills` & RFC 9728 Remote `/mcp`)

- **Embedded Skill Distribution (`heph skills install / uninstall`)**:
  - Embeds `skills/next-hephaestus/SKILL.md` directly into the `heph` binary via `go:embed` (single source of truth).
  - Installs or removes the skill into local coding-agent directories on the user's workstation (`claude-code`: `~/.claude/skills/next-hephaestus/SKILL.md`, `codex`: `~/.codex/skills/next-hephaestus/SKILL.md`, `gemini`: `~/.gemini/config/skills/next-hephaestus/SKILL.md`) via `-a/--agent` or automatic detection of installed local agents.
- **RFC 9728 Protected Resource Metadata for Remote Streamable HTTP `/mcp`**:
  - Exposes `GET /.well-known/oauth-protected-resource` and `GET /.well-known/oauth-protected-resource/mcp` advertising the protected MCP `resource` URL, `authorization_servers` (from `auth.issuer_url`), and `bearer_methods_supported: ["header"]`.
  - Adds `resource_metadata="<origin>/.well-known/oauth-protected-resource/mcp"` to the `401 WWW-Authenticate` challenge returned by `/mcp`, allowing zero-install MCP clients (`claude mcp add --transport http next-hephaestus https://<server>/mcp`) to discover and run OAuth automatically alongside local stdio `heph mcp`.

---

## 13. Phase 10 Architecture: Minimal Account Portal & `studio-admin` Admin Console

Because interactive coding, job submission, log streaming, and DevPod workflows belong in `heph` CLI, MCP, and Codeg, the embedded Web UI is refactored into a strict **Account Portal + Admin Console** adopting the design system and shell of [`arhamkhnz/next-shadcn-admin-dashboard`](https://github.com/arhamkhnz/next-shadcn-admin-dashboard) (`studio-admin`) directly within the Vite + React 19 + Tailwind v4 + shadcn/ui SPA (`go:embed`, with zero Next.js or demo bloat).

### 13.1 Role-Separated Layouts & Removal of Web Workload IDE

- **Standard User — Minimal Account Portal (No Sidebar)**:
  - Sticky `h-12` blurred top bar with only `Account` and `Billing` tabs, theme toggle, refresh, and sign-out menu; centered single-column content (`max-w-5xl`).
  - **`Account` (`/`)**: 4 KPI `MetricCards` (`Namespace`, `Credit Balance`, `Monthly Spend`, `Active Workloads` count), a **Connect** card with one-click copy commands (`heph login <origin>`, `heph skills install`, remote MCP `<origin>/mcp`), and Kueue quota progress bars.
  - **`Billing` (`/billing`)**: credit balance, monthly spend, billing mode/arrears banner, Flavor × Kind breakdown, paginated ledger, and CSV export.
  - Accessing `/admin/*` as a non-admin resolves safely back to `/`.
- **Administrator — Collapsible Inset `studio-admin` Console**:
  - Uses shadcn `SidebarProvider` + `SidebarInset` (`variant="inset"`, `collapsible="icon"`) with `NavUser` footer and sticky `h-12` blurred header.
  - Defaults on login directly to **`Cluster & GPUs` (`/admin/cluster`)**.
  - Sidebar groups: **Admin** (`Cluster & GPUs`, `Users & Tenants`, `Catalog`, `Billing Admin`, `Audit`) and **My Account** (`Account`, `Billing`).
- **Removed Web Workload Management**:
  - Permanently removes `Jobs`, `DevPods`, and `Workflows` web pages (`web/src/pages/workloads.tsx`), browser `xterm.js` terminal (`terminal-dialog.tsx`), `log-dialog.tsx`, and `@xterm/xterm` / `@xterm/addon-fit` dependencies.
  - All backend REST/SSE/WebSocket workload APIs and cookie-isolated DevPod HTTP proxies (`/api/v1/devpods/{name}/proxy/{port}`) remain unchanged for `heph`, MCP, Codeg, and direct browser access to TensorBoard/Jupyter URLs.

### 13.2 `studio-admin` Design System & Admin Page Polish

- **Design Tokens (`web/src/index.css`)**: OKLCH neutral monochrome palette (`--radius: 0.625rem`, `--sidebar*`, `--chart-1..5`, crisp light/dark surfaces) and `studio-admin` gradient KPI `MetricCards` (`bg-linear-to-t from-primary/5 to-card shadow-xs`, icon badge, `text-3xl tabular-nums`).
- **`Cluster & GPUs`**: top cluster KPI strip (`Ready Nodes`, `Free GPUs` with allocated/unknown/free-memory breakdown, `Queue Workloads`, `Active Tenants`) above a responsive grid of node cards (readiness, roles, taints, CPU/RAM, GPU model, `N of M free`, and one slot per GPU — hollow when free, filled by its reserved share when allocated, dashed when HAMi has no telemetry — with per-device allocation and utilization on hover/focus) and Kueue ClusterQueues.
- **`Users & Tenants`**: search input and status filter toolbar, plus `Balance` and `Billing` columns joined from `/api/v1/admin/billing` alongside approval/suspension, governance editing, local-user CRUD, and Gitea Auth Sources link.
- **`Catalog`**: aligned with `job, devpod, workflow` (zero legacy `pytorch` defaults), displaying computed `$/hr` and `~$/mo` rates on Flavors.
- **`Billing Admin` & `Audit`**: `studio-admin` KPI cards, card-framed tables, and client-side keyword search on `Audit`.

### 13.3 OAuth2 Sign-in and Account Avatars

The sign-in page uses the centered `login-page-01` layout, the console theme switcher, and a single OAuth2 action. The action preserves the current console path through the existing PKCE/OIDC flow.

The `tenant-avatar` migration adds a persistent random seed, locked source, Gitea sync flag, and storage for the first accepted PNG. New tenants get a 128-bit seed at creation. Existing tenants get one on first access. The seed, source, and sync status are exposed on `/api/v1/me` and `/api/v1/admin/tenants`.

On first sign-in, the browser probes Gravatar at 256 px using the SHA-256 of the trimmed, lowercased email and `d=404`. Empty and local `noreply` email addresses skip the probe. An unavailable Gravatar selects the bundled DiceBear Notionists avatar, rendered deterministically from the tenant seed. The browser computes the hash on plain HTTP and HTTPS. Notionists uses no network service. Its package versions are pinned because changes to the generator can change the image for an existing seed.

The dashboard initializes the avatar once in the background. Admin-created local accounts use the same flow when created. `POST /api/v1/me/avatar/init` and `POST /api/v1/admin/tenants/{id}/avatar/init` accept a source and an optional base64 PNG. Notionists requires a PNG on first initialization. The server validates decoded PNGs up to 256 KiB and 512 px per side. When browser canvas export is unavailable for an existing Gravatar, the server attempts a bounded fetch. If that fetch fails, it can lock the source and leave the upload pending. The console serves a saved Gravatar snapshot from its own origin. Until a snapshot is available, it displays the remote image with Notionists as the offline fallback.

The store keeps the source and first available PNG across retries. When managed Gitea is configured, the server uploads that PNG using the configured admin token and a `Sudo` header for the tenant username. It records successful sync and skips later uploads. Failed uploads leave the source fixed and can retry on a subsequent console load. Requests for a different source return `409 Conflict`, including after sync. Requests for the synced source return `200 OK` with the existing state.

## 14. Repository Layout

```text
next-hephaestus/
├── cmd/
│   ├── server/                 # Control plane binary (hephaestus-server)
│   └── heph/                   # Local CLI + stdio MCP binary
├── internal/
│   ├── auth/                   # OIDC JWT verification, Web BFF sessions & local PKCE credentials
│   ├── billing/                # 1-minute HAMi-aware metering loop, ledger, rate card & arrears engine
│   ├── config/                 # Control-plane YAML config loader & validator
│   ├── directory/              # Pluggable Gitea Admin user directory adapter (Local vs External SSO)
│   ├── k8s/                    # Job, JobSet, DevPod, Argo Workflow & cluster inspection
│   ├── mcp/                    # HTTP client, local Git extractor, stdio MCP server
│   ├── proxy/                  # Pod logs SSE, DevPod exec WS & cookie-isolated port-forward proxy
│   ├── server/                 # HTTP router, auth/RBAC middleware, user & admin API handlers
│   ├── metrics/                # Prometheus / metrics-server workload telemetry & safe idle reaper
│   ├── storage/                # Optional external S3 client, tenant.ID isolation, presigning & artifact sync
│   ├── store/                  # SQLite (pure Go) & PostgreSQL persistence + migrations
│   ├── tenant/                 # Idempotent Namespace / LocalQueue / PVC / NetworkPolicy reconciler
│   └── webui/                  # go:embed SPA handler serving compiled shadcn/ui Web Dashboard
├── pkg/
│   └── api/                    # Shared request/response DTOs
├── web/                        # Vite + React 19 + TypeScript + Tailwind v4 + shadcn/ui Dashboard
├── configs/
│   └── server.example.yaml     # Sample control-plane configuration
├── charts/
│   └── next-hephaestus/        # Helm chart: control plane, built-in Gitea, queues
│       ├── values-dev-cpu.yaml     # Dev k3s v1.36.5+k3s1 (CPU-only + Kueue)
│       ├── values-prod-hami.yaml   # Prod K8s v1.33.7 (Classic HAMi + Kueue, SQLite PVC)
│       └── values-prod-gpu.yaml    # Prod GPU (PostgreSQL + TLS + optional external S3)
├── skills/
│   └── next-hephaestus/
│       └── SKILL.md            # Agent skill instructions
├── Dockerfile                  # Non-root multi-stage build (Node web + Go server)
└── docs/
    ├── architecture.md         # This specification
    └── tasks.md                # Phased engineering roadmap & task checklist
```

---

## 15. Phased Delivery Roadmap

- **Phase 1 (End-to-End MVP — Completed)**: Built-in Gitea OIDC + Control Plane (tenant onboarding, `batch/Job` & `PyTorchJob`, Kueue quota, SSE logs) + `heph` CLI & stdio MCP + `dev-k3s-cpu` & `prod-k8s-hami` manifests.
- **Phase 2 (Interactive Dev & Pipelines — Completed)**:
  - Interactive Dev Pods (HAMi vGPU / CPU, WebSocket `pods/exec` terminal, TensorBoard/Jupyter port-forward proxy, idle scale-to-zero reaper).
  - Argo Workflows DAG submission, per-node status, and per-node log streaming.
- **Phase 3 (Codeg Thin Integration & External Multi-Tenant Hardening — Completed)**:
  - OAuth login, automatic `heph mcp` injection, and minimalist Compute panel in the Codeg fork.
  - Default tenant `NetworkPolicy`, OIDC group-to-Cohort quota mapping, `/api/v1/usage` metering snapshot, and whole-GPU/MIG external-tenant isolation profiles.
- **Phase 4 (Multi-IdP OAuth BFF, Embedded shadcn/ui Web Dashboard & HAMi-Aware Billing — Completed)**:
  - SQLite/PostgreSQL persistence + immutable `(issuer, sub)` tenant governance + Gitea Admin directory adapter (`Local` vs `External SSO`).
  - Web BFF OAuth2 PKCE sessions + Coder-style cookie-isolated DevPod proxy + admin RBAC APIs.
  - 1-minute idempotent HAMi-aware metering loop, micro-credit ledger, Showback/Prepaid arrears governance, CSV export & payment webhook hook.
  - Embedded minimalist **shadcn/ui** Web Dashboard (User Workspace with `xterm.js` terminal + Admin Console for users, GPUs, queues, billing, and audit).
- **Phase 5 (Storage Framework, Self-Service Volumes & Secrets Vault)**:
  - StorageClass-agnostic refactor (removing JuiceFS hardcoding), `/workspace` RWO/RWX opt-out contract, bounded `/dev/shm` & `/scratch`, Argo multi-initContainer fix, and dev-k3s control-plane persistence.
  - Self-service user persistent volumes (`heph volume`) guarded by `StorageClass` allowlists and K8s `ResourceQuota` (Plan A: quota-capped, no GB·month billing yet).
  - Built-in **RustFS** object storage (`deploy/base/object-storage/`) + external S3 support, immutable `tenant.ID` isolation, narrow `NetworkPolicy`, external-endpoint SigV4 presigned `heph data` transfers, and two-tenant denial tests.
  - Tenant Secrets Vault (metadata-only MCP), unified `--mount` (`vol:`, `dataset:`, `s3://`, `ext-s3://`), and durable `heph data export`.
- **Phase 6 (Agentic-Native Compute Loop, Lifecycle Hardening & Dynamic Governance)**:
  - DevPod stop/wake reasons (`idle` / `manual` / `max_runtime` / `billing_hold`), `stop`/`start`/`resize`, and non-TTY `exec_in_devpod` with timeout/truncation.
  - Metrics-aware safe idle reaper, `heph sync`, `heph.yaml` profiles, and resource-scoped remote Streamable HTTP `/mcp`.
  - Versioned dynamic DB catalog/pricing (pinned at admission/resize) and deduplicated persisted `platform_events` + SSE stream.
- **Phase 7 (Custom Codeg Integration, Mobile Compatibility & Production GPU Readiness)**:
  - Replace SRN account with Hephaestus Account in `Bayes-Cluster/codeg`, unify `$XDG_CONFIG_HOME` credentials/refresh with `heph`, and bridge `/api/v1/events/stream` into Codeg's existing `chat_channel` (`weixin`, `lark`, `telegram`).
  - Protect stock `codeg-ios`/`codeg-android` protocol compatibility (`web/router.rs`), repoint fork updater, and add dual-repo CI/CD.
  - Ship the `values-prod-gpu.yaml` scenario and end-to-end `scripts/verify-prod-gpu.sh` acceptance script.
- **Phase 8 (Kubeflow Decoupling via `JobSet`, CNI-Agnostic In-Cluster Git & Rendered `heph` CLI)**:
  - Replace `PyTorchJob` / `training-operator` with Kubernetes SIG `JobSet` (`jobset.x-k8s.io/v1alpha2`) + framework-agnostic distributed env vars (`RANK`, `WORLD_SIZE`, `MASTER_ADDR`, `COORDINATOR_ADDR`).
  - Route managed Gitea clones over an in-cluster ClusterIP Service with narrow standard `NetworkPolicy` egress and bound private-repo OAuth auth (CNI-agnostic).
  - Add global `--json` and Machine0-style `lipgloss` terminal rendering across all `heph` CLI commands.
- **Phase 9 (Self-Hosted CLI UX, Per-DevPod Idle Policy & Zero-Friction Agent Onboarding)**:
  - Interactive self-hosted `heph login [url]` + `heph logout`, `heph config get/set/unset`, domain-grouped `heph --help`, box-framed tables with `~$/month` & actionable empty states, and TTY-only spinners.
  - Explicit per-DevPod idle policy (`--on-idle stop|delete|off`, `--idle-timeout-minutes`) and maximum runtime (`--max-runtime`), `PATCH /api/v1/devpods/{name}` policy and preview-port updates (`--ports`, `--ports=` clears, no restart), `heph dev get [--show-metrics]` & `heph dev update`, and MCP `update_devpod`.
  - Embedded `heph skills install/uninstall` for local Claude Code / Codex / Gemini CLI and RFC 9728 OAuth Protected Resource Metadata discovery for remote Streamable HTTP `/mcp`.
- **Phase 10 (Minimal Account Portal & `studio-admin` Admin Console)**:
  - Refactor embedded Web UI into a role-separated Account Portal (standard users: `Account` + `Billing`, no sidebar, one-click CLI/MCP connect snippets) and `studio-admin`-styled collapsible inset Admin Console (defaulting to `Cluster & GPUs`).
  - Remove Kubeflow-style web workload pages (`Jobs`, `DevPods`, `Workflows`), `xterm.js` terminal, and `LogDialog` while keeping all backend workload and DevPod proxy APIs intact.
  - Upgrade Admin pages with `studio-admin` OKLCH design tokens, gradient KPI `MetricCards`, Users search/filter + balance/billing status columns, Catalog `jobset` alignment + `$/hr` / `~$/mo` display, and Audit search.
- **Phase 11 (Unified Artifact Storage, Three-Tier RWX PVC Model & Built-in RustFS Removal)**:
  - Remove built-in RustFS (`deploy/base/object-storage/`) and demote `object_storage` to an optional external S3 integration (default `enabled: false`) for log archival and external import/export.
  - Cap per-tenant RWX `workspace-pvc` at `<= 50Gi` for code and `.cache`, and introduce per-tenant `private-artifacts-pvc` plus a cluster-wide `public-artifacts-pvc` (mapped `ReadOnlyMany` into tenant namespaces).
  - Unify private and public datasets/models under `Artifact` (`heph artifact --type dataset|model`), enforce strict `ro`/`rw` `--bind` rules (public artifacts and historical run directories are strictly `ro`), and require admin approval for public publishing by default (admin-toggleable).

---

## 16. Unified Artifact Storage Architecture (Phase 11)

Next-Hephaestus decouples platform storage concepts from underlying cluster storage implementations by targeting standard Kubernetes `StorageClass` / PVC primitives (RWX where available) while treating S3 object storage as a strictly optional external layer.

### 16.1 Three-Tier PVC Topology (StorageClass-Agnostic)

1. **`workspace-pvc` (per-tenant RWX, hard cap `<= 50Gi`)**:
   - Lives in `u-<username>`, mounted at `/workspace`.
   - Holds user code, lightweight configs, and per-tenant `.cache` (`UV_CACHE_DIR`, `PIP_CACHE_DIR`, `HF_HOME`) to prevent cross-tenant cache poisoning.
   - Config validation rejects `tenant.workspace_pvc.size > 50Gi`.
2. **`private-artifacts-pvc` (per-tenant RWX, quota-governed)**:
   - Lives in `u-<username>`, counted against the tenant's `ResourceQuota`.
   - Stores the user's private `dataset` and `model` artifacts under `datasets/<name>/v<N>/` and `models/<name>/v<N>/`, enabling same-PVC hardlink/reflink deduplication across versions and physical isolation from other tenants.
3. **`public-artifacts-pvc` (cluster-wide RWX) & `public-artifacts-ro` (per-tenant ROX mapping)**:
   - A single writable `public-artifacts-pvc` lives exclusively in the control plane's release namespace (writable only by the control plane).
   - Each tenant namespace receives a `ReadOnlyMany` (`public-artifacts-ro`) reference PVC pointing to the same underlying volume.
   - Stores approved `public` artifacts under `datasets/<owner>/<name>/v<N>/` and `models/<owner>/<name>/v<N>/`. Tenant Pods mount public artifacts strictly `readOnly: true` via `subPath` with zero copy latency and zero impact on the consumer's storage quota.

### 16.2 Unified `Artifact` Model & Public Approval Workflow

- Both datasets and models share a unified `Artifact` entity (`type: "dataset" | "model"`), exposed via `heph artifact` (`--type dataset|model`) and `/api/v1/artifacts`.
- Publishing a private artifact version as `public` creates a publish request:
  - **Default policy (`storage_pool.require_public_approval: true`)**: enters `pending_approval`; an admin approves or rejects it in Admin Console or via `/api/v1/admin/artifacts/{id}/approve|reject` (recorded in `audit_logs`).
  - **Admin toggle**: admins can toggle global `require_public_approval` (persisted in `platform_settings`) or exempt specific tenants so publishing takes effect immediately.
  - Once approved, the control plane runs a short-lived Copy Job in its release namespace to copy the version from the owner's `private-artifacts-pvc` into `public-artifacts-pvc`. Only the publisher (or an admin) can publish new versions or delete/unpublish the public artifact through control-plane APIs.
- An artifact carries a `description` and up to 20 `tags` (`PATCH /api/v1/artifacts/{id}`), set by its creator. `GET /api/v1/artifacts` returns one page of one row per artifact with the versions the caller may act on. The listing acts under one group and holds the caller's personal artifacts, that group's artifacts and public artifacts; the server narrows the rows to what the caller may see under the group before it filters by `type`, `q` (name), `tag` and `visibility`, counts and pages (`limit`, `offset`), so a hidden artifact matches no search and moves no page. See `docs/artifact-api.md`.

### 16.3 Strict Data Binding Rules (`--bind`)

- `artifact:me/<name>@vN:/path[:ro|:rw]`: mounts the caller's `private-artifacts-pvc` at `subPath`; owner may bind `rw` or `ro`.
- `artifact:<owner>/<name>@vN:/path:ro`: mounts `public-artifacts-ro` at `subPath` with `ReadOnly: true`; requesting `rw` returns `403 FORBIDDEN`.
- `run:<job-id>:/path:ro`: mounts a historical run's working directory via `subPath` with `ReadOnly: true`; requesting `rw` returns `403 FORBIDDEN`.
- Existing `config.yaml` static `datasets:` remain readable as approved `artifact:public/<name>@v1` (`type: dataset`) entries, and `heph volume` / `heph data source` / `--mount` remain backward-compatible.

### 16.4 Optional External S3 (Built-in RustFS Removed)

- `deploy/base/object-storage/` (built-in RustFS) is removed from the repository and overlays.
- `object_storage.enabled` defaults to `false`. Operators who want external S3 (self-hosted RustFS, MinIO, AWS S3, OSS, or R2) can enable it in `config.yaml` for long-term compressed log archival and `import`/`export` transfers.
