# Next-Hephaestus

An **agent-native, compute-separated Kubernetes compute platform** for AI and ML engineering teams.

Built on CNCF and Kubeflow primitives — **Gitea** (Git + OIDC), **Kueue** (quota admission & queueing), **HAMi** (vGPU slicing), **Kubeflow Training Operator** (`PyTorchJob`), **Argo Workflows**, and **JuiceFS** — Next-Hephaestus lets engineers and AI agents (via [Codeg](https://github.com/spacering-net/codeg) or any MCP client) submit interactive and distributed workloads from their local codebase without distributing `kubeconfig` or building business Docker images on every edit.

## Key Capabilities

- **Development / Compute Separation**: Code stays on the user's machine; jobs run from a Git commit SHA plus an optional local `git diff` patch on top of reusable base images with persistent `uv` / `pip` / HuggingFace caches.
- **Built-in Gitea (Git + OIDC)**: Ships an internal Gitea instance by default for both private Git hosting and OIDC/OAuth2 authentication (swappable for external GitLab or corporate OIDC).
- **Zero-`kubeconfig` Multi-Tenancy**: Clients hold only an OAuth JWT. The control plane maps every user deterministically to an isolated `u-<username>` namespace, Kueue `LocalQueue`, and JuiceFS `subdir` PVCs.
- **Unified Compute Profiles Across Cluster Generations**: The same profile schema works on CPU-only test clusters (`v1.36.5+k3s1`) and GPU production clusters (`v1.33.7` with classic HAMi Device Plugin or `v1.36+` with HAMi DRA compatibility mode + Kueue `ResourceTransformation`).
- **Agent-Native CLI & MCP**: A single `heph` binary provides both a human CLI and a standard stdio MCP server (`heph mcp`), paired with `skills/next-hephaestus/SKILL.md` for zero-modification integration with Codeg, Claude Code, Codex, and other MCP-capable agents.

## Documentation

- [Architecture Specification](docs/architecture.md)
- [Engineering Roadmap & Tasks](docs/tasks.md)
- [Control Plane Configuration Example](configs/server.example.yaml)
- [Agent Skill Guide](skills/next-hephaestus/SKILL.md)
- [Dev Deployment (CPU k3s)](deploy/overlays/dev-k3s-cpu/README.md)
- [Production Deployment (Kubernetes 1.33 + HAMi + Kueue + JuiceFS)](deploy/overlays/prod-k8s-hami/README.md)

## Quick Build & Test

```bash
make build
make test
```
