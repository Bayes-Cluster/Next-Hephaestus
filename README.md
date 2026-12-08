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

> [!NOTE]
> This repository is iterating rapidly, so expect potential breaking changes.

## Key Features

### Compute Workloads
- **Development / Compute Separation**: Keep code on your local machine; submit runs using a Git commit SHA plus an optional local `git diff` patch on top of reusable base images with persistent dependency caches (`uv`, `pip`, HuggingFace).
- **Batch & Distributed Training**: Run single-node scripts and multi-node distributed training through one `Job` kind (`--replicas`) with coordinated networking, shared memory (`/dev/shm`), and node-local scratch storage (`/scratch`).
- **Interactive DevPods**: Launch persistent development environments with web/port proxying, interactive TTY shells, non-TTY command execution for agents, live flavor resizing, `.gitignore`-aware incremental workspace sync (`heph sync`), and configurable idle policies (`--on-idle stop|delete|off`) and maximum runtime limits (`--max-runtime`).
- **DAG Pipeline Orchestration**: Submit sequential step pipelines or multi-stage DAG workflows with per-node status tracking, live log streaming, and cancellation.
- **Unified Compute Profiles**: Abstract CPU, fractional vGPU, exclusive GPU, and MIG resources behind operator-managed flavors and launch profiles (`heph.yaml`).

With the [Argo Pod cleanup settings](docs/operations.md#argo-workflow-pod-cleanup) enabled,
`heph workflow logs NAME` can read Pod logs until the scheduled cleanup one hour
after the Workflow finishes, including failed runs. `heph workflow get NAME`
continues to show terminal Workflow and node status after Pod cleanup.

### Agent-Native CLI & MCP
- **Single `heph` Binary**: Provides a human-friendly terminal CLI (with `--json` output for scripting) and a built-in stdio MCP server (`heph mcp`).
- **Remote Streamable HTTP MCP**: Exposes `/mcp` directly on the control plane with OAuth 2.0 Protected Resource Metadata discovery for zero-install agent onboarding.
- **Embedded Agent Skill**: Ships with `heph skills install` to automatically install platform guidance into local AI coding agents (Claude Code, Codex, Gemini, and more).

### Storage, Artifacts & Secrets
- **Unified Artifact Management (`heph artifact`)**: Create, version, mount, and share `dataset` and `model` artifacts across a StorageClass-agnostic three-tier persistent storage model — a lightweight per-user `/workspace` (capped at `<= 50Gi` for code and dependency caches), isolated per-user private artifacts, and a cluster-wide zero-copy read-only public artifact pool (not counted against consumer quotas).
- **Strict Data Binding & Public Approval**: Bind your own private artifacts read-write or read-only (`--bind artifact:me/<name>@v1:/path:rw`), while public artifacts and historical run directories are strictly read-only. Publishing artifacts to `public` goes through an admin approval workflow by default (toggleable to auto-approve in the Admin Console). Withdrawing a request, unpublishing, deleting a version, and deleting an artifact are status changes: the files already published stay on the shared public pool and are not reclaimed, so mounts of running workloads keep serving them.
- **Self-Service Volumes & Optional External S3**: Create and resize persistent volumes under operator quotas (`heph volume`), and optionally connect external S3-compatible object storage for imports, exports, and archival without bundling an object store in the cluster.
- **Tenant Secrets Vault**: Manage encrypted environment secrets (`heph secret`) and inject them into workloads without exposing plaintext values to AI agents.

### Multi-Tenancy, Governance & Billing
- **Zero-`kubeconfig` Isolation**: Every authenticated user maps deterministically to an isolated tenant namespace (`u-<username>`), quota queue, storage boundary, and network isolation policy.
- **Flexible Identity & Directory**: Ships with built-in OIDC + Git hosting out of the box and supports plugging in external corporate OIDC identity providers.
- **Resource Metering & Credit Billing**: Minute-level GPU/vGPU/CPU/memory metering, versioned dynamic image/flavor catalogs and rate cards, showback or prepaid ledger modes, arrears protection (`billing_hold`), and cursor-resumable SSE platform event streams.
- **Embedded Web Console**: Role-separated web interface embedded in the control plane binary — a streamlined Account & Billing portal for standard users and an Admin Console for cluster capacity, tenant governance, catalog/pricing, and audit logs.

---

## Quick Start

**Single Linux server?** One command boots everything — k3s, JobSet, Kueue, the
out-of-band Secrets and this release; a GPU server also gets HAMi and the
fractional-GPU queue with `--gpu`. Re-running it converges; existing
configuration is never overwritten:

```bash
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install-k3s.sh | sudo bash -s --
# GPU server: ... | sudo bash -s -- --gpu    real domain: --domain heph.example.com
```

`scripts/install-k3s.sh --help` lists every flag. The steps below are the
manual path for multi-node clusters and existing Kubernetes.

### 1. Deploy the Control Plane (Helm)

The Helm chart under `charts/next-hephaestus` converges the deployment into
one `values.yaml` per scenario:

| Scenario values | Target Environment | Guide |
| --- | --- | --- |
| `values-dev-cpu.yaml` | Single/multi-node CPU dev cluster (SQLite PVC) | [Chart README](charts/next-hephaestus/README.md) |
| `values-dev-gpu.yaml` | Single-node k3s GPU server with HAMi scheduling (SQLite PVC) | [Chart README](charts/next-hephaestus/README.md) |
| `values-prod-hami.yaml` | Production GPU cluster with HAMi scheduling (SQLite PVC) | [Chart README](charts/next-hephaestus/README.md) |
| `values-prod-gpu.yaml` | Production GPU cluster (PostgreSQL + TLS + optional external S3) | [Operations Guide](docs/operations.md) |

```bash
# Create the out-of-band Secrets, then install with the scenario values
helm upgrade --install heph charts/next-hephaestus \
  -n hephaestus-system --create-namespace \
  -f charts/next-hephaestus/values-dev-cpu.yaml
```

### 2. Install the `heph` CLI

Three channels: **edge** (every merge to `master`), **nightly** (built daily at 02:00 UTC, also available as the server image tags `nightly-<YYYYMMDD>` and `nightly`) and **stable** (tagged releases, the default):

```bash
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install.sh | sh
# latest master build:
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install.sh | sh -s -- --edge
# latest nightly build:
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install.sh | sh -s -- --nightly
```

Or build from source:

```bash
make build-heph
./bin/heph --version
```

`heph version` and `heph --version` print the build version. The CLI and its stdio MCP server use the same version, and the remote MCP server reports the control plane's build version. Builds default to `dev`. To set a local build version, use `make build VERSION=v1.2.3` or pass `--build-arg VERSION=v1.2.3` to `docker build`. GitHub Releases use the release tag for the CLI and server image.

### 3. Sign In & Configure Defaults

```bash
# Authenticate via OAuth2 PKCE (bare hostnames default to HTTPS)
heph login https://heph.example.com

# Inspect your identity, available flavors, images, and quotas
heph whoami
heph flavors
heph images
heph quota

# Save local defaults (precedence: CLI flags > heph.yaml > user config > server defaults)
heph config set default_flavor=cpu-small default_image=pytorch-cpu
```

### 4. Run Workloads, DevPods & Artifacts

#### Train a linear regression model on CPU

Choose a [regression example](examples/) and run it from the
repository root after signing in. Hephaestus clones your current commit from
`origin`, so push any local commits to an HTTPS remote the cluster can access,
such as `https://git.example.com/team/next-hephaestus.git`.

```bash
framework=jax  # jax, pytorch, or sklearn
heph run --name "regression-$framework" --flavor cpu-small --image pytorch-cpu -- \
  sh -c "cd examples/$framework && python -m pip install -r requirements.txt && python -u regression.py"
```

Once the Job's Pod starts, follow the training logs.

```bash
heph logs "regression-$framework" --follow
```

#### More workload commands

```bash
# Create a private model artifact and train a batch job from the current Git repo
heph artifact create my-model --type model
heph run --dirty \
  --bind artifact:me/my-model@v1:/outputs/model:rw \
  -- python train.py --out-dir /outputs/model

# Request public release (admin-approved by default) and reuse read-only
heph artifact publish my-model --type model --version 1

# Submit a distributed training job
heph run --replicas 2 --flavor gpu-1x -- torchrun train.py

# Launch an interactive DevPod and sync local files
heph dev create studio --port 8888 --on-idle stop --idle-timeout-minutes 15

# Launch a sandbox that is deleted once idle and never runs longer than 4 hours
heph dev create sandbox --on-idle delete --idle-timeout-minutes 15 --max-runtime 240
heph sync studio . --watch
heph dev shell studio

# Sync local files, then rerun in the warm DevPod instead of queueing a job
heph dev exec --sync studio -- python train.py
```

For an ordinary job, use `heph run --timeout 3600 --retries 2 -- python train.py`.
The optional deadline is in seconds. It starts when Kueue admits and unsuspends the job.
For a single replica it covers every attempt of that activation; for `--replicas > 1`
a restarted attempt gets a fresh deadline, so the total wall time can reach
`--retries + 1` times the deadline. Queue time is excluded. Kubernetes
resets the deadline timer when a suspended Job resumes.
Retries range from 0 to 5 and default to 0. With one replica they are per-Pod
retries; with multiple replicas a failed rank recreates the whole group in place
while Kueue keeps its admission, up to the retry budget.
With retries enabled, every Pod gets a fresh checkout. On shared storage,
write checkpoints and artifacts to `$HEPH_RUN_DIR` to retain them across attempts.
The Git credential that `heph run` submits for the checkout expires after one
hour, so a retry or restart created later than that hangs in `ContainerCreating`
on private or managed repositories — rerun instead.
The maximum deadline is 9,223,372,036 seconds.
The `--wait-timeout` flag from #78 governs client-side waiting after submission.

In the project root, use `heph.yaml` to define a launch profile:

```yaml
profiles:
  train:
    setup: pip install numpy
    run: python train.py
```

`heph dev exec --sync studio -- <cmd>` uploads the current directory to the working directory (`-w`, default `/workspace`) before the command, so an edit can be rerun without queueing or a cold start.

`heph dev create studio --profile train` runs `setup` once after the new DevPod becomes ready, before any `heph sync`. If setup fails, the CLI reports the error and leaves the DevPod available for inspection. `heph run --profile train` submits `run` as a job, and `heph run --dev studio --profile train` uploads the current directory to that DevPod and streams `run` there instead. An explicit command after `--` overrides `run`. Both fields use `/bin/sh -c`. Jobs run only `run`, so put dependency installation in `run` or the job image.

Use `active_deadline_seconds` and `backoff_limit` in a named `heph.yaml` launch
profile, the submission API, or MCP `submit_job`. Explicit CLI flags override
profile values. Job names are DNS-1035 labels (lowercase letter first) of at
most `47 - digits(replicas - 1)` characters — 46 for up to 10 replicas.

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

## License

Released under the [Apache License 2.0](LICENSE).

## Security

See [SECURITY.md](SECURITY.md) for supported versions and how to report vulnerabilities privately.
