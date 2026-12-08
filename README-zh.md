<div align="center">

<img src="docs/assets/logo.svg" alt="Hephaestus Logo" width="96" height="96" />

# Hephaestus

**面向 AI 与 ML 工程团队的 Agent 原生、开发与算力分离 Kubernetes 计算平台。**

[English](README.md) | 简体中文

[![CI](https://github.com/Bayes-Cluster/Next-Hephaestus/actions/workflows/ci.yml/badge.svg)](https://github.com/Bayes-Cluster/Next-Hephaestus/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Bayes-Cluster/Next-Hephaestus?include_prereleases&label=release)](https://github.com/Bayes-Cluster/Next-Hephaestus/releases)
[![Go Version](https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white)](go.mod)
[![Container Image](https://img.shields.io/badge/GHCR-hephaestus--server-2496ED?logo=docker&logoColor=white)](https://github.com/Bayes-Cluster/Next-Hephaestus/pkgs/container/hephaestus-server)
[![MCP Ready](https://img.shields.io/badge/MCP-stdio%20%26%20Streamable%20HTTP-7C3AED)](#agent-原生-cli-与-mcp)

</div>

---

Next-Hephaestus 让工程师和 AI Agent 直接从本地代码库提交交互式开发环境、单机/分布式训练任务以及 DAG 工作流——无需向用户分发 `kubeconfig`，也无需在每次修改代码后重新构建业务镜像。

> [!NOTE]
> 本仓库正在快速迭代中，可能存在破坏性变更（breaking changes）。

## 核心功能

### 算力工作负载
- **开发与算力分离**：代码保留在本地，提交任务时仅传递 Git commit SHA 与可选的本地 `git diff` 补丁，直接运行在可复用的基础镜像之上，并共享持久化依赖缓存（`uv`、`pip`、HuggingFace）。
- **批处理与分布式训练**：统一以 `Job` 概念提交（`--replicas`），覆盖单机脚本与多节点分布式训练，内置分布式通信环境变量、受控共享内存（`/dev/shm`）与节点本地临时存储（`/scratch`）。
- **交互式 DevPod**：支持 Web/端口代理、交互式终端、面向 Agent 的非交互式命令执行、在线规格升降配、遵循 `.gitignore` 的本地增量同步（`heph sync`），以及可按实例配置的空闲策略（`--on-idle stop|delete|off`，空闲后休眠或销毁）与最长运行时限（`--max-runtime`）。
- **DAG 流水线编排**：支持顺序步骤与多阶段 DAG 工作流，提供节点级状态查询、实时日志流式拉取与运行中终止。
- **统一算力规格抽象**：将 CPU、显存/算力切分 vGPU、整卡独占 GPU 与 MIG 等资源统一封装为平台算力规格（Flavor）与可复用启动配置（`heph.yaml`）。

### Agent 原生 CLI 与 MCP
- **单一 `heph` 二进制**：同时提供面向终端用户的渲染式 CLI（支持全局 `--json` 输出）和标准 stdio MCP 服务（`heph mcp`）。
- **远程 Streamable HTTP MCP**：控制面直接暴露 `/mcp` 端点，支持 OAuth 2.0 Protected Resource Metadata 自动发现，AI 客户端可零安装直接接入。
- **内置 Agent Skill**：通过 `heph skills install` 一键将平台操作技能安装到本地 AI 编程助手（Claude Code、Codex、Gemini 等）。

### 存储、Artifact 与凭据管理
- **统一 Artifact 管理（`heph artifact`）**：基于 StorageClass 无关的三层持久化存储模型统一管理 `dataset` 与 `model`——每用户轻量级代码工作区 `/workspace`（上限 `≤ 50Gi`，含个人 `.cache` 缓存）、隔离的私有 Artifact 池，以及全集群零拷贝只读公共 Artifact 池（不计入使用者存储配额）。
- **严格数据绑定与公开审批**：本人私有 Artifact 支持读写或只读挂载（`--bind artifact:me/<name>@v1:/path:rw`），他人公开 Artifact 与历史执行工作目录强制只读；公开发布默认需管理员审批，管理员可在控制台切换为免审批。
- **自助持久化卷与可选外部 S3**：支持在配额内自助创建/扩容持久化卷（`heph volume`），并可按需接入外部 S3 兼容对象存储用于数据导入导出，无需在集群内强制部署内置对象存储。
- **租户密钥保险箱**：支持管理加密环境变量密钥（`heph secret`）并注入工作负载，向 AI Agent 仅暴露键名元数据，避免明文泄漏。

### 多租户治理、计费与 Web 控制台
- **零 `kubeconfig` 多租户隔离**：每个认证用户确定性映射到独立的租户命名空间（`u-<username>`）、配额队列、存储边界与网络隔离策略。
- **灵活的身份与目录接入**：默认开箱自带 Git 与 OIDC 身份认证，也支持无缝对接外部企业 OIDC 身份源。
- **精细化计量与信用计费**：支持分钟级 GPU/vGPU/CPU/内存用量计量、版本化动态镜像/规格目录与费率表、Showback 与预付费账本模式、欠费自动限制与充值恢复，以及可断点续传的 SSE 平台事件流。
- **内嵌 Web 控制台**：单一控制面镜像内置前端界面，按角色分离——普通用户使用极简的账户与账单门户，管理员使用集群资源、租户治理、目录费率与审计日志后台。

---

## 快速开始

**只有一台 Linux 服务器？** 一条命令拉起全部组件 —— k3s、JobSet、Kueue、带外
Secret 与本发布；GPU 服务器加 `--gpu` 自动安装 HAMi 并建分片 GPU 队列。重复执行
幂等收敛，不覆盖已有配置：

```bash
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install-k3s.sh | sudo bash -s --
# GPU 服务器加 --gpu；自有域名加 --domain heph.example.com
```

全部参数见 `scripts/install-k3s.sh --help`。下方步骤是多节点集群与既有
Kubernetes 的手动路径。

### 1. 部署控制面（Helm）

`charts/next-hephaestus` Helm Chart 将部署收敛为每场景一份 `values.yaml`：

| 场景配置 | 适用环境 | 部署文档 |
| --- | --- | --- |
| `values-dev-cpu.yaml` | 开发/测试 CPU 集群（SQLite 持久卷） | [Chart 说明](charts/next-hephaestus/README.md) |
| `values-dev-gpu.yaml` | 单节点 k3s GPU 服务器（HAMi 调度，SQLite 持久卷） | [Chart 说明](charts/next-hephaestus/README.md) |
| `values-prod-hami.yaml` | 生产 GPU 集群（HAMi 调度，SQLite 持久卷） | [Chart 说明](charts/next-hephaestus/README.md) |
| `values-prod-gpu.yaml` | 生产 GPU 集群（PostgreSQL + TLS + 可选外部对象存储） | [生产运维手册](docs/operations.md) |

```bash
# 先创建带外 Secret，再按场景 values 安装
helm upgrade --install heph charts/next-hephaestus \
  -n hephaestus-system --create-namespace \
  -f charts/next-hephaestus/values-dev-cpu.yaml
```

### 2. 安装 `heph` CLI

三个发布渠道：**edge**（每次合入 `master` 后构建）、**nightly**（每天 02:00 UTC 构建，服务端镜像同时提供 `nightly-<YYYYMMDD>` 和 `nightly` 两个 tag）和 **stable**（tag 发布的正式版，默认安装）：

```bash
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install.sh | sh
# 安装最新 master 构建：
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install.sh | sh -s -- --edge
# 安装最新 nightly 构建：
curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install.sh | sh -s -- --nightly
```

或从源码构建：

```bash
make build-heph
./bin/heph --help
```

### 3. 登录与基础配置

```bash
# 通过 OAuth2 PKCE 登录（裸域名默认使用 HTTPS）
heph login https://heph.example.com

# 查看当前身份、可用算力规格、镜像与配额
heph whoami
heph flavors
heph images
heph quota

# 设置本地默认项（优先级：命令行参数 > heph.yaml > 用户配置 > 服务端默认）
heph config set default_flavor=cpu-small default_image=pytorch-cpu
```

### 4. 提交任务、DevPod 与 Artifact

#### 在 CPU 上训练线性回归模型

登录后，选择一个[线性回归样例](examples/)，从仓库根目录提交。
Hephaestus 会从 `origin` 克隆当前提交。提交任务前，请将本地提交推送到集群可访问的
HTTPS 远端，例如 `https://git.example.com/team/next-hephaestus.git`。

```bash
framework=jax  # 可选 jax、pytorch 或 sklearn
heph run --name "regression-$framework" --flavor cpu-small --image pytorch-cpu -- \
  sh -c "cd examples/$framework && python -m pip install -r requirements.txt && python -u regression.py"
```

Job 的 Pod 启动后，跟踪训练日志。

```bash
heph logs "regression-$framework" --follow
```

#### 更多任务命令

```bash
# 创建私有模型 Artifact，并基于当前 Git 仓库提交训练任务（--dirty 包含未提交修改）
heph artifact create my-model --type model
heph run --dirty \
  --bind artifact:me/my-model@v1:/outputs/model:rw \
  -- python train.py --out-dir /outputs/model

# 申请公开模型版本（默认需管理员审批，通过后全平台零拷贝只读复用）
heph artifact publish my-model --type model --version 1

# 提交多节点分布式训练任务
heph run --replicas 2 --flavor gpu-1x -- torchrun train.py

# 创建交互式 DevPod 并实时同步本地工作区
heph dev create studio --port 8888 --on-idle stop --idle-timeout-minutes 15

# 创建空闲即销毁、且运行不超过 4 小时的沙盒
heph dev create sandbox --on-idle delete --idle-timeout-minutes 15 --max-runtime 240
heph sync studio . --watch
heph dev shell studio

# 同步本地文件，并在热 DevPod 中重跑，无需排队新任务
heph dev exec --sync studio -- python train.py
```

在项目根目录使用 `heph.yaml` 定义启动配置：

```yaml
profiles:
  train:
    setup: pip install numpy
    run: python train.py
```

`heph dev exec --sync studio -- <cmd>` 会先把当前目录上传到工作目录（`-w`，默认 `/workspace`）再执行命令，修改后无需排队或冷启动即可重跑。

`heph dev create studio --profile train` 会在新 DevPod 就绪后、任何 `heph sync` 之前执行一次 `setup`。若 setup 失败，CLI 报告错误并保留 DevPod 供排查。`heph run --profile train` 将 `run` 作为任务提交，`heph run --dev studio --profile train` 则把当前目录上传到该 DevPod 并在其中流式执行 `run`。`--` 之后的显式命令会覆盖 `run`。两个字段均通过 `/bin/sh -c` 执行。任务只执行 `run`，依赖安装请写入 `run` 或任务镜像。

### 5. 接入 AI Agent（MCP 与 Skills）

```bash
# 自动检测并安装内置技能到本机 Agent（也可指定 -a claude-code,codex,gemini）
heph skills install

# 方式一：本地 stdio MCP（支持本地 Git 状态检查与未提交 diff 提交）
heph mcp

# 方式二：远程 Streamable HTTP MCP（无需本地代理）
claude mcp add --transport http next-hephaestus 'https://heph.example.com/mcp'
```

---

## 本地开发与测试

```bash
# 构建内嵌前端、控制面服务端与 heph CLI
make build

# 运行 Go 测试（含竞态检测）
make test

# 运行前端测试
npm --prefix web test
```

## 相关文档

- [系统架构规范](docs/architecture.md)
- [生产运维指南](docs/operations.md)
- [工程路线与任务清单](docs/tasks.md)
- [服务端配置示例](configs/server.example.yaml)
- [Agent Skill 参考说明](skills/next-hephaestus/SKILL.md)

## 许可证

本项目基于 [Apache License 2.0](LICENSE) 开源。

## 安全

漏洞上报方式与受支持版本说明见 [SECURITY.md](SECURITY.md)。
