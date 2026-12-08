# next-hephaestus Helm chart

Deploys the Hephaestus control plane with built-in Gitea and the
platform Kueue queues. Older Helm clients
render the chart fine; adopting a cluster that was installed from
`deploy/` needs Helm 3.17 or newer, where the `--take-ownership` flag
was introduced.

## Install

On a single Linux server, `scripts/install-k3s.sh` automates everything below
for a single-node k3s cluster — k3s itself, JobSet, Kueue with the manager
settings from docs/operations.md, HAMi with `--gpu`, the Secrets and this
release — and prints the sign-in command; re-running it is idempotent.

Always install with a scenario values file — `values.yaml` alone is not
a complete deployment: it fills no `queues.resources`, so while
`config.tenant.default_cluster_queue` names a queue, Kueue has no
ClusterQueue to admit Jobs against.

```sh
helm upgrade --install heph charts/next-hephaestus \
  -n hephaestus-system --create-namespace \
  -f charts/next-hephaestus/values-dev-cpu.yaml
```

The rendered namespace is the release namespace; all namespaced objects
follow `-n`. The namespace itself comes from `--create-namespace`;
`namespace.create: true` renders the Namespace object from the chart
instead, for installs where nothing else owns it (GitOps tools keep the
default false and manage the namespace themselves).

## Scenario values

| File | Environment |
| --- | --- |
| `values-dev-cpu.yaml` | CPU development on k3s (bundled Traefik, `local-path`, SQLite PVC) |
| `values-dev-gpu.yaml` | Single-node k3s GPU server with HAMi scheduling (`local-path`, SQLite PVC) |
| `values-prod-gpu.yaml` | Production GPU cluster (external PostgreSQL, TLS ingress, prepaid billing) |
| `values-prod-hami.yaml` | Production GPU cluster on Kubernetes 1.33 with HAMi scheduling (SQLite PVC, no platform Ingress objects) |

`values.yaml` holds the shared baseline; each scenario file states its
scenario-specific keys on top of it.

## Cluster prerequisites

The chart deploys only Hephaestus objects. Install and configure the
cluster services before applying a release:

1. **JobSet and Kueue** — required for Jobs and DevPods. Install the
   versions the platform documents
   ([JobSet](https://jobset.sigs.k8s.io/docs/installation/),
   [Kueue](https://kueue.sigs.k8s.io/docs/installation/)) and configure
   the Kueue manager for the Job, JobSet, Pod and Deployment integrations
   with the HAMi resource transformations when running a fractional GPU
   pool — the settings and the merge procedure are in
   [docs/operations.md](../../docs/operations.md).
2. **Argo Workflows** — only for pipelines. Install the controller
   separately and set the platform's podGC defaults in its own
   configuration — `workflowDefaults.spec.podGC.strategy:
   OnWorkflowCompletion` and `deleteDelayDuration: 1h` — since the chart
   renders nothing into the controller's namespace. The controller must
   watch the dynamically provisioned `u-*` tenant namespaces.
3. **GPU clusters** — NVIDIA drivers, HAMi (classic device-plugin mode for
   fractional slices) or whole-device MIG configuration, node pool labels
   `next-hephaestus.io/gpu-pool=shared|exclusive|mig`, DCGM Exporter and a
   Prometheus endpoint for metering. See docs/operations.md.
4. **StorageClasses** — the tenant workspace class and, for prod-gpu,
   `fast-nvme` (Gitea) and `shared-rwx` (workspaces and artifacts) must
   exist and be expandable where the values file says so.
5. **NetworkPolicy CNI** — required when `config.tenant.network_policy.enabled`
   is true; set the cluster, egress and API server CIDRs in the values
   `config` block.

## Secrets

The chart renders no Secret objects. Create them out of band through your
secret manager or `kubectl`:

| Secret | Required keys | When |
| --- | --- | --- |
| `hephaestus-server-secrets` (set `storage.serverSecret`) | `HEPH_STORAGE_DSN` (PostgreSQL DSN) and `HEPH_WEB_SIGNING_KEY` (random, ≥ 32 bytes) | postgres requires both; with SQLite the signing key is optional but keeps sign-ins and DevPod sessions alive across restarts — without it every restart issues a fresh key |
| `gitea-secrets` | `GITEA__security__SECRET_KEY` (`openssl rand -hex 32`) | `gitea.enabled` |
| the Secret named by `gitea.admin.existingSecret` | `username`, `email`, `password` | optional — the Gitea pod creates that administrator idempotently on every start |
| TLS secrets (`heph-console-tls`, `heph-gitea-tls` by default) | `tls.crt`, `tls.key` | `ingress.tls.enabled` / `gitea.ingress.tls.enabled` |

## Deployment customization

Optional fields render only when set. The server Deployment takes
`imagePullSecrets`, `imagePullPolicy`, `resources`, `nodeSelector`,
`tolerations`, `affinity` and `extraEnv` at the top level; the Gitea
Deployment the same names under `gitea.`. Set `imagePullPolicy: Always`
when running a rolling `:main` edge tag — without it the kubelet keeps the
first pulled image (it applies to every container running the Gitea
image, including the migrate and admin initContainers). `extraEnv`
appends container environment variables; a name the chart sets itself
(`HEPH_LEASE_NAMESPACE`, `HEPH_STORAGE_DSN`, `HEPH_WEB_SIGNING_KEY` and
`HEPH_SERVER_IMAGE` on the server, `GITEA_APP_INI` and
`GITEA__server__ROOT_URL` on Gitea) fails the render instead of silently
overriding.

`gitea.config` is a flat map of complete `GITEA__*` environment names
rendered into the `gitea-config` ConfigMap and applied to the Gitea
process, for example `GITEA__service__DISABLE_REGISTRATION: "false"`.
Keep it free of keys the `gitea-secrets` Secret carries (conventionally
`GITEA__security__SECRET_KEY`); where the same key appears in both, the
Secret wins. Precedence follows the injection order: the explicit `env:`
entries first — so `gitea.extraEnv` wins over both maps — then the
`gitea-config` ConfigMap, then `gitea-secrets`. The whole `gitea-config`
ConfigMap reaches the container through `envFrom`, so its `app.ini` key
arrives as one extra environment entry; the kubelet copies `envFrom` keys
without validating names, which is harmless. The chart-rendered
`GITEA__server__ROOT_URL` is refused at render time.

With `gitea.admin.existingSecret` pointing at a Secret carrying `username`,
`email` and `password`, the Gitea pod creates that administrator after the
database migration on every start, skipping when any existing user already
carries the username (compared case-insensitively — Gitea usernames are
unique ignoring case); an existing non-administrator is never promoted.
Rotating the password in the Secret does not change the password of an
already-created user. Without it, the release notes print the manual
`gitea admin user create` command. Either way the username must be listed
in `config.auth.admin_usernames` (default `[platform-admin]`) to receive
the Hephaestus administrator role.

Ingress annotations are free-form (`ingress.annotations`,
`gitea.ingress.annotations`); examples for large artifact uploads and
long-lived DevPod streams:

```yaml
ingress:
  annotations:
    nginx.ingress.kubernetes.io/proxy-body-size: 64m
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
    nginx.ingress.kubernetes.io/proxy-send-timeout: "3600"
```

Traefik (the default `className` in `values.yaml`) has no per-Ingress
annotations for request body size or timeouts — there the same settings
live in Middleware objects referenced by the router; see the Traefik
documentation for your version.

`ingress.tls.appsSecretName` gives the `appsDomain` wildcard its own
certificate Secret; empty falls back to `ingress.tls.secretName`.

## Derived configuration

The chart writes the `server.yaml` ConfigMap from two sources merged
together (`mergeOverwrite`, deep merge):

- the free-form `config` map in values — every key the chart does not own
  is kept exactly as written;
- the chart-derived keys, computed from the first-class values so the
  public origins, OAuth callback and in-cluster Git routing stay
  consistent: `web.public_url` and `web.proxy_wildcard_domain` (from
  `publicScheme`/`domain`/`appsDomain`), `storage.driver` and
  `storage.dsn` (from `storage.driver`), and with `gitea.enabled`:
  `auth.issuer_url`, `auth.client_id`, `auth.audience`,
  `auth.username_claim`, `auth.groups_claim`, `directory.gitea.*` and
  `git.*` (the in-cluster Gitea Service pointers plus
  `allowed_hosts`, prepended with `gitea.host`).

With `gitea.enabled: false` only the `web` and `storage` keys are derived;
`auth`, `directory` and `git` stand exactly as the user wrote them (the
external IdP path in docs/operations.md). CI renders both cases and
asserts the ownership rule.

`image.tag` defaults to the chart `appVersion`; set a release tag, or
`:main` / `:sha-<short>` for edge builds, and the container image and
`HEPH_SERVER_IMAGE` change together.

To configure a dataset, declare its PVC name, authorized groups, and
mount path under `config.datasets`. Set `storage_class` for dynamic
provisioning with ReadOnlyMany, or configure `csi` with a driver and
optional volume handle, mount options, attributes, and node-publish
Secret reference. The CSI settings accept `{namespace}` and `{name}` in
handles, options, and attribute values. To use a manually provisioned
dataset, omit both `storage_class` and `csi` and create the ReadOnlyMany
claim in the tenant namespace before onboarding.

## Upgrade

```sh
helm upgrade heph charts/next-hephaestus -n hephaestus-system -f <your-values>
```

A release installed before `namespace.create` existed must keep its
namespace first — otherwise the Namespace leaves the chart manifest and
Helm deletes it with everything inside it. Annotate it once with
`kubectl annotate namespace <release namespace> helm.sh/resource-policy=keep`,
or run one upgrade with `--set namespace.create=true`. The same
mechanism applies to a release that set `argoWorkflows.enabled: true`:
the chart no longer renders `workflow-controller-configmap`, so Helm
deletes that ConfigMap on upgrade; move the podGC settings into the
Argo Workflows controller's own values, then re-apply that install
(its chart, or the ArgoCD sync) after the upgrade so its ConfigMap is
created again with them.

Pods roll automatically on configuration changes (checksum
annotations). The Gitea pod prepares app.ini, migrates the database and
re-registers the OAuth application in its initContainers on every
start, so script and configuration changes converge on the next
rollout.

## First sign-in on a dev cluster

With DNS pointing the scenario hosts at the cluster, or for a quick
check against the Service:

```sh
kubectl -n hephaestus-system port-forward svc/hephaestus-server 8080:8080
heph login --server http://127.0.0.1:8080
heph whoami
```

Create the first Gitea administrator first (the release notes print the
command; set `gitea.admin.existingSecret` to have the pod create it); for
a multi-replica job, use a `ReadWriteMany` workspace or submit with
`--no-workspace`.

## Adopting a cluster installed from `deploy/`

Resources installed with `kubectl apply -k` carry no Helm annotations, so
the first `helm upgrade --install` refuses to touch them. Take ownership
once (Helm 3.17 or newer):

```sh
helm upgrade --install heph charts/next-hephaestus -n hephaestus-system \
  -f <your-values> --take-ownership
```

Keep the out-of-band Secrets and PVCs; `persistence.existingClaim` points
the server at an existing data claim (for example
`hephaestus-billing-storage` on clusters installed from the HAMi overlay).
