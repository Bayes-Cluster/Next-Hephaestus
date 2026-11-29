# Next-Hephaestus

An **agent-native, compute-separated Kubernetes compute platform** for AI and ML engineering teams.

Built on CNCF and Kubernetes primitives — **Gitea** (Git + OIDC), **Kueue** (quota admission & queueing), **HAMi** (vGPU slicing), **JobSet** (distributed workloads), **Argo Workflows**, and **JuiceFS** — Next-Hephaestus lets engineers and AI agents (via [Codeg](https://github.com/spacering-net/codeg) or any MCP client) submit interactive and distributed workloads from their local codebase without distributing `kubeconfig` or building business Docker images on every edit.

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

## CLI and Agent Setup

Run `heph login [url]` to sign in. Bare hostnames use HTTPS. The CLI saves the server URL locally, and `heph logout` clears local credentials. View defaults with `heph config get`, set them with `heph config set default_flavor=cpu-small default_image=pytorch-cpu`, or remove them with `heph config unset default_image`. For launches, explicit flags override `.heph.yaml` profiles, which override user config. The server uses the first compatible flavor and first configured image in the catalog for any remaining defaults.

```bash
heph dev create studio --on-idle off
heph dev get studio --show-metrics
heph dev update studio --on-idle stop --idle-timeout-minutes 15
heph skills install -a claude-code,codex,gemini
```

Use `heph skills uninstall` to remove the embedded skill. Both skill commands detect installed agents when `--agent` is omitted.

Run `heph mcp` for local stdio MCP. A server with an OAuth issuer configured publishes issuer discovery metadata for remote HTTP MCP.

```bash
claude mcp add --transport http next-hephaestus 'https://<server>/mcp'
```
