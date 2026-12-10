# 部署指南：已有 Kubernetes 集群

> 在一个**已有的、可能共享的** Kubernetes 集群上部署 Hephaestus 的完整流程与踩坑总结。
> 单节点全新机器请用 `scripts/install-k3s.sh`（自动完成本文所有步骤）；本文面向"集群已经存在，
> 平台要装进去"的场景。所有占位符：`<公网IP>` / `<控制面节点>` / `<你的域名>` / `<auth 域名>` 等，
> 按实际环境替换。

## 0. 前置检查（部署前摸底）

对目标集群做一轮只读摸底，逐项确认——每一项都直接影响 values 怎么写：

| 检查项 | 命令 | 关注点 |
|---|---|---|
| 版本 | `kubectl version` | chart 要求 ≥1.28；**k8s <1.34 决定 Kueue 版本**（见 §2.1） |
| 节点与污点 | `kubectl get nodes -o wide` | 平台 Pod 会落在无污点的 worker；控制面节点规格是否够 |
| IngressClass | `kubectl get ingressclass` | chart 默认 `traefik`，共享集群多为 `nginx` —— values 里 `ingress.className` 要改 |
| StorageClass | `kubectl get sc` | 默认 SC 是否可扩展、支持 RWX（workspace 需要）；记下名字填进 values |
| GPU | `kubectl get nodes -o json`（allocatable）+ HAMi 是否已装 | **HAMi 版本决定指标名**（§7）；GPU 节点已有标签（如 `gpu=on`、`gpu-model=...`）可直接复用为 flavor 的 node_selector，不必打平台专属标签 |
| 端口占用 | `ss -tlnp | grep -E ':(80|443|6443)\s'` | 宿主机 80/443 是否空闲（DNAT 方案的前提） |
| 公网可达 | 从外部 `curl` 试 80/443 | 决定公网入口方案（§4） |
| 已有组件 | `helm list -A`、CRD、cert-manager issuer | 避免与现有 Prometheus/ingress/策略引擎冲突 |
| 共享占用 | namespace 列表、其他用户 | **共享集群必须给 Kueue 配租户隔离**（§2.2）；配额是平台租户的上限而非预留 |

## 1. 部署形态决策

| 决策点 | 推荐形态 | 理由与备选 |
|---|---|---|
| 数据库 | SQLite on PVC（单副本） | 多副本/已有 PostgreSQL 时改 `storage.driver: postgres` |
| Git / 对象存储 | 外部（`git.allowed_hosts` + vault 凭据绑定）；不部署内建 Gitea / S3 | 有内建需求再开 |
| 认证 | 外部 OIDC（Public client + PKCE），**不部署内建 Gitea 时 `gitea.enabled: false` 必须显式写**（chart 默认 true） | 一个 client 同时服务 web + CLI |
| 入口 | 集群已有 ingress → 用它的 IngressClass + DNAT/端口映射把公网 80/443 引到 ingress VIP；云上也可用 LB | 无公网入口时先内网/VPN 验证（`publicScheme: http` + 关 TLS），之后再补 |
| Kueue 配额 | 按 worker 实测 allocatable 设上限 | 配额只约束平台租户；其他用户绕过 Kueue，争抢时平台任务可能 Pending |
| 镜像 tag | 显式钉 release tag（**带 `v` 前缀**，如 `v0.1.0-beta`） | Chart.yaml 的 appVersion 可能是 `main`，不钉会拉滚动镜像 |

## 2. 前置依赖安装

### 2.1 JobSet + Kueue（版本按集群能力选择）

```sh
kubectl apply --server-side -f https://github.com/kubernetes-sigs/jobset/releases/download/v0.13.1/manifests.yaml

# Kueue ≥0.18 启动时要索引 DRA 的 resource.k8s.io/v1（k8s 1.34 才 GA），
# 低版本集群上 Setup 失败直接退出（CrashLoopBackOff）。探测：
if kubectl get --raw /apis/resource.k8s.io/v1 >/dev/null 2>&1; then
  KUEUE_VERSION="v0.19.0"; else KUEUE_VERSION="v0.17.8"; fi
kubectl apply --server-side -f "https://github.com/kubernetes-sigs/kueue/releases/download/${KUEUE_VERSION}/manifests.yaml"
kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=10m
```

> v0.17.8 的 manager-config schema 与 v0.19.0 兼容（fairSharing 枚举、
> `managedJobsNamespaceSelector`、`waitForPodsReady.timeout`、`resources.transformations`
> 在两个版本都存在——已逐一与各自 types.go 核对）。
> registry.k8s.io 拉镜像在部分网络下很慢，rollout 超时给足 10 分钟。

### 2.2 Kueue manager 配置收敛（共享集群的关键一步）

默认安装的 Kueue 会管理**所有 namespace** 的 Job —— 在共享集群上会接管其他用户的负载。
必须用下面的配置替换（要点）：

- `managedJobsNamespaceSelector`：只匹配带 `next-hephaestus.io/tenant` 标签的 namespace
- `integrations.frameworks`：`batch/job`、`jobset.x-k8s.io/jobset`、`pod`、`deployment`
- `fairSharing.preemptionStrategies`: `[LessThanOrEqualToFinalShare, LessThanInitialShare]`
- `waitForPodsReady.timeout: 5m`
- GPU 池加 `resources.transformations`（`nvidia.com/gpumem`/`gpucores` × gpu → `total-gpumem`/`total-gpucores`），配额按 total-* 口径写

完整文件见部署目录的 `kueue-manager-config.yaml`。应用后重启控制器：

```sh
kubectl apply -f kueue-manager-config.yaml
kubectl -n kueue-system rollout restart deploy/kueue-controller-manager
kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=10m
```

Argo Workflows 仅 pipelines 功能需要；不装不影响 Job/DevPod。

## 3. Namespace、Secrets 与证书

chart 不渲染任何 Secret，全部 out-of-band：

```sh
kubectl create namespace <platform-ns> --dry-run=client -o yaml | kubectl apply -f -

# server 签名密钥（≥32 字节；缺失则每次重启所有会话失效）
kubectl -n <platform-ns> create secret generic hephaestus-server-secrets \
  --from-literal=HEPH_WEB_SIGNING_KEY="$(openssl rand -hex 32)"
# confidential OIDC client 的 secret（public + PKCE 不需要）：
#   --from-literal=HEPH_OIDC_CLIENT_SECRET='...'

# TLS 证书 Secret（名字与 values 一致）
kubectl -n <platform-ns> create secret tls <tls-secret-name> \
  --cert=fullchain.pem --key=privkey.pem
```

证书 SAN 覆盖面：控制台域名、`*.apps.<域名>`（DevPod 预览，**必须比控制台域名低一级**——
服务端有 cookie 域隔离校验，通配符盖住控制台本身会被拒绝）、内建 Gitea 域名（如启用）。

## 4. 公网入口

按环境三选一：

1. **云主机 + 端口映射（零新组件）**：安全组放行 80/443 → 宿主机 DNAT 到 ingress 的
   VIP/NodePort。确认宿主机 80/443 空闲、VIP 从该宿主机可达：

   ```sh
   sudo iptables -t nat -A PREROUTING -p tcp -m multiport --dports 80,443 \
     -j DNAT --to-destination <ingress-vip>
   sudo iptables -t nat -A POSTROUTING -d <ingress-vip> -j MASQUERADE
   # 持久化：iptables-persistent / netfilter-persistent save
   ```

2. **Cloudflare Tunnel / frp 等隧道**：不改安全组，但要给隧道配 public hostname
   指向 ingress service；浏览器与程序两条路径都要通。
3. **云负载均衡**：新建 LoadBalancer Service（共享集群注意 LB 地址池是否还有余量）。

DNS：控制台域名 + `*.apps.<域名>`（+ Git 域名，如启用）指向入口。

> 暂不接公网：values 里 `publicScheme: http`、关 `ingress.tls.enabled`，用内网/VPN
> + hosts 条目先验证，之后再补 HTTPS 与域名（web 回调 URI 变化要在 IdP 同步改）。

## 5. OIDC（外部 IdP）配置要点 —— 每一项都踩过

以 Authentik 为例（Keycloak/其他 IdP 同理，名字不同）：

| 配置 | 正确值 | 错了的现象 |
|---|---|---|
| **Client type** | **Public**（Authentik 默认 Confidential） | CLI 直连 IdP 换 token 不带 secret → `invalid_client` |
| **Encrypted ID token / JWE** | **关闭** | id_token 变 5 段 JWE，客户端把密文当 JSON 解 → `oidc: failed to unmarshal claims: invalid character '\u00xx'`，**每次字节不同**（那是密文，不是损坏） |
| **Redirect URIs** | Strict: `https://<控制台域名>/auth/callback`；**正则**: `^http://127\.0\.0\.1:\d+/callback$` | CLI 用随机环回端口监听（RFC 8252），Strict 匹配不上；正则别写松（锚定 path），localhost 与 127.0.0.1 二选一即可 |
| **groups scope mapping** | 挂上 groups scope（Authentik 的 Property mappings） | token 无 groups claim → `groups_claim` 空、按组授权失效。验证：discovery 的 `scopes_supported` 是否出现 groups |
| **Access token validity** | ≥1h；**调短前先确认 refresh 链路可用** | 现代版 Authentik 只在请求带 `offline_access` 时签发 refresh token，短有效期叠加无 refresh = 登录周期性失效（issue #100） |
| **Issuer URL（填进 values）** | 与 discovery 返回的 `issuer` **逐字一致**（含末尾斜杠） | go-oidc 逐字比对，差一个斜杠登录即失败 |

values 侧（`config.auth`）：`issuer_url`、`client_id`、`audience`（通常 = client_id）、
`username_claim: preferred_username`、`groups_claim: groups`、`admin_usernames`（**逐字精确
匹配且大小写敏感**，代码是 `slices.Contains`）、`client_secret: ""`（public client 不需要；
confidential 时走 `HEPH_OIDC_CLIENT_SECRET` 注入而不是 values，避免明文进 ConfigMap）。

discovery 自检一条命令：

```sh
curl -s https://<auth-host>/<path>/.well-known/openid-configuration | \
  python3 -c "import json,sys; d=json.load(sys.stdin); print(d['issuer'], d['scopes_supported'])"
```

## 6. values 与安装

- 以 chart 的场景文件（`values-dev-cpu.yaml` / `values-dev-gpu.yaml` / `values-prod-*.yaml`）
  为基础叠加环境覆盖：IngressClass、StorageClass、域名、GPU 配额与 flavors、network_policy
  CIDR、OIDC。
- `config.tenant.network_policy`：`cluster_cidrs` 填 pod/service CIDR；
  `api_server_cidrs` **必须是 `/32` 单 IP**（写网段会被拒绝）；apiserver 在宿主机网络时填控制面 IP。
- GPU flavors 的 `node_selector` 复用集群已有标签（如 `gpu-model=...`），配额按 HAMi 注册的
  资源名写（HAMi 2.11+ 注册 total-*，老版本只注册 `nvidia.com/gpu`）。

```sh
helm upgrade --install <release> oci://ghcr.io/heph-ie/charts/hephaestus \
  --version <chart-version> -n <platform-ns> --create-namespace \
  -f <env>.values.yaml --timeout 15m
```

> helm 拉 OCI chart 必须显式 `--version`；`image.tag` 钉 release 镜像 tag（带 `v` 前缀）。

## 7. Telemetry（HAMi + Prometheus）

三个数据源、三个配置项（`config` 块内）：

| 配置 | 指向 | 用途 |
|---|---|---|
| `web.hami_scheduler_metrics_url` | HAMi scheduler 的 metrics Service/端口 | GPU 清单/分配/核占用（`GPUDeviceMemoryLimit/Allocated`、`GPUDeviceCore*`） |
| `web.hami_device_metrics_url` | HAMi device-plugin monitor 的 metrics 端点 | device 级显存/利用率（legacy 名 `Device_utilization`、`Device_memory_used` 等，解析器原生支持） |
| `metrics.prometheus_url` | 集群内 Prometheus（如 `http://prometheus-server.<ns>.svc:80`） | **每 Pod** 利用率（空闲检测/训练指标/计费计量）——需 Prometheus 抓取 HAMi 端点 |

端点探测（HAMi 各版本端口不同，别猜）：

```sh
kubectl -n <hami-ns> get svc | grep -i hami
kubectl get --raw /api/v1/namespaces/<hami-ns>/services/http:<svc>:<port>/proxy/metrics \
  | grep -E "^GPUDevice|^Device_memory|^hami_container" | head -10
```

Prometheus 抓取配置（chart 的 `extraScrapeConfigs`）：把 HAMi 的两个端点加为 static target。
每 Pod 利用率依赖带 `namespace/pod` 标签的 series（`hami_container_device_utilization_ratio`
或 DCGM Exporter + pod 映射）；可选 DCGM Exporter（NVIDIA chart）做更准的原生利用率。

**注意 HAMi 版本差异**：解析器按 2.11 的指标名编写。2.6 等旧版本只对**已分配的 vGPU** 输出
显存指标（空闲卡静默 → 控制台显示 unknown），且部分指标名不同（`vGPU_device_memory_limit_in_bytes`
/`HostGPUMemoryUsage`/`HostCoreUtilization`）。空白的空闲卡先对照本节排查，再决定是适配解析器
还是升级 HAMi（共享集群升级需维护窗口）。

## 8. 验证清单

```sh
kubectl -n <platform-ns> get pods                          # server Running
kubectl get clusterqueue <name>                            # Active: true
kubectl -n <platform-ns> get ingress                       # hosts + TLS secret
curl -s https://<控制台域名>/healthz                        # 200
heph login https://<控制台域名>                             # Identity 表：admin + 租户自动创建
kubectl -n <platform-ns> logs deploy/hephaestus-server | grep -iE "hami|oidc|error" | tail
```

浏览器登录后 Cluster & GPUs 页应显示节点与 GPU 清单；提一个最小 Job 冒烟（CPU 一个 + GPU
flavor 一个），确认 Kueue admit、Pod 跑通。

## 9. 踩坑实录（按发现顺序，适用性标注在括号里）

1. **`api_server_cidrs` 必须是 `/32` 单 IP**：写网段报 "must identify one IP address"，写裸 IP 报 "invalid CIDR"（所有部署）。
2. **`appsDomain` 不能覆盖控制台域名**：服务端有 cookie 域隔离校验，通配符盖住控制台会被拒；必须低一级 `*.apps.<域名>`，证书 SAN 同步多带（所有部署）。
3. **`gitea.enabled` 不部署时必须显式 false**：chart 默认 true，只删覆盖块会渲染出一套内建 Gitea（所有部署）。
4. **镜像 tag 带 `v` + OCI 安装必须显式 `--version`**（所有部署）。
5. **Kueue ≥0.18 在 k8s <1.34 上必然 CrashLoopBackOff**：启动索引 DRA `resource.k8s.io/v1`，Setup 失败即退出。探测 API 自动选版本；rollout 等待给足 10 分钟（慢网络拉镜像）。
6. **IdP 是 Confidential client 时 CLI 必挂**：CLI 直连 IdP 换 token 不带 secret → `invalid_client`。Public + PKCE 是平台要求（OAuth 2.1 本就要求所有客户端 PKCE）。
7. **JWE 加密 id_token 的假象**：`oidc: failed to unmarshal claims: invalid character '\u00xx'`（每次字节不同）不是损坏——那是 5 段 JWE 密文被当 JSON 解。诊断：本地起一个改写 discovery 的日志代理，`heph login --oidc-issuer` 指过去，dump 原始 token 响应看 JWT header（`"typ":"JWE"` 一眼定案）。
8. **改了 values 必须重跑安装**：ConfigMap 变化靠 chart 的 checksum 注解自动重启 Pod，不重跑 Pod 揣旧配置继续失败。
9. **新版 Authentik 的 refresh token 门槛**：仅当授权请求带 `offline_access` scope 才签发 refresh token；平台 scope 列表没有它 → CLI 每 access-token 有效期死一次（"token expired and refresh token is not set"），短期靠调大 IdP 的 access token validity 止血，根治见 issue #100（按 discovery 动态加 scope）。web 不受影响（服务端会话 cookie）。
10. **CLI 凭证单槽位 + 并发刷新竞态**：`~/.config/hephaestus/credentials.json` 只存最后一次登录，多集群来回切互相覆盖（"run heph login for this server"）；并发命令的 refresh 轮换锁是进程内的，可能互相吊销 refresh token。自动化场景用 API token（`heph token create`）。
11. **IdP 在 CDN/代理后面**：从集群侧每次 IdP 请求可达秒级，登录交换预算硬编码 10s——贴线。偶发登录失败先测 Pod 内到 IdP 的延迟（`kubectl run` 临时 curl Pod 探测），根治是把 auth 主机名切 DNS only 或缩短链路。
12. **HAMi 版本决定指标名**：解析器按 2.11 名字编写；旧版（如 2.6）只对已分配 vGPU 输出显存指标（空闲卡静默 → unknown），且部分指标族名字不同。空闲卡全 unknown 时先对照 §7 的探测命令确认，再选适配解析器或升级 HAMi（共享集群要有维护窗口）。
14. **`nvidia.com/gpu` allocatable 是 vGPU 副本数，不是物理卡数**（HAMi vGPU 模式，每物理卡注册 N 个副本）：控制台把副本当卡展示，"20 GPUs" 可能只是 2 张物理卡。容量判断要看 HAMi 指标里**物理卡的显存池剩余**（`GPUDeviceMemoryAllocated` vs `Limit`）—— 一个不带 gpumem 的 Pod 请求会按整卡分配，占满后同卡所有切片 flavor 全部 NodeUnfitPod，尽管 kube 侧显示还有空闲 GPU。调度失败报 `NodeUnfitPod` 时：查 HAMi 节点注解（`hami.io/node-nvidia-register`）确认物理卡数，再查每卡的 allocated/limit。
15. **admin 匹配逐字精确**：`admin_usernames`/`admin_groups` 大小写敏感（`slices.Contains`），必须与 token claim 完全一致。
16. **共享集群加装平台前先摸底**：MetalLB 地址池耗尽（新 LoadBalancer 会 Pending）、cert-manager 只有 selfsigned issuer（TLS 要手供证书）、已有用户的 namespace/任务——避免上线即冲突。
17. **GPU flavor 的 cpu/memory 请求必须适配目标节点的余量**：带 `node_selector` 的 flavor 只能落在一组确定的节点上，请求超余量就是 `Insufficient cpu`（报错来自调度器而不是 GPU 层，容易误判成 HAMi 问题）。先查目标节点 `kubectl describe node` 的 Allocated resources（共享集群上其他用户和系统组件会占掉不少），再定 flavor 的 cpu/memory；小卡节点（6 核级别）上 4 核请求基本必挂。flavor 调整后要重建 DevPod——已渲染的 Pod 不会自动改 spec。
18. **改 values 里的 `config.flavors`/`config.images` 不会更新已有部署**：目录（images/flavors/费率）持久化在数据库里，`SeedCatalog` 只在全新数据库（rate_card_versions 为空）时种子一次，之后重启 Pod / 重跑 helm upgrade 都不会覆盖已有条目（防运营数据被意外覆盖的设计）。存量库上改 flavor/image 走**管理控制台的 Catalog 页**（或 admin API `MutateFlavor`）；改完重建 DevPod/Job 生效。"重跑 install.sh 就能改 flavor" 是错误认知。
19. **GPU 节点上 `nvidia-smi` 报 `Driver/library version mismatch` = 一切 GPU 调度问题的头号嫌疑**（unattended-upgrades 升级了用户态库而内核模块未换新，重启前一直半残）。症状：HAMi device plugin 只注册出部分卡、显存账目冻结（Allocated==Limit 且恒定不变）、**任何大小的切片一律 NodeUnfitPod 且与负载无关**——极易误判成容量满/配置错。诊断三板斧：节点上直接 `nvidia-smi`；`cat /proc/driver/nvidia/version` 对比 `dpkg -l | grep nvidia`；查 `/var/log/dpkg.log` 的升级时间。修复 = 重启节点对齐版本；防复发 `apt-mark hold` 住 NVIDIA 包。真凶排查顺序：先在节点上跑 nvidia-smi，再看 HAMi。

## 10. 升级 / 卸载

```sh
# 升级：改 values 里的 image.tag（或 chart 版本），重跑安装命令（幂等）
# 卸载（保留 PVC）：
helm uninstall <release> -n <platform-ns>
# 彻底清理（连 PVC）：kubectl delete namespace <platform-ns>
```
