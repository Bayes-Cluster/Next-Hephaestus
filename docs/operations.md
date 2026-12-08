# Production GPU operations

## Upgrade to the unified job backend

Jobs are submitted as Kubernetes JobSets under one user-facing `Job` kind.
This server refuses the old split, so before the new server starts:

1. Cancel running jobs and wait until no user `batch/Job` carrying the
   `next-hephaestus.io/flavor` label and no JobSet remains in tenant
   namespaces. The old server releases the `next-hephaestus.io/job-history`
   finalizer itself when jobs are cancelled before shutdown. The finalizer
   sits on three kinds of leftovers — the JobSet, its pods, and the old-style
   user `batch/Job` (JobSet child Jobs never carry it) — and the new server
   releases it only on JobSets and pods. A leftover user Job would stay
   Terminating forever, invisible to Heph and blocking group deletion, so
   strip the finalizer from all three with
   `kubectl patch <jobsets|jobs|pods> <name> --type=merge -p '{"metadata":{"finalizers":[]}}'`.
2. Required: remove `jobset` from your own configuration (`config.flavors`,
   `supported_kinds`) **and** re-save every affected flavor in Admin →
   Catalog. The new server refuses `jobset` at startup, and chart values do
   not reach an already-seeded catalog — every persisted flavor keeps
   advertising `jobset` until it is re-saved, and a `jobset`-only flavor such
   as `ddp-2x` then rejects every job submission.
3. Upgrade every `heph` CLI: binaries older than this change fail every
   `POST /api/v1/jobs` with `unknown field "kind"`, and the `--kind` flag
   and the `heph jobset` alias no longer exist. After upgrading, rerun
   `heph skills install` so agents get the updated instructions.
4. Job names are now DNS-1035 labels starting with a lowercase letter,
   capped at `47 - digits(replicas - 1)` characters (46 for up to 10
   replicas). Names the old split accepted — digit-leading, or up to 63
   characters — are refused at submission, so rename such jobs on resubmit.

Historic rows keep `workload_kind = "jobset"` in billing buckets and stay
readable by UID in `job_history`; no data migration runs.

## Deploy the chart

1. Prepare Kubernetes 1.33 with an enforcing NetworkPolicy CNI, NVIDIA drivers and container runtime, HAMi in classic device-plugin mode on the shared pool, and whole-device allocation on a separate exclusive pool. Label the nodes `next-hephaestus.io/gpu-pool=shared` or `next-hephaestus.io/gpu-pool=exclusive`. Install Kubernetes SIG JobSet and a Kueue release that serves `kueue.x-k8s.io/v1beta2` on Kubernetes 1.33. Install Argo Workflows if you run pipelines. [SIG JobSet installation](https://jobset.sigs.k8s.io/docs/installation/)

   Pinned JobSet and Kueue versions the platform is verified against:

   ```sh
   kubectl apply --server-side -f https://github.com/kubernetes-sigs/jobset/releases/download/v0.13.1/manifests.yaml
   kubectl apply --server-side -f https://github.com/kubernetes-sigs/kueue/releases/download/v0.19.0/manifests.yaml
   kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m
   ```
2. Merge the following settings into `data.controller_manager_config.yaml` in `kueue-system/kueue-manager-config`. Enable the Job, JobSet, Pod, and Deployment integrations, keep `manageJobsWithoutQueueName` false, and restart the manager. The resource transformations account for HAMi memory and core requests per device. Size the ClusterQueues under `queues.resources` in `charts/next-hephaestus/values-prod-gpu.yaml` to the schedulable pool capacity. Keep CPU and memory quotas large enough for all Indexed JobSet pods together.
A `failurePolicy.maxRestarts` group restart re-arms `waitForPodsReady`; a
restart that exceeds the timeout is evicted and requeued, losing the slot.

   ```yaml
   apiVersion: config.kueue.x-k8s.io/v1beta2
   kind: Configuration
   integrations:
     frameworks:
       - batch/job
       - jobset.x-k8s.io/jobset
       - pod
       - deployment
   fairSharing:
     preemptionStrategies:
     - LessThanOrEqualToFinalShare
     - LessThanInitialShare
   managedJobsNamespaceSelector:
     matchExpressions:
       - key: next-hephaestus.io/tenant
         operator: Exists
   waitForPodsReady:
     timeout: 5m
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

3. Provision expandable CSI StorageClasses `fast-nvme` (RWO, POSIX filesystem) and `shared-rwx` (RWX). The chart uses `fast-nvme` for Gitea and `shared-rwx` for tenant workspaces and artifacts. For different names, change them together in `charts/next-hephaestus/values-prod-gpu.yaml` (the Gitea PVC, the tenant workspace allowlist and `storage_pool.shared_storage_class`). Update tenant egress CIDRs to reflect the Pod, Service, node, and internal ingress networks. Configure API endpoint CIDRs for Argo, and set `config.tenant.network_policy.api_server_port` if the endpoint uses a port other than 443. If tenant workloads need an internal Git or S3 endpoint excluded by these CIDRs, add a narrow NetworkPolicy exception for that endpoint and TCP port.
4. In `charts/next-hephaestus/values-prod-gpu.yaml`, set the released server image tag (`image.tag`). Set `billing.card_memory_mib` to the shared pool's physical card memory and adjust the fractional memory requests, rates, and grace period. Configure a reachable Prometheus endpoint and scrape kubelet/cAdvisor, DCGM Exporter and HAMi. Provide `namespace` and `pod` labels on GPU utilization series for the idle reaper, and set the optional `web.hami_*_metrics_url` endpoints to expose HAMi inventory and allocation metrics. `idle_cpu_threshold` is in millicores, and `idle_gpu_threshold` is a percentage. Use an approved test tenant with prepaid credit before submitting workloads. On an existing database, use the admin catalog and rate-card controls to update persisted entries.
5. Set `domain`, `appsDomain` and `gitea.host`, provision the Secrets below, then render and apply.

   ```sh
   helm lint charts/next-hephaestus -f charts/next-hephaestus/values-prod-gpu.yaml
   helm upgrade --install heph charts/next-hephaestus -n hephaestus-system \
     --create-namespace -f charts/next-hephaestus/values-prod-gpu.yaml
   kubectl -n hephaestus-system rollout status deploy/hephaestus-server --timeout=5m
   ```

   Upgrading a release installed from a chart revision older than
   `namespace.create`, or one that set `argoWorkflows.enabled: true`,
   needs the one-time steps in the chart README "Upgrade" section —
   without them Helm deletes the release namespace or the Argo podGC
   ConfigMap on the first upgrade.

## Secrets, DNS and login

The release namespace comes from `--create-namespace` (pass `-n hephaestus-system`); `namespace.create: true` renders it from the chart instead. Provision these Secrets through your secret manager or `kubectl` using protected inputs.

| Secret | Required keys |
| --- | --- |
| `hephaestus-server-secrets` | `HEPH_STORAGE_DSN` for the PostgreSQL DSN, `HEPH_WEB_SIGNING_KEY` for a stable random key of at least 32 bytes |
| `gitea-secrets` | `GITEA__security__SECRET_KEY` for bundled Gitea |
| `heph-console-tls`, `heph-gitea-tls` | `tls.crt`, `tls.key` for the corresponding Ingress |

Point `heph.example.com`, `*.apps.heph.example.com`, and `gitea.example.com` at the ingress load balancer as applicable. Use DNS-01 to issue the wildcard certificate and include `heph.example.com` as a separate SAN on `heph-console-tls`. Keep the wildcard under a dedicated app domain for cookie separation. Set `domain`, `appsDomain` and `gitea.host` in the values file; the Ingress hosts, the Gitea root URL, the OAuth bootstrap callback and the public origins derive from them together. Enforce HTTPS at the controller, preserve Host and forwarded scheme, and allow WebSocket upgrades and unbuffered SSE responses. The issuer must resolve and have a certificate trusted by its clients.

Create the first Gitea account with `kubectl -n <release namespace> exec deploy/gitea -- gitea admin user create --username platform-admin --email admin@example.com --random-password --admin`; the username must match the configured `auth.admin_usernames` or `auth.admin_groups` to receive the administrator role. For an external IdP, set `gitea.enabled: false` (which drops the Gitea resources and Ingress), and clear `directory.gitea` unless using the Gitea directory adapter separately. Set `auth.issuer_url`, client ID, audience and claims to the IdP registration in the values `config` block — with `gitea.enabled: false` the chart derives none of them. Register `http://127.0.0.1/callback` with dynamically assigned loopback ports for CLI PKCE, and register `https://heph.example.com/auth/callback` for browser login. Supply `HEPH_OIDC_CLIENT_SECRET` if the web client registration requires it.

For managed Gitea, set `directory.gitea.public_url` to the origin users put in Git `origin`. It defaults to the origin of `auth.issuer_url`. Set `git.internal_clone_url` to the Gitea ClusterIP Service origin, using HTTPS if that Service provides TLS. Set `git.service_namespace`, `git.service_pod_labels`, and `git.service_port` to match the serving Pods and TCP target port. The tenant NetworkPolicy allows that destination and the server sends clone credentials through the internal route when a submission uses the configured public origin.

## Git credentials for local submissions

`heph run` uses the checkout's local Git helper. For a workflow, pass the checkout
with `heph workflow submit --working-dir <checkout>`. The stdio MCP tools
`submit_job` and `submit_workflow` accept `use_local_git_credential: true` with
`working_dir` to opt in. The lookup uses the HTTPS origin after SSH normalization
and honors local Git configuration, including `credential.useHttpPath` when a
helper distinguishes repositories on the same host. A missing helper credential
produces a warning on stderr and falls back to the Hephaestus login access token.
The stdio launcher must preserve the helper environment, including any
`GIT_CONFIG_COUNT` and corresponding `GIT_CONFIG_KEY_*` and `GIT_CONFIG_VALUE_*`
settings supplied by Heph Work. Adapters that filter inherited environment must
forward those settings explicitly.

The shared HTTPS submission transport for `POST /api/v1/jobs` and
`POST /api/v1/workflows` uses `Authorization` for Hephaestus identity.
The CLI and stdio MCP client require an `https://` Hephaestus URL when a
submission carries a Git credential, including the login-token fallback.
`X-Heph-Git-Token` overrides the Git token for that request.
`X-Heph-Git-Username` applies only with a nonempty override and defaults to
`oauth2` when omitted. Keep both values out of tool arguments, request bodies,
repository URLs, command lines, and logs. Remote MCP accepts the same headers
on the authenticated submission request.

`git.allowed_hosts` permits external clone destinations. An external destination
also needs `git.credential_hosts` membership and HTTPS on port 443 to receive
credentials. Managed Git keeps its existing origin and internal clone routing.
Eligible credentials are stored in a workload-owned Secret mounted read-only
in the clone init container. The expiry sweeper removes expired JobSet,
Workflow, and DevPod credential Secrets after their one-hour lifetime; a live
DevPod's Secret is extended instead of deleted, and a stopped DevPod restarts
on its optional mount with the checkout already in the workspace. Note the
lifetime: a member Job created more than an hour after submission — a
`backoff_limit` retry, a `failurePolicy` restart, or admission after a long
queue wait — finds the credential swept and hangs in `ContainerCreating` on
private or managed repositories. Rerun instead of waiting it out.

## Vault Git credential bindings

Tenants bind external Git hosts to vault secrets through
`GET`/`POST`/`DELETE /api/v1/git-credentials` (the Git tab of the Storage &
Secrets page, `heph git-credential add|list|delete`, or the read-only MCP
`list_git_credentials` tool). A binding stores only `{host, secret_name}`: the
token itself lives in a tenant secret with nonempty `username` and `token`
keys, and never travels through requests, tool arguments, or logs.

A binding requires the host in `git.allowed_hosts`, as a bare external HTTPS
hostname — the platform's managed Git host keeps its own routing — and the
secret present in the tenant vault. While a binding holds, the secret cannot be
deleted and cannot lose its `username` or `token` keys: DELETE and PUT/PATCH
answer 409 until the host is unbound, and a rotation must keep both keys.
Binding a secret that carries other keys is fine; a rotation (PUT or PATCH that
keeps `username` and `token`) is the supported way to update a token, and the
next clone picks it up with no workload changes.

At admission, a Job, Workflow, or DevPod cloning an external HTTPS allowed host
on port 443 uses the client's Git headers when present; otherwise the tenant
binding mounts the vault secret directly into the clone init container —
projected to `username`/`token` only, never the main container, and never
copied into a `heph-git-*` Secret. DevPods clone into
`/workspace/devpods/<name>` (surfaced as `git_path`); a restart, resize, or
stop/start re-uses the existing checkout when its origin still matches the
request and the requested commit is HEAD or an ancestor of it — a user's own
commits survive, and a rebuilt name over a leftover tree keeps the newer tree
and any uncommitted files when the new request names an older commit that is
still an ancestor. Anything else sweeps the tree and re-clones fresh: an
origin mismatch (a rebuilt name pointing at another repository), an interrupted
clone, or a requested commit HEAD does not descend from — a rebase that
dropped it, or an older commit on a different branch. The credential mount
is `Optional` so those cycles keep working after an unbind or a sweep. A
secret bound for Git is refused as `env_secrets` on every submit path: the
main container must never see the plaintext token.

## Artifact storage

Set `storage_pool.shared_storage_class` to an RWX filesystem class. The server provisions `private-artifacts-pvc` in each tenant namespace and one `public-artifacts-pvc` in the server's release namespace (100Gi). The shared driver must support read-only access to the same filesystem via a prebound CSI or NFS PV. The default private allocation is 50Gi and counts toward the tenant storage quota. Kubernetes quota reserves the read-only alias request separately so consumers retain their full storage allowance.

Before enabling the pool, migrate any existing user volumes named `private-artifacts-pvc` or `public-artifacts-ro` to a different claim. Back up the original data, update workloads to mount the replacement, and verify the replacement before removing the old claim. The transfer Job uses UID and GID 65532. For a driver that delegates volume ownership to the storage backend, grant that identity read access to artifact inputs and write access to transfer destinations.

The workspace request defaults to 50Gi and accepts smaller sizes. Existing claims cannot shrink through Kubernetes. Before upgrading a workspace larger than 50Gi, copy its data to a compliant claim and migrate the workloads that reference it. Configure `tenant.workspace_pvc.access_mode: ReadWriteMany` for shared workspace storage. Dependency caches remain under `/workspace/.cache`.

Archive import runs `storage-helper unpack`, so `object_storage.sync_image` must point at a server image built from a revision that includes it. The distroless image is sufficient: extraction uses the Go standard library and needs no shell or archive tools. The helper accepts `.tar.gz` and `.zip` archives up to 20 GiB that extract to at most 20 GiB and 100,000 files and directories. It refuses links, devices and entries outside the archive root, and stages its work in a `.unpack-<version>` directory beside the version on the private PVC. Import Jobs need a writable parent of the version directory on a volume that supports advisory directory locks. A URL source needs egress to the object storage endpoint from the tenant namespace. The next attempt for the same version recovers an interrupted publish and clears leftover staging data.

Publish requests enter the Admin Console approval queue by default. An administrator can exempt a tenant via `PATCH /api/v1/admin/storage/settings/tenants/{id}` with `{"public_approval_exempt":true}`. After approval the publisher observes `copying` until the control-plane Job succeeds. Finish writes to the private version before requesting publication because the Job reads that directory when it runs. Ensure all eligible nodes can pull the server image used by that Job. The public copy is immutable through workload mounts. Deleting an artifact withdraws it from the catalog and prevents new bindings. Existing mounts and filesystem data are retained, and the name stays reserved to prevent reuse of stale data.

`POST /api/v1/job-history/{uid}/artifact` stores the run directory a finished Job retained as a new version of a dataset or model (see [the artifact API](artifact-api.md)). The request only records the import: the transfer reconciler queues the import Job within three seconds, on whichever replica holds leadership, and records the outcome on the version's `import` status. An import whose Job disappears before it ends is queued again, and a transfer that finds its version directory already present succeeds without copying.

## Optional external S3

The `values-dev-cpu.yaml` and `values-prod-gpu.yaml` scenario files ship with `object_storage.enabled: false`. To enable platform object import and export, provision an external bucket on self-hosted RustFS, MinIO, AWS S3, OSS, or R2. Set `enabled: true` and configure `endpoint`, `public_endpoint`, `bucket`, `region`, and `force_path_style` for the provider. The public endpoint is the exact SigV4 origin reachable by clients. Preserve the signed Host, path, and query at any proxy.

Supply `HEPH_S3_ACCESS_KEY` and `HEPH_S3_SECRET_KEY` to the server from a Kubernetes Secret. Grant the credentials list and object read, write, and delete access for the platform bucket. Allow tenant prefetch Pods to reach the endpoint. For an in-cluster S3 service, configure its namespace, pod labels, and target port in `object_storage` to add a narrow egress rule.

For per-tenant sources, use `heph data source` with a tenant vault Secret and mount `ext-s3://source/prefix`. These sources use their own endpoint and credentials and work independently of the platform S3 bucket.

To retire an older bundled RustFS deployment, pause writes and exports, back up the old PVC and credentials, and migrate objects with tenant prefixes intact. Verify the new endpoint before removing the old RustFS Deployment, Service, Ingress, and NetworkPolicy. Retain the old PVC until recovery has been verified.

## Argo Workflow Pod cleanup

The Argo Workflows 3.7 controller is installed separately from the
chart, and the chart renders nothing into its namespace. Configure the
platform's Pod GC defaults in the controller's own configuration:
`workflowDefaults.spec.podGC.strategy: OnWorkflowCompletion` with
`deleteDelayDuration: 1h`. Merge them into the ConfigMap the controller
reads, preserving its other settings and workflow defaults; when the
ConfigMap keeps a `data.config` YAML document, merge inside that
document. For a Helm-managed Argo controller, make the change in its
Helm values.

Argo applies `OnWorkflowCompletion` to Workflows that do not override Pod
GC. It queues completed Pods from successful, failed, and errored runs
when the Workflow finishes and waits `1h` before deleting them. With
`OnPodCompletion`, an early step's log window could expire during a long
Workflow. Logs remain accessible while the Pods and their logs exist,
normally through the run and for an hour after completion. Pod eviction,
manual deletion, and log rotation can shorten availability. Once Pods
are reclaimed, the Workflow resource still supplies the terminal phase,
finish time, and node status. To verify: submit a passing and a failing
pipeline through `heph workflow submit` in a test tenant, confirm
`kubectl -n "$ns" get workflow "$name" -o jsonpath='{.spec.podGC}'`
shows the reconciled policy, and after the hour check the Pods are gone
while `heph workflow get "$name"` still shows the terminal phase and node
results.

## Finished workload retention

If this deployment runs pipelines, enable the Argo Workflow Pod cleanup
settings above on the installed controller.

Every job runs as a Kubernetes JobSet: the JobSet carries a top-level
`spec.ttlSecondsAfterFinished` and its indexed member Job carries the same
TTL. `workload.finished_ttl_seconds` sets that retention period for newly
submitted jobs; it defaults to 86400 seconds (24 hours) and accepts positive
whole seconds. After the member Job reaches a terminal condition, the member
expires on the TTL and the outer JobSet — together with its Kueue Workload
and headless Service — is cleaned up right after it, so nothing lingers to
block group deletion. Keep enough retention for Hephaestus to record the
terminal event and archive logs; a very short TTL deletes Pods before their
logs are captured.
[JobSet controller](https://github.com/kubernetes-sigs/jobset/blob/v0.13.1/pkg/controllers/jobset_controller.go)
[Kueue Workload ownership](https://github.com/kubernetes-sigs/kueue/blob/v0.19.0/pkg/controller/jobframework/reconciler.go#L1346-L1372)

`heph logs` reads from Pods, so collect the logs before the TTL expires.
Earlier Pod removal or log rotation can shorten availability. Use the
persisted `ledger_entries` for historical billing and `platform_events` for
audit history after Kubernetes cleanup.

## PostgreSQL migration and backup

Create a dedicated database and role with schema migration privileges. Put a TLS-verified DSN in `HEPH_STORAGE_DSN` and ensure the PostgreSQL CA is trusted by the workload. The server applies schema migrations on startup. Take a database-native backup before upgrading and retain tested `pg_dump -Fc` backups or managed PostgreSQL point-in-time recovery. Restore into a separate database and validate identities, billing, catalog and events before changing the production DSN. Keep the Gitea and S3 data and Secrets in the same recovery plan.

For a SQLite cutover, pause workload submissions, exports and billing writes. Scale down the old server and take a consistent SQLite backup. Initialize the target schema with the same server version in a controlled environment, then migrate the SQLite rows into it with a tested data migration. Preserve tenant IDs, OIDC issuer and subject mappings, ledger and usage, export records, catalog versions, and event IDs. Advance PostgreSQL sequences past imported IDs where applicable. Validate row counts and balances, switch the server to `postgres`, and retain the SQLite backup until the cutover is accepted.

## Acceptance and troubleshooting

Run with Bash, `jq`, `curl`, Git and a matching `heph` binary. Use an approved smoke tenant and authenticate before running. The script uses unique names, deletes its Pods, jobs, PVC, Secret and S3 objects, and leaves the platform's export history, usage and events available for audit.

```sh
heph login --server https://heph.example.com
scripts/verify-prod-gpu.sh --heph heph --server https://heph.example.com --working-dir .
make verify-cpu VERIFY_ARGS='--storage-class juicefs-sc --access-mode ReadWriteMany'
```

Log in to the dev endpoint before `make verify-cpu`. CPU mode defaults to `cpu-small` and `juicefs-sc` with RWX. For a cluster installed with the `values-dev-cpu.yaml` scenario (local-path), pass `--storage-class local-path --access-mode ReadWriteOnce`. Use `--resize-flavor cpu-medium` where there is enough CPU capacity. Full mode submits one master and one worker with `gpu-1x` and requires a published commit reachable by Pods from `--working-dir`. Set `HEPH_MCP_TOKEN` when the remote MCP audience differs from CLI login. For `--check-billing-hold`, use a disposable tenant with enough credit for NCCL admission, a balance that subsequent fractional DevPod usage will exhaust, and a short grace period in a dedicated test deployment.

| Symptom | Check |
| --- | --- |
| DevPod or job stays queued | Inspect the tenant LocalQueue, ClusterQueue and Kueue Workload conditions. Compare requested CPU, memory, GPU and transformed HAMi resources with queue quota and node allocatable values. |
| `ImagePullBackOff` on prefetch or export | Use a registry accessible from every eligible node and confirm the helper image matches the server. `--skip-s3-prefetch` skips the DevPod init container for local-image dev setups. The export helper still needs a pullable image or the image preloaded on its eligible nodes. |
| S3 `SignatureDoesNotMatch` or prefetch stalls | Check the public origin, preserved Host and path, region, clock skew, NetworkPolicy and S3 reachability from the assigned node. |
| MCP returns 401 | Check the token expiry, issuer and audience, and that the ingress forwards `Authorization`. |

### Headless CLI authentication

Run `heph login`, then create a personal API token with
`heph token create --name ci --scope read:rest --expires-in 24h`.
The command prints the secret once. With `--json`, the create response also
contains the secret. Use `heph token ls` for metadata and
`heph token revoke ID` to revoke it. The dashboard account menu offers the
same operations under **Personal settings**. CLI token management uses the
saved login with `HEPH_TOKEN` unset.

Inject the personal API token, or a short-lived IdP token accepted by the CLI
OIDC verifier, from your CI secret store as `HEPH_TOKEN`. Set `HEPH_SERVER` to the server's
HTTPS URL, or specify `--server` to override it. Run `heph whoami` to check the
identity. CLI commands use this token directly without browser login, local
credential storage, or automatic refresh.

For personal tokens, `read:rest` permits allowlisted REST reads and `rest`
also permits allowlisted writes. Use `mcp` for the remote `/mcp` endpoint,
where the client sends the token in the Authorization bearer header.
Existing tenant and group permissions still apply. Personal tokens cannot
access admin, interactive exec, or token management routes. Expired and
revoked tokens are rejected.

For job and workflow submissions, set `HEPH_GIT_TOKEN` to the repository
credential. It takes precedence over the local Git credential helper in this
mode. The CLI sends a separate Git credential only over HTTPS. If neither the
environment nor a local helper supplies a credential, the server can use an
OIDC bearer token as its Git fallback. Personal API tokens require a separate
Git credential for private repositories.

### Git credentials for remote submissions

For remote Streamable HTTP MCP, send `Authorization: Bearer <heph-access-token>`
for MCP authentication and, when the repository needs a separate credential,
send `X-Heph-Git-Token: <repository-token>` on the `POST /mcp` that calls
`submit_job` or `submit_workflow`. Include `X-Heph-Git-Username` on that request
when the Git provider requires a username other than `oauth2`. Set the Git
headers per submission. An
initialization request or earlier tool call cannot supply it for a later call.
For the direct API, send the same optional Git header on the authenticated
`POST /api/v1/jobs` or `POST /api/v1/workflows` request.

Use HTTPS to the Hephaestus endpoint and a short-lived token with read access
to the intended repository. Keep the token in your client's secret store and
redact the header in client, ingress, and proxy logs and traces. Keep the token
out of MCP arguments, request JSON, and repository URLs. Omit the header when
you do not need a repository credential override.

- `git.allowed_hosts` controls which external Git hosts workloads may clone.
- `git.credential_hosts` controls which allowed external hosts may receive a
  Git credential. External credentials require HTTPS on port 443. A host
  allowed only for cloning is cloned without the supplied credential.
- A tenant vault binding (see "Vault Git credential bindings") serves a
  per-request clone credential from the tenant's own secret when no Git header
  rides on the submission, for external HTTPS hosts on port 443 regardless of
  `git.credential_hosts`.

The managed Git origin follows the server's existing clone routing. The server
uses the existing short-lived Git Secret for eligible clones and mounts it in
the clone init container.
| No GPU usage or idle telemetry | Check DCGM/HAMi series labels and the Prometheus query endpoint. Allow a full metering minute with live Pods and compare the tenant billing breakdown. |
| Control plane fails to roll out | Check Secret keys, PostgreSQL connectivity, migration logs, and OIDC discovery from the server Pod. |
## Group display names

Administrators create groups in the admin console by display name. The server derives the ID
and never changes it, so `allowed_groups` in the server configuration, `heph --group`, artifact
owners and `lq-<group>` LocalQueues keep addressing a group by its ID after a rename. Two
groups may share a display name and are told apart by the ID shown under the name.

On startup the server adds the display name and description to an existing database. Every
group it already holds keeps its ID and is listed under that ID until an administrator renames
it under **Groups**. Nothing needs to be migrated by hand and no workload, queue or ledger
entry changes.

## Queue bindings and natural units

Under **Groups**, an administrator picks a group's ClusterQueue from the queues of the cluster
and, to confine the group to a pool, the cohort of that queue. The server refuses a queue that
is not in the cluster and a cohort that is not the cohort of the queue, so a binding cannot be
saved in a state that keeps the group's workloads from being submitted. A binding whose queue
has since been removed, or has moved to another cohort, stays saved and is shown marked under
**Groups** until the group is bound again.

Rates, volumes and flavors are edited in the units they are read in: an amount per hour, a
number with a unit, and label and toleration rows. The values these forms offer come from the
server, which checks each one again when it is saved.

## Group billing schema and payment webhook replay

Startup converts the tenant billing schema in one database transaction. It
uses each tenant's valid default group or sole membership, or creates a
private group for a tenant with no memberships. Resolve missing defaults
for tenants in multiple groups and reconcile conflicting queue or dataset
policies before starting the upgrade. The startup error identifies the
tenant or group that requires attention.

The conversion preserves payment identities and status. Replaying an
already credited payment returns HTTP 204 without adding a ledger entry.
Existing workloads retain their assigned paying group when the tenant
changes their default group.

For a confirmed payment awaiting settlement, keep the original provider URL
`POST /api/v1/billing/webhooks/{provider}`, `external_id`, and `amount_micros`.
Confirm the intended paying group and replace `tenant_id` with its `group_id`
in the JSON body. Compute HMAC-SHA256 over the exact new body bytes with that
provider's configured webhook secret and send the hex digest as
`X-Heph-Signature`. Resend the callback for the same payment without charging
the customer again. A successful callback or identical retry returns HTTP 204.
A correctly signed tenant-only payload returns 400. Reusing its signature on
the changed body returns 401. A conflicting amount or group for an existing
provider and external ID returns 409.
## Workspace job logs

Set `HEPH_JOB_LOG_HELPER_IMAGE` on the server deployment to the digest of a released
`hephaestus-server` image built from a revision that includes `storage-helper install-log-helper`
and `run-with-log`. The release workflow builds this image for Linux amd64 and arm64.
Existing deployments leave the setting unset. `sync_image` continues to select the
storage transfer image independently.

Enable this setting only in workload namespaces that admit a UID 0 init container.
The installer drops all capabilities, uses a read-only root filesystem, and mounts
only the helper emptyDir. Its UID can write a default root-owned emptyDir. The main
container mounts the helper read-only. The Pod uses its existing workspace ownership
and mount permissions.

For a workspace-enabled job, the training container writes
`/heph-run/logs/<pod>.log`. Its `/heph-run` mount points to the workspace PVC
subdirectory `runs/<job>/<id>`. Open that workspace at `/workspace` to access
`/workspace/runs/<job>/<id>/logs/<pod>.log`, the path shown by the Web copy action.
PVC write failures, the 64 MiB per-file limit, a full write queue, and a one-second
flush timeout emit `heph: workspace log incomplete` on container stderr.
The file can contain only a prefix of the original output under these conditions.
After Pod cleanup, CLI and MCP read the archived container tails. Each snapshot
holds up to 256 KiB.

Before enabling in production, submit a workspace-enabled Job in a disposable tenant
with the intended storage class and workload UID. Verify that the installer starts,
the Pod mounts the tenant's workspace claim, and stdout and stderr appear both in
Pod logs and at the copied path from a second workload mounting the same workspace.
Repeat with a workspace directory the training UID cannot write and confirm that
training output and exit code survive. After cleanup, verify archived output using
`heph logs` and MCP `get_job_logs`.
