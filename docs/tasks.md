# Next-Hephaestus Engineering Tasks (TODO)

All implementation follows [architecture.md](architecture.md) as the single source of truth. Keep implementations minimal, idiomatic, strongly typed, and backed by unit tests (fake K8s clients + `httptest`).

---

## Phase 1: End-to-End MVP (Dev CPU k3s + Vanilla Codeg MCP)

### T1. Shared API DTOs & Configuration Loader
- **Status**: `[x]`
- **Packages**: `pkg/api/`, `internal/config/`
- **Scope**:
  - Define shared DTOs in `pkg/api/types.go` matching `docs/architecture.md` Sections 7–8.
  - Implement fail-closed YAML config loading and validation in `internal/config/config.go`.
  - Add unit tests validating [configs/server.example.yaml](../configs/server.example.yaml) and invalid config rejections.

### T2. OIDC Authentication & Identity Mapping
- **Status**: `[x]`
- **Packages**: `internal/auth/`, `internal/server/`
- **Scope**:
  - Implement OIDC Bearer JWT verification (`github.com/coreos/go-oidc/v3`) with JWKS refresh and `iss`/`aud`/`exp` validation, plus opt-in `dev_static_tokens` for local tests.
  - Implement strict RFC 1123 `SanitizeUsername`.
  - Expose unauthenticated `/healthz` and `/api/v1/auth/config`.
  - Implement local PKCE credentials store (`~/.config/next-hephaestus/credentials.json`, mode `0600`).

### T3. Idempotent Tenant Onboarding
- **Status**: `[x]`
- **Packages**: `internal/tenant/`
- **Scope**:
  - Reconcile `u-<username>` Namespace, Kueue `LocalQueue`, personal `workspace-pvc` (dynamic StorageClass or JuiceFS static `subdir`), and authorized read-only dataset PV/PVCs.
  - Cover idempotency with fake K8s clientset + fake dynamic client tests.

### T4. Workload Renderer & Lifecycle (`batch/Job` + `PyTorchJob` + Kueue Quota)
- **Status**: `[x]`
- **Packages**: `internal/k8s/`
- **Scope**:
  - Render `batch/v1` `Job` and `kubeflow.org/v1` `PyTorchJob` with InitContainer Git clone + optional unified diff patch ConfigMap, short-lived InitContainer-only Git credential Secret (with 1-hour TTL cleanup), `workspace-pvc` + read-only datasets + `uv`/`pip`/HF cache env vars, flavor CPU/memory/HAMi resources, Kueue queue label, and Pod security baseline.
  - Implement `ListJobs`, `GetJob` (aggregating Pod status and Kueue `Workload` condition), `DeleteJob`, and `GetQuota`.

### T5. Control Plane HTTP Server & SSE Log Streaming Proxy
- **Status**: `[x]`
- **Packages**: `internal/proxy/`, `internal/server/`, `cmd/server/`
- **Scope**:
  - Wire all `/api/v1/*` routes, Pod log fetch and SSE streaming with clean context cancellation, graceful shutdown, and cross-tenant isolation `httptest` coverage.

### T6. `heph` Local CLI & stdio MCP Server
- **Status**: `[x]`
- **Packages**: `internal/mcp/`, `cmd/heph/`
- **Scope**:
  - Implement Cobra CLI (`login`, `whoami`, `flavors`, `datasets`, `quota`, `run`, `ps`, `logs`, `cancel`, `mcp`) with local Git remote/HEAD/dirty-diff extraction.
  - Implement stdio MCP server via `github.com/modelcontextprotocol/go-sdk/mcp` exposing all 8 tools (`get_quota`, `list_flavors`, `list_datasets`, `submit_job`, `list_jobs`, `get_job`, `get_job_logs`, `cancel_job`).

### T7. Cluster Deployment Manifests & Dockerfile
- **Status**: `[x]`
- **Paths**: `Dockerfile`, `deploy/`
- **Scope**:
  - Non-root multi-stage `Dockerfile` for `hephaestus-server`.
  - Built-in Gitea deployment + idempotent OAuth2 PKCE bootstrap (`deploy/base/gitea/`).
  - Control-plane manifests + scoped RBAC (`deploy/base/control-plane/`).
  - Dev CPU k3s overlay (`deploy/overlays/dev-k3s-cpu/`) and Production Kubernetes 1.33 HAMi + Kueue + JuiceFS overlay (`deploy/overlays/prod-k8s-hami/`).

---

## Phase 2: Interactive Development & Pipeline Orchestration

### T8. Interactive Dev Pod (Exec WS + Port-Forward + Idle Reaper)
- **Status**: `[x]`
- **Scope**:
  - Control plane `/api/v1/devpods` CRUD, WebSocket `pods/exec` interactive terminal proxy, TensorBoard/Jupyter port-forward proxy, and idle scale-to-zero reaper.
  - `heph dev create/ls/shell/port-forward/delete` CLI commands and corresponding CRUD MCP tools.

### T9. Argo Workflows Pipeline Orchestration Integration
- **Status**: `[x]`
- **Scope**:
  - Control plane `/api/v1/workflows` submit, list, DAG node status, per-node logs, and terminate/delete with automatic tenant namespace, Kueue queue, JuiceFS mounts, and Git init injection.
  - `heph workflow` subcommands, MCP tools, and Argo DAG guidance in `skills/next-hephaestus/SKILL.md`.

---

## Phase 3: Codeg Thin Integration & External Multi-Tenant Hardening

### T10. Codeg Thin Client Integration (in `codeg` fork)
- **Status**: `[x]` *(Queued on Codeg To-do Board: Task #4 in `codeg`)*
- **Scope**:
  - OAuth2 PKCE login via `codeg://` callback, automatic injection of `heph mcp` and `next-hephaestus` skill, and a minimalist Compute status panel (quotas, jobs/pipelines/devpods, one-click logs/terminal/TensorBoard).

### T11. External Multi-Tenant Security Hardening
- **Status**: `[x]`
- **Scope**:
  - Default per-tenant `NetworkPolicy` (blocking cross-namespace, cloud metadata, and internal control-plane access), OIDC group-to-Cohort quota mapping, `/api/v1/usage` metering endpoint, and whole-GPU / MIG external-tenant profiles.

---

## Phase 4: Multi-IdP OAuth BFF, Embedded shadcn/ui Web Dashboard & HAMi-Aware Billing

### T12. Persistent Store, Multi-IdP Tenant Governance & Gitea Directory Adapter
- **Status**: `[x]`
- **Packages**: `internal/store/`, `internal/directory/`, `internal/config/`, `pkg/api/`
- **Scope**:
  - Implement `internal/store/` with pure-Go SQLite (`modernc.org/sqlite`) default and PostgreSQL (`pgx/v5`) support plus idempotent schema migrations (`tenants`, `sessions`, `usage_buckets`, `ledger_entries`, `billing_orders`, `audit_logs`).
  - Anchor tenants by immutable `(issuer, subject)` with `active` / `pending_approval` / `suspended` lifecycle, `admin` / `member` roles, pre-provisioning, and per-tenant queue/cohort/dataset overrides.
  - Implement pluggable Gitea Admin API directory adapter distinguishing local users (`source_id == 0`, full CRUD) from external-IdP SSO users (`source_id != 0`, read-only identity + platform-side governance).
  - Cover migrations, tenant approval/suspension, external-IdP governance, and directory adapter with unit tests.

### T13. Web BFF OAuth2 Sessions, Cookie-Isolated DevPod Proxy & Admin APIs
- **Status**: `[x]`
- **Packages**: `internal/auth/`, `internal/proxy/`, `internal/server/`, `internal/k8s/`
- **Scope**:
  - Implement `/auth/login`, `/auth/callback`, `/auth/logout` OAuth2 PKCE browser flow issuing `HttpOnly` hashed `heph_session` cookies, plus dual Bearer/Cookie auth middleware with CSRF Origin checks on cookie mutations and admin role enforcement.
  - Harden DevPod proxy with upstream auth header/cookie stripping (`StripAuthHeaders`) and optional Coder-style wildcard app subdomain isolation (`/auth/app-redirect` + short-lived signed `heph_app_token`), keeping path-based dev fallback working seamlessly with browser cookies.
  - Implement Admin endpoints: `/api/v1/admin/tenants`, `/api/v1/admin/users`, `/api/v1/admin/cluster` (nodes, taints, Kueue queues, optional HAMi allocation/usage Prometheus metrics), and `/api/v1/admin/audit`.
  - Add `httptest` coverage for browser OAuth flow, CSRF checks, cookie stripping, RBAC isolation, and admin endpoints.

### T14. HAMi-Aware Metering & Credit Billing Engine
- **Status**: `[x]`
- **Packages**: `internal/billing/`, `internal/server/`, `internal/mcp/`, `cmd/heph/`
- **Scope**:
  - Implement 1-minute idempotent metering loop scanning running tenant Pods, computing HAMi fractional vGPU share `max(mem_fraction, core_fraction)`, and pricing in integer micro-credits (flavor hourly rate first, fallback to per-unit CPU/RAM/GPU/storage rates).
  - Implement append-only `ledger_entries` with verified tenant balance, `showback` vs `prepaid` modes, and 3-state arrears enforcement (`normal` → `warning` → `suspended`: blocking new submissions with `402` and scaling DevPods to `0`, auto-restoring on top-up).
  - Expose `/api/v1/billing/summary`, `/api/v1/billing/ledger`, `/api/v1/billing/usage` (JSON + CSV), `/api/v1/billing/webhooks/{provider}` (HMAC-signed generic settlement hook), `/api/v1/admin/billing/summary`, and `/api/v1/admin/billing/credits`.
  - Expose `heph billing` CLI subcommand and `get_billing_summary` MCP tool; cover idempotent re-ticks, HAMi fractional math, arrears suspension/recovery, and webhook idempotency with unit tests.

### T15. Embedded Minimalist shadcn/ui Web Dashboard & Build/Deploy Integration
- **Status**: `[x]`
- **Paths**: `web/`, `internal/webui/`, `Dockerfile`, `Makefile`, `deploy/`, `configs/`, `skills/`
- **Scope**:
  - Scaffold `web/` with Vite + React 19 + TypeScript (strict) + Tailwind CSS v4 + **shadcn/ui** (`https://ui.shadcn.com/`, Radix UI + `lucide-react`) + `@xterm/xterm` (`xterm.js`).
  - Build clean minimalist User views (Overview, Jobs + SSE logs, DevPods + embedded `xterm.js` terminal + one-click proxy links, Argo Workflows DAG + node logs, Personal Billing + CSV export) and Admin views (Users & External SSO Tenants + Gitea Auth Sources link, Cluster Nodes / HAMi vGPU / Kueue Queues, Rate Card & Credit Grants, Global Billing + Audit Log).
  - Embed `web/dist/` into `hephaestus-server` via `internal/webui/` (`//go:embed`) with SPA history fallback.
  - Update `Dockerfile` (multi-stage Node + Go build), `Makefile`, `configs/server.example.yaml`, `deploy/` (control-plane PVC for SQLite + updated RBAC for node listing), and `skills/next-hephaestus/SKILL.md`.
---

## Phase 5: Storage Framework, Self-Service Volumes & Secrets Vault

### T16. StorageClass-Agnostic Refactor, Workspace Contract & Argo Multi-Init Fix
- **Status**: `[x]`
- **Packages**: `internal/config/`, `internal/tenant/`, `internal/k8s/`, `deploy/`
- **Scope**:
  - Replace JuiceFS-hardcoded config and static CSI assumptions (`JuiceFSSubdir`, JuiceFS-specific volume fields) with generic `StorageClass` / `Volume` abstractions while preserving optional CSI mount-option extensibility.
  - Enforce the `/workspace` RWO/RWX contract: mount `/workspace` by default on DevPods, allow `mount_workspace: false` opt-out on batch `Job`, `PyTorchJob`, and `Argo Workflow` submissions, require `RWX` for cross-node multi-replica mounts, and never mutate bound PVCs.
  - Add bounded `/dev/shm` (`emptyDir: Memory`) and node-local `/scratch` (`emptyDir` with `sizeLimit`) workload options capped by flavor/server config.
  - Fix [`internal/k8s/workflows.go`] so multiple init containers compose without overwriting each other and workflow-level volumes aggregate cleanly across all templates.
  - Add a persistent PVC for `hephaestus-server` SQLite storage in `deploy/overlays/dev-k3s-cpu/` so control-plane restarts preserve DB state.

### T17. Self-Service User Persistent Volumes (`heph volume`) & Storage Quotas
- **Status**: `[x]`
- **Packages**: `internal/config/`, `internal/tenant/`, `internal/k8s/`, `internal/server/`, `internal/store/`, `internal/mcp/`, `cmd/heph/`, `pkg/api/`
- **Scope**:
  - Add operator-configured `StorageClass` allowlist (`access_modes`, `allow_expansion`, default class) and per-tenant `ResourceQuota` (`requests.storage`, `persistentvolumeclaims`) with global defaults and DB tenant overrides (Plan A: quota-capped, no GB·month billing in Phase 5).
  - Implement user-managed persistent volumes in tenant namespaces labeled `hephaestus.dev/managed-by=user-volume` (distinct from non-deletable default `/workspace`).
  - Expose `GET/POST /api/v1/volumes`, `PATCH /api/v1/volumes/{name}` (expansion when supported), and `DELETE /api/v1/volumes/{name}` (rejecting deletion when referenced by any active or suspended DevPod, Job, or Workflow).
  - Expose `heph volume create/list/resize/delete` CLI subcommands and matching MCP tools, with unit and live k3s tests covering quota rejection and in-use deletion protection.

### T18. Built-in RustFS Object Storage, External S3 Support & Tenant Isolation
- **Status**: `[x]`
- **Packages**: `deploy/base/object-storage/`, `deploy/overlays/dev-k3s-cpu/`, `internal/storage/`, `internal/tenant/network.go`, `internal/config/`, `internal/server/`, `internal/mcp/`, `cmd/heph/`, `pkg/api/`
- **Scope**:
  - Add batteries-included **RustFS** (Apache 2.0) manifests + idempotent bucket/credential bootstrap Job under `deploy/base/object-storage/` (mirroring `deploy/base/gitea/`), plus `object_storage` config supporting built-in RustFS or any external S3/OSS/R2/SeaweedFS/Ceph RGW endpoint.
  - Key tenant object prefixes strictly by immutable `tenant.ID` (`tenants/<tenant.ID>/...`, never `username`), add narrow `NetworkPolicy` egress from tenant namespaces to the built-in RustFS service port, and sign Presigned URLs against the client-reachable external `public_endpoint` so SigV4 `Host` validation passes.
  - Implement direct client↔S3 presigned transfer endpoints and `heph data ls/put/get/rm/du` CLI commands + MCP tools.
  - Add automated two-tenant isolation tests proving Tenant A cannot list, read, or write any prefix or object belonging to Tenant B.

### T19. Tenant Secrets Vault, Unified `--mount` Protocol & Durable Exports
- **Status**: `[x]`
- **Packages**: `internal/k8s/`, `internal/server/`, `internal/store/`, `internal/storage/`, `internal/mcp/`, `cmd/heph/`, `pkg/api/`
- **Scope**:
  - Implement tenant Secrets Vault backed by labeled K8s Secrets (`hephaestus.dev/managed-by=user-secret`) with `heph secret set/list/delete` (key names only, never echoing plaintext) and metadata-only MCP `list_secrets`; support `--env-secret` workload injection via `envFrom`/`secretKeyRef`.
  - Implement unified `--mount` syntax across DevPods, Jobs, PyTorchJobs, and Workflows: `vol:<name>:/path[:ro]`, `dataset:<name>:/path:ro`, `s3://<path>:/path:ro` (initContainer prefetch), and `ext-s3://<source>/<path>:/path:ro` (user-registered external S3 backed by Secret credentials).
  - Implement explicit durable exports (`POST /api/v1/exports`, `GET /api/v1/exports/{id}`, `heph data export`) with DB-tracked status and retry semantics to reliably sync workspace/volume outputs back to built-in or external S3 (documenting pod-exit sync as best-effort only).

---

## Phase 6: Agentic-Native Compute Loop, Lifecycle Hardening & Dynamic Governance

### T20. DevPod Three-State Stop/Wake Fix, Resize & Non-TTY `exec_in_devpod`
- **Status**: `[x]`
- **Packages**: `internal/k8s/devpods.go`, `internal/proxy/`, `internal/billing/`, `internal/server/`, `internal/mcp/`, `cmd/heph/`, `pkg/api/`
- **Scope**:
  - Fix the billing wake bypass by splitting DevPod stop reasons into `idle`, `manual`, and `billing_hold`: only `idle` auto-wakes on proxy/exec; `manual` requires explicit `start`; `billing_hold` blocks all wake, exec, proxy, start, and resize routes until balance recovery.
  - Add DevPod `stop`, `start`, and `resize` (flavor change preserving `/workspace` and mounted volumes) across API, CLI, and MCP.
  - Implement non-TTY `argv` command execution (`POST /api/v1/devpods/{name}/exec`, `heph devpod exec -- <cmd>`, MCP `exec_in_devpod`) separate from interactive TTY WebSockets, returning structured `stdout`, `stderr`, `exit_code`, timeout, and output-truncation metadata.

### T21. Metrics-Aware Safe Idle Reaper, `heph sync`, Profiles & Remote `/mcp`
- **Status**: `[x]`
- **Packages**: `internal/metrics/`, `internal/k8s/`, `internal/mcp/`, `internal/auth/`, `internal/server/`, `cmd/heph/`, `skills/next-hephaestus/`
- **Scope**:
  - Add workload telemetry collection (Prometheus / metrics-server CPU & RAM, plus DCGM/HAMi GPU utilization when available) and update the DevPod idle reaper to mark inactive pods `idle` only on confirmed below-threshold samples (missing/errored scrapes never reap).
  - Add `.gitignore`-aware incremental workspace sync (`heph sync <devpod> [dir] [--watch]`) keeping local Git diff extraction strictly client-side, plus `.heph.yaml` / named launch profiles for reusable flavor/image/mount/secret presets.
  - Expose remote Streamable HTTP `/mcp` on `hephaestus-server` protected by resource-scoped OAuth Bearer tokens alongside local stdio `heph mcp`, and update `skills/next-hephaestus/SKILL.md`.

### T22. Versioned Dynamic Catalog/Pricing & Deduplicated Platform Event Stream
- **Status**: `[x]`
- **Packages**: `internal/store/`, `internal/billing/`, `internal/server/`, `web/src/pages/`, `pkg/api/`
- **Scope**:
  - Store dynamic Images, Flavors, and versioned Rate Cards in `internal/store/` (seeding/falling back from YAML config), pinning each workload's rate version ID at admission and `resize` so live price updates never distort active workloads or historical reconciliation.
  - Add minimal Admin Web Dashboard views for dynamic catalog and rate-card management without adding heavy non-admin creation UI.
  - Implement `platform_events` persistence with idempotent transition deduplication (fixing repeated per-tick arrears emissions in `internal/store/billing.go`) and expose cursor-resumable `GET /api/v1/events?after=<id>` + SSE `GET /api/v1/events/stream` for Codeg notification bridging.

---

## Phase 7: Custom Codeg Integration, Mobile Compatibility & Production GPU Readiness

### T23. Codeg SRN Replacement, Unified Credentials & Chat Channel Event Bridge (in `codeg` fork)
- **Status**: `[x]`
- **Paths**: `src-tauri/src/commands/hephaestus.rs`, `src-tauri/src/acp/connection.rs`, `src-tauri/src/chat_channel/`, `src/components/`
- **Scope**:
  - Review latest upstream `spacering-net/codeg` changes, then replace the bottom-left SRN account entry with **Hephaestus Account** (cluster/login/balance/quotas/profiles) via isolated modules and thin UI mount points to keep upstream merges clean.
  - Unify `$XDG_CONFIG_HOME` credential paths and OAuth refresh token handling between `codeg` and `heph`; scope Codeg Web-mode Hephaestus login explicitly to single-owner self-hosted deployments.
  - Add `HephaestusEventBridge` subscribing to Next-Hephaestus `/api/v1/events/stream` (persisted cursor) and forwarding workload/billing alerts through Codeg's existing desktop notifications and `chat_channel` backends (`weixin`, `lark`, `telegram`).
  - Extend the minimalist Compute panel with Volumes, metadata-only Secrets, DevPod stop/start/resize, and one-click app proxy launch.

### T24. Stock Mobile App Protocol Compatibility, Fork Updater & Dual-Repo CI/CD
- **Status**: `[x]`
- **Paths**: `codeg` (`src-tauri/tauri.conf.json`, `src-tauri/src/web/router.rs`, `.github/workflows/`), `Next-Hephaestus` (`.github/workflows/`, `Makefile`)
- **Scope**:
  - Protect `src-tauri/src/web/router.rs` HTTP/WebSocket contracts with regression tests ensuring stock `codeg-ios` and `codeg-android` clients remain fully compatible with customized desktop and `codeg-server` deployments.
  - Repoint `src-tauri/tauri.conf.json` updater away from `spacering-net/codeg` to `Bayes-Cluster/codeg` releases (or disable auto-update until fork signing keys are provisioned).
  - Add GitHub Actions CI/CD workflows for `Next-Hephaestus` (`go test`, lint, web build, multi-arch server image & `heph` release binaries) and `codeg` (frontend lint/test/build + Rust desktop & `codeg-server` checks).

### T25. Production GPU Cluster Overlay & End-to-End Verification Script
- **Status**: `[x]`
- **Paths**: `deploy/overlays/prod-gpu/`, `scripts/verify-prod-gpu.sh`, `docs/operations.md`
- **Scope**:
  - Author a production-ready `deploy/overlays/prod-gpu/` overlay covering HTTPS/TLS Ingress, wildcard app proxy, built-in/external S3, external PostgreSQL, Prometheus/DCGM metrics, HAMi vGPU + whole-GPU flavors, and `StorageClass` allowlists.
  - Author `scripts/verify-prod-gpu.sh` supporting `--cpu-only` (verified live on dev k3s) and full GPU acceptance (HAMi fractional vGPU `nvidia-smi` limits, multi-GPU NCCL PyTorchJob with `/dev/shm`, Kueue queueing, GPU billing/arrears/`billing_hold`, and event-stream delivery).

---

## Phase 8: Full Kubeflow Decoupling (`JobSet`), CNI-Agnostic In-Cluster Git & Rendered `heph` CLI

### T26. Replace `PyTorchJob` with Kubernetes SIG `JobSet` (Zero Kubeflow)
- **Status**: `[x]`
- **Packages**: `pkg/api/`, `internal/k8s/`, `internal/server/`, `internal/proxy/`, `internal/mcp/`, `cmd/heph/`, `deploy/`, `configs/`, `scripts/verify-prod-gpu.sh`, `skills/next-hephaestus/`, `docs/`
- **Scope**:
  - Remove `KindPyTorch`, `--workers`, `kubeflow.org/pytorchjobs` RBAC, and all Kubeflow `training-operator` dependencies; replace with `KindJobSet = "jobset"` (`jobset.x-k8s.io/v1alpha2`) and `--replicas N` (CLI alias `heph jobset`).
  - Generate Kueue-managed (`spec.suspend: true`) Indexed `JobSet` workloads with headless DNS (`enableDNSHostnames`, `publishNotReadyAddresses`), `coordinator: worker-0-0`, main container name `workload`, and framework-agnostic distributed env vars (`WORLD_SIZE`, `NNODES`, `RANK`, `NODE_RANK`, `MASTER_ADDR`, `COORDINATOR_ADDR`, `MASTER_PORT`, `COORDINATOR_PORT`).
  - Update workload listing/status, pod logs, volume reference tracking, metering, terminal event scanning, MCP `submit_job`, `SKILL.md`, overlays, and `scripts/verify-prod-gpu.sh`.

### T27. Managed Gitea In-Cluster ClusterIP Cloning & CNI-Agnostic Tenant NetworkPolicy
- **Status**: `[x]`
- **Packages**: `internal/config/`, `internal/tenant/`, `internal/server/`, `internal/k8s/`, `deploy/overlays/`, `docs/`
- **Scope**:
  - Add explicit managed Gitea in-cluster clone configuration (`internal_clone_url`, `service_namespace`, `service_pod_labels`, `service_port`) in `git` config and dev/prod overlays.
  - Reconcile a narrow standard `networking.k8s.io/v1` `NetworkPolicy` egress rule allowing tenant Pods to reach managed Gitea Pods on their target port (CNI-agnostic; no Cilium/Istio CRDs, no Ingress VIP hairpinning).
  - Map submitted public managed-Gitea repo URLs to the internal clone endpoint for `Job`, `JobSet`, and `Workflow` submissions while binding private-repo OAuth token forwarding strictly to the authorized managed Gitea route (keeping redirects disabled and init-only Secret mounts).

### T28. Machine0-Style Rendered `heph` CLI & Global `--json`
- **Status**: `[x]`
- **Packages**: `cmd/heph/`, `scripts/verify-prod-gpu.sh`, `go.mod`
- **Scope**:
  - Promote `--json` to a global persistent flag on the root `heph` command and remove duplicate per-subcommand `--json` flags; update `scripts/verify-prod-gpu.sh` and tests accordingly.
  - Introduce a unified terminal renderer using `github.com/charmbracelet/lipgloss` (respecting TTY detection and `NO_COLOR`) for human-readable tables (`flavors`, `images`, `datasets`, `ps`, `dev ls`, `volume list`, `secret list`, `data ls/exports/source list`, `workflow ls`, `events`) and key-value summary cards (`whoami`, `billing`, `quota`, `usage`, `workflow get`, create/mutate responses) with colored status badges, human-formatted currency/bytes/relative time, and clear empty-state output.
  - Fill in missing `--help` descriptions (`heph dev create`, `heph workflow submit`, `heph data source add` secret key requirements).

---

## Phase 9: Self-Hosted CLI UX, Per-DevPod Idle Policy & Zero-Friction Agent Onboarding

### T29. Self-Hosted `heph login`, Local `heph config` & Machine0-Style CLI Polish
- **Status**: `[x]`
- **Packages**: `cmd/heph/`, `internal/auth/`, `docs/`
- **Scope**:
  - Upgrade `heph login [url]` to accept an optional positional URL, interactively prompt in TTY mode (showing any saved server URL as default and normalizing bare hostnames to `https://`), fail fast in non-TTY without a URL, print an identity summary card on success, and add `heph logout`.
  - Add `heph config get / set / unset` persisting user defaults (`server`, `default_flavor`, `default_image`) under `$XDG_CONFIG_HOME/next-hephaestus/config.yaml` with precedence `CLI flags > .heph.yaml profile > user config > server defaults`.
  - Group root `heph --help` subcommands by workflow domain (`cobra.Group`) with examples; polish `cmd/heph/render.go` with thin box-framed tables, `~$/month` pricing on `heph flavors`, `--` empty placeholders, actionable empty-state hints, and strictly TTY-only progress spinners.

### T30. Per-DevPod Idle Auto-Stop Policy, Live Update & `heph dev get`
- **Status**: `[x]`
- **Packages**: `pkg/api/`, `internal/k8s/`, `internal/server/`, `internal/mcp/`, `cmd/heph/`, `docs/`
- **Scope**:
  - Add explicit `on_idle` (`"stop"` | `"off"`) policy support alongside `idle_timeout_minutes` on DevPod creation and `PATCH /api/v1/devpods/{name}` (allowing users to update flavor, idle action, or idle timeout on existing DevPods and genuinely disable reaping with `--on-idle off`).
  - Update `devpod_reaper.go` to honor `on_idle=off` and continue metrics-aware auto-stop with `/workspace` preservation and `devpod.idle_stopped` event emission for `on_idle=stop`.
  - Add `heph dev get <name>` (with optional `--show-metrics` rendering live telemetry from `/api/v1/devpods/{name}/metrics`), `heph dev update <name>` (`--flavor`, `--on-idle`, `--idle-timeout-minutes`), `--on-idle` / `--idle-timeout-minutes` on `heph dev create`, idle policy display in `dev ls`/`dev get`, and MCP `update_devpod`.

### T31. Zero-Friction Agent Onboarding (`heph skills` & RFC 9728 Remote HTTP `/mcp`)
- **Status**: `[x]`
- **Packages**: `skills/`, `cmd/heph/`, `internal/server/`, `internal/auth/`, `README.md`, `docs/`
- **Scope**:
  - Export embedded `skills/next-hephaestus/SKILL.md` via `go:embed` and add `heph skills install` / `heph skills uninstall` (`-a/--agent claude-code,codex,gemini` or auto-detection of installed local agents) writing/removing the skill in the user's workstation agent directories.
  - Add RFC 9728 OAuth 2.0 Protected Resource Metadata endpoints (`GET /.well-known/oauth-protected-resource` and `GET /.well-known/oauth-protected-resource/mcp`) and advertise `resource_metadata="..."` in `/mcp`'s `401 WWW-Authenticate` header for zero-install Streamable HTTP MCP discovery.
  - Update `skills/next-hephaestus/SKILL.md` and `README.md` to document `heph login [url]`, `heph config`, `heph dev get/update --on-idle`, `heph skills install`, and remote HTTP `/mcp` onboarding.

---

## Phase 10: Minimal Account Portal & `studio-admin` Admin Console

### T32. `studio-admin` Visual System, Role-Separated Shells & Removal of Web Workload IDE
- **Status**: `[x]`
- **Packages**: `web/`
- **Scope**:
  - Adopt the `arhamkhnz/next-shadcn-admin-dashboard` (`studio-admin`) OKLCH design tokens (`web/src/index.css`), collapsible inset shadcn `Sidebar` (`SidebarProvider`, `SidebarInset`, `variant="inset"`, `collapsible="icon"`), `h-12` sticky blurred header, `NavUser`, and gradient KPI `MetricCards` directly in the Vite + React 19 + Tailwind v4 SPA (no Next.js or unused demo libraries).
  - Separate standard-user and admin layouts: standard users see a no-sidebar centered portal (`Account` with KPI cards, one-click copy `Connect` commands for `heph login <origin>`, `heph skills install`, and `<origin>/mcp`, plus Kueue quota bars; and `Billing`); admins land directly on `/admin/cluster` with the inset sidebar (`Admin` + `My Account` groups).
  - Delete `web/src/pages/workloads.tsx`, `web/src/components/terminal-dialog.tsx`, and `web/src/components/log-dialog.tsx`, and remove `@xterm/xterm` and `@xterm/addon-fit` from `web/package.json` while keeping all backend workload & DevPod proxy APIs untouched.

### T33. Admin Console Polish, Tests & Embedded Build Verification
- **Status**: `[x]`
- **Packages**: `web/`, `internal/webui/`, `docs/`
- **Scope**:
  - Enhance Admin pages with `studio-admin` cards/tables: add top cluster KPI `MetricCards` on `Cluster & GPUs`; add search/status filter and `Balance` / `Billing` columns on `Users & Tenants`; align `Catalog` Flavor `supported_kinds` defaults with `job, jobset, devpod, workflow` and display `$/hr` and `~$/mo` pricing; add keyword filtering on `Audit`.
  - Update Vitest test suite (`web/src/dashboard.test.tsx`) to cover standard-user portal isolation, Connect snippets, admin default routing to `/admin/cluster`, and enhanced admin tables; verify `npm test`, `npm run build`, `go test -count=1 ./...`, and live dev k3s deployment.

### T34. OAuth2 Sign-in Redesign and Immutable Tenant Avatars
- **Status**: `[x]`
- **Packages**: `web/`, `internal/store/`, `internal/directory/`, `internal/server/`, `pkg/api/`
- **Scope**:
  - Adopt the centered `login-page-01` layout, theme-aware geometry, and shared theme switcher for the OAuth2-only sign-in page.
  - Persist immutable tenant avatar seeds and sources, prefer Gravatar, and bundle deterministic DiceBear Notionists for offline use.
  - Initialize avatars silently on sign-in or local account creation and upload the first accepted PNG once to managed Gitea.

---

## Phase 11: Unified Artifact Storage (`heph artifact`), Three-Tier RWX PVC Model & Built-in RustFS Removal

### T35. Remove Built-in RustFS & Demote Object Storage to Optional External S3
- **Status**: `[x]`
- **Paths**: `deploy/base/object-storage/`, `deploy/overlays/dev-k3s-cpu/`, `deploy/overlays/prod-gpu/`, `docs/operations.md`
- **Scope**:
  - Delete `deploy/base/object-storage/` (`rustfs.yaml`, `kustomization.yaml`, `secret.example.yaml`) and remove built-in RustFS resources, Ingresses, NetworkPolicies, and PVC patches from `dev-k3s-cpu` and `prod-gpu` overlays.
  - Set `object_storage.enabled: false` by default in overlay configs while documenting optional external S3 setup (self-hosted RustFS, MinIO, AWS S3, OSS, R2).
  - Verify all Kustomize overlays render cleanly with `kustomize build`.

### T36. 50Gi Workspace Cap, `storage_pool` Config, Artifact DTOs & DB Schema
- **Status**: `[x]`
- **Packages**: `internal/config/`, `pkg/api/`, `internal/store/`
- **Scope**:
  - Enforce a hard `<= 50Gi` validation cap on `tenant.workspace_pvc.size` (defaulting to `50Gi`, `ReadWriteMany` when backed by an RWX StorageClass) while keeping `.cache` (`UV_CACHE_DIR`, `PIP_CACHE_DIR`, `HF_HOME`) inside `/workspace`.
  - Add StorageClass-agnostic `storage_pool` config (`shared_storage_class`, `private_artifacts_default_size`, `require_public_approval` defaulting to `true`).
  - Define `Artifact` (`type: "dataset" | "model"`), `ArtifactVersion`, `DataBinding` (`artifact:`, `run:`), `PublishArtifactRequest`, and `ApprovalDecision` DTOs in `pkg/api/artifacts.go`.
  - Add idempotent DB migrations (`artifacts`, `artifact_versions`, `platform_settings`) and store methods with unit tests covering default approval flow, admin approval/rejection, and admin toggle to auto-approve.

### T37. Three-Tier PVC Reconciler, Strict `--bind` Permissions & Publish Copy Job
- **Status**: `[x]`
- **Packages**: `internal/tenant/`, `internal/k8s/`, `internal/server/`
- **Scope**:
  - Reconcile per-tenant `workspace-pvc` (`<= 50Gi`), `private-artifacts-pvc` (RWX, quota-counted), and `public-artifacts-ro` (ROX mapping to `hephaestus-system/public-artifacts-pvc`, not quota-counted).
  - Extend `internal/k8s/storage.go` to resolve `--bind` across Jobs, JobSets, DevPods, and Workflows: allow `rw`/`ro` for an owner's private artifacts; enforce `ReadOnly: true` and return `403` on `rw` requests for any public artifact or `run:<job-id>` historical working directory.
  - Implement `/api/v1/artifacts` CRUD (`?type=dataset|model`), publish workflow (copying approved versions from tenant `private-artifacts-pvc` into `public-artifacts-pvc` via a short-lived control-plane Copy Job with hardlink/reflink dedup for new versions), and `/api/v1/admin/artifacts/pending`, `/approve`, `/reject`, and `/api/v1/admin/storage/settings`.

### T38. `heph artifact` CLI, MCP Tools, Admin Approval UI & Live Cluster Verification
- **Status**: `[x]`
- **Packages**: `cmd/heph/`, `internal/mcp/`, `web/`, `skills/`
- **Scope**:
  - Add `heph artifact create|ls|import|publish|delete` (`--type dataset|model`) and `--bind` support on `heph run`, `heph dev create`, and `heph workflow submit`.
  - Expose corresponding MCP tools (`list_artifacts`, `create_artifact`, `publish_artifact`, `delete_artifact`) and update `skills/next-hephaestus/SKILL.md`.
  - Add Admin Console public artifact approval panel + global `require_public_approval` toggle, and user portal Artifact listing (`Dataset` / `Model` filter).
  - Verify full Go + Web test suites and end-to-end live testing on `terenceliu@100.88.135.20`.
