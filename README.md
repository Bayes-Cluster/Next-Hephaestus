<div align="center">

<img src="docs/assets/logo.svg" alt="Hephaestus Logo" width="96" height="96" />

# Hephaestus

**An agent-native, compute-separated Kubernetes compute platform for AI and ML engineering teams.**

English | [简体中文](README-zh.md)

[![CI](https://github.com/Bayes-Cluster/Next-Hephaestus/actions/workflows/ci.yml/badge.svg)](https://github.com/Bayes-Cluster/Next-Hephaestus/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Bayes-Cluster/Next-Hephaestus?include_prereleases&label=release)](https://github.com/Bayes-Cluster/Next-Hephaestus/releases)
[![Go Version](https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white)](go.mod)
[![Container Image](https://img.shields.io/badge/GHCR-hephaestus--server-2496ED?logo=docker&logoColor=white)](https://github.com/Bayes-Cluster/Next-Hephaestus/pkgs/container/hephaestus-server)
[![MCP Ready](https://img.shields.io/badge/MCP-stdio%20%26%20Streamable%20HTTP-7C3AED)](#agent-native-cli--mcp)

</div>

---

Next-Hephaestus lets engineers and AI agents run interactive GPU environments, single-node and distributed training jobs, and DAG pipelines directly from a local codebase — without distributing `kubeconfig` files or rebuilding container images on every code edit.

## Key Features

### Compute Workloads
- **Development / Compute Separation**: Keep code on your local machine; submit runs using a Git commit SHA plus an optional local `git diff` patch on top of reusable base images with persistent dependency caches (`uv`, `pip`, HuggingFace).
- **Batch & Distributed Training**: Run single-node scripts (`job`) or multi-node distributed training (`jobset`) with coordinated networking, shared memory (`/dev/shm`), and node-local scratch storage (`/scratch`).
- **Interactive DevPods**: Launch persistent development environments with web/port proxying, interactive TTY shells, non-TTY command execution for agents, live flavor resizing, `.gitignore`-aware incremental workspace sync (`heph sync`), and configurable idle auto-stop policies (`--on-idle stop|off`).
- **DAG Pipeline Orchestration**: Submit sequential step pipelines or multi-stage DAG workflows with per-node status tracking, live log streaming, and cancellation.
- **Unified Compute Profiles**: Abstract CPU, fractional vGPU, exclusive GPU, and MIG resources behind operator-managed flavors and launch profiles (`.heph.yaml`).

### Agent-Native CLI & MCP
- **Single `heph` Binary**: Provides a human-friendly terminal CLI (with `--json` output for scripting) and a built-in stdio MCP server (`heph mcp`).
- **Remote Streamable HTTP MCP**: Exposes `/mcp` directly on the control plane with OAuth 2.0 Protected Resource Metadata discovery for zero-install agent onboarding.
- **Embedded Agent Skill**: Ships with `heph skills install` to automatically install platform guidance into local AI coding agents (Claude Code, Codex, Gemini, and more).

### Storage, Data & Secrets
- **Self-Service Persistent Volumes**: Create, resize, mount, and delete tenant-owned persistent volumes under operator-defined storage classes and quotas.
- **S3-Compatible Object Storage**: Built-in or external S3 support with strict per-tenant prefix isolation, presigned direct uploads/downloads (`heph data`), read-only workload prefetch (`s3://`, `ext-s3://`), and durable workspace/volume exports.
- **Unified Mount Protocol**: Mount user volumes (`vol:`), shared read-only datasets (`dataset:`), and S3 prefixes consistently across jobs, DevPods, and pipelines.
- **Tenant Secrets Vault**: Manage encrypted environment secrets (`heph secret`) and inject them into workloads without exposing plaintext values to AI agents.

### Multi-Tenancy, Governance & Billing
- **Zero-`kubeconfig` Isolation**: Every authenticated user maps deterministically to an isolated tenant namespace (`u-<username>`), quota queue, storage boundary, and network isolation policy.
- **Flexible Identity & Directory**: Ships with built-in OIDC + Git hosting out of the box and supports plugging in external corporate OIDC identity providers.
- **Resource Metering & Credit Billing**: Minute-level GPU/vGPU/CPU/memory metering, versioned dynamic image/flavor catalogs and rate cards, showback or prepaid ledger modes, arrears protection (`billing_hold`), and cursor-resumable SSE platform event streams.
- **Embedded Web Console**: Role-separated web interface embedded in the control plane binary — a streamlined Account & Billing portal for standard users and an Admin Console for cluster capacity, tenant governance, catalog/pricing, and audit logs.

---

## Quick Start

### 1. Deploy the Control Plane (Kustomize)

The repository includes Kustomize bases and environment overlays under `deploy/`:

| Overlay | Target Environment | Guide |
| --- | --- | --- |
| `deploy/overlays/dev-k3s-cpu` | Single/multi-node CPU dev cluster | [Dev Deployment Guide](deploy/overlays/dev-k3s-cpu/README.md) |
| `deploy/overlays/prod-k8s-hami` | Production GPU cluster (SQLite PVC) | [Production Deployment Guide](deploy/overlays/prod-k8s-hami/README.md) |
| `deploy/overlays/prod-gpu` | Production GPU cluster (PostgreSQL + TLS + S3) | [Operations Guide](docs/operations.md) |

```bash
# Render and apply an overlay after configuring domains, storage classes, and secrets
kubectl apply -k deploy/overlays/dev-k3s-cpu
```

### 2. Install the `heph` CLI

Download a prebuilt binary for macOS or Linux from [GitHub Releases](https://github.com/Bayes-Cluster/Next-Hephaestus/releases), or build from source:

```bash
make build-heph
./bin/heph --help
```

### 3. Sign In & Configure Defaults

```bash
# Authenticate via OAuth2 PKCE (bare hostnames default to HTTPS)
heph login https://heph.example.com

# Inspect your identity, available flavors, images, and quotas
heph whoami
heph flavors
heph images
heph quota

# Save local defaults (precedence: CLI flags > .heph.yaml > user config > server defaults)
heph config set default_flavor=cpu-small default_image=pytorch-cpu
```

### 4. Run Workloads & DevPods

```bash
# Submit a batch job from the current Git repo (including uncommitted local edits)
heph run --dirty -- python train.py

# Submit a distributed training job
heph run --kind jobset --replicas 2 --flavor gpu-1x -- torchrun train.py

# Launch an interactive DevPod and sync local files
heph dev create studio --port 8888 --on-idle stop --idle-timeout-minutes 15
heph sync studio . --watch
heph dev shell studio
```

### 5. Connect AI Agents (MCP & Skills)

```bash
# Install the embedded skill into detected local agents (or specify -a claude-code,codex,gemini)
heph skills install

# Option A: Local stdio MCP (supports local Git inspection & dirty diff submission)
heph mcp

# Option B: Remote Streamable HTTP MCP (zero local proxy required)
claude mcp add --transport http next-hephaestus 'https://heph.example.com/mcp'
```

---

## Development

```bash
# Build embedded Web UI, control plane server, and heph CLI
make build

# Run Go test suite with race detector
make test

# Run web frontend tests
npm --prefix web test
```

## Documentation

- [Architecture Specification](docs/architecture.md)
- [Production Operations Guide](docs/operations.md)
- [Engineering Roadmap & Tasks](docs/tasks.md)
- [Server Configuration Reference](configs/server.example.yaml)
- [Agent Skill Reference](skills/next-hephaestus/SKILL.md)
