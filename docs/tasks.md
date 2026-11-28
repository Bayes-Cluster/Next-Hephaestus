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
