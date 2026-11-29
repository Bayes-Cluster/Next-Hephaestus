# Production GPU operations

## Deploy the overlay

1. Prepare Kubernetes 1.33 with an enforcing NetworkPolicy CNI, NVIDIA drivers and container runtime, HAMi in classic device-plugin mode on the shared pool, and whole-device allocation on a separate exclusive pool. Label the nodes `next-hephaestus.io/gpu-pool=shared` or `next-hephaestus.io/gpu-pool=exclusive`. Install Kubernetes SIG JobSet and a Kueue release that serves `kueue.x-k8s.io/v1beta2` on Kubernetes 1.33. Install Argo Workflows if you run pipelines. [SIG JobSet installation](https://jobset.sigs.k8s.io/docs/installation/)
2. Merge the [Kueue manager settings](../deploy/overlays/prod-k8s-hami/kueue-manager-config-patch.yaml) into `data.controller_manager_config.yaml` in `kueue-system/kueue-manager-config`. Enable the Job, JobSet, Pod, and Deployment integrations, keep `manageJobsWithoutQueueName` false, and restart the manager. The resource transformations account for HAMi memory and core requests per device. Size the ClusterQueues in `deploy/overlays/prod-gpu/queues.yaml` to the schedulable pool capacity. Keep CPU and memory quotas large enough for all Indexed JobSet pods together.
3. Provision expandable CSI StorageClasses `fast-nvme` (RWO, POSIX filesystem) and `shared-rwx` (RWX). The overlay uses `fast-nvme` for Gitea and RustFS and `shared-rwx` for tenant workspaces. For different names, edit both the PVC patches and the tenant allowlist. Update tenant egress CIDRs to reflect the Pod, Service, node, and internal ingress networks. Configure API endpoint CIDRs for Argo. If tenant workloads need an internal Git or S3 endpoint excluded by these CIDRs, add a narrow NetworkPolicy exception for that endpoint and TCP port. Match the RustFS ingress policy to the namespace and labels of your ingress controller.
4. In `deploy/overlays/prod-gpu`, set the released server image tag and pin a tested RustFS image version or digest. Set `billing.card_memory_mib` to the shared pool's physical card memory and adjust the fractional memory requests, rates, and grace period. Configure a reachable Prometheus endpoint and scrape kubelet/cAdvisor, DCGM Exporter and HAMi. Provide `namespace` and `pod` labels on GPU utilization series for the idle reaper, and set the optional `web.hami_*_metrics_url` endpoints to expose HAMi inventory and allocation metrics. `idle_cpu_threshold` is in millicores, and `idle_gpu_threshold` is a percentage. Use an approved test tenant with prepaid credit before submitting workloads. On an existing database, use the admin catalog and rate-card controls to update persisted entries.
5. Set the domains and provision the Secrets below, then render and apply.

   ```sh
   kustomize build deploy/overlays/prod-gpu >/dev/null
   kubectl apply -k deploy/overlays/prod-gpu
   kubectl -n hephaestus-system wait --for=condition=complete job/gitea-oauth-bootstrap --timeout=10m
   kubectl -n hephaestus-system rollout status deploy/hephaestus-server --timeout=5m
   ```

## Secrets, DNS and login

Create the namespace with `kubectl apply -f deploy/base/control-plane/namespace.yaml`. Provision these Secrets through your secret manager or `kubectl` using protected inputs.

| Secret | Required keys |
| --- | --- |
| `hephaestus-server-secrets` | `HEPH_STORAGE_DSN` for the PostgreSQL DSN, `HEPH_WEB_SIGNING_KEY` for a stable random key of at least 32 bytes |
| `gitea-secrets` | `GITEA__security__SECRET_KEY` for bundled Gitea |
| `rustfs-credentials` | `access-key`, `secret-key` for bundled RustFS or the external platform S3 credentials |
| `heph-console-tls`, `heph-s3-tls`, `heph-gitea-tls` | `tls.crt`, `tls.key` for the corresponding Ingress |

Point `heph.example.com`, `*.apps.heph.example.com`, `s3.heph.example.com`, and `gitea.example.com` at the ingress load balancer as applicable. Use DNS-01 to issue the wildcard certificate and include `heph.example.com` as a separate SAN on `heph-console-tls`. Keep the wildcard under a dedicated app domain for cookie separation. Update `ingress.yaml`, the Gitea root URL and OAuth bootstrap callback in `kustomization.yaml`, and the public origins in `config.yaml` together. Enforce HTTPS at the controller, preserve Host and forwarded scheme, and allow WebSocket upgrades and unbuffered SSE responses. Allow the expected S3 upload body sizes and preserve the signed host, path, and query string. The issuer and the public S3 origin must resolve and have trusted certificates for their clients.

Create the first Gitea account with `kubectl -n hephaestus-system exec deploy/gitea -- gitea admin user create --username platform-admin --email admin@example.com --random-password --admin`. Match the configured `auth.admin_usernames` or `auth.admin_groups`. For an external IdP, remove the Gitea base, bootstrap patch, ConfigMap generator and Ingress, and clear `directory.gitea` unless using the Gitea directory adapter separately. Set `auth.issuer_url`, client ID, audience and claims to the IdP registration. Register `http://127.0.0.1/callback` with dynamically assigned loopback ports for CLI PKCE, and register `https://heph.example.com/auth/callback` for browser login. Supply `HEPH_OIDC_CLIENT_SECRET` if the web client registration requires it.

For managed Gitea, set `directory.gitea.public_url` to the origin users put in Git `origin`. It defaults to the origin of `auth.issuer_url`. Set `git.internal_clone_url` to the Gitea ClusterIP Service origin, using HTTPS if that Service provides TLS. Set `git.service_namespace`, `git.service_pod_labels`, and `git.service_port` to match the serving Pods and TCP target port. The tenant NetworkPolicy allows that destination and the server sends clone credentials through the internal route when a submission uses the configured public origin.

## Switch object storage

The default platform bucket is `hephaestus`, served internally at `http://rustfs.hephaestus-system.svc:9000` and publicly at `https://s3.heph.example.com`. Back up the RustFS PVC and retain its credentials. To switch to S3, OSS, or R2, provision a bucket and credentials with the bucket and object permissions required for list, read, write, and delete. Copy the objects with tenant prefixes intact, pause writes and exports for final synchronization, and use the following deployment settings.

- Set `object_storage.endpoint`, `public_endpoint`, `bucket`, `region` and `force_path_style` to values supported by your provider. `public_endpoint` must be the exact SigV4 origin reachable by CLI clients. Verify both presigning and direct transfers with the acceptance script.
- Put the new credentials in the Secret referenced by the server S3 environment variables. Remove `service_namespace`, `service_pod_labels`, and `service_port` if the endpoint is external to the cluster. Allow that endpoint from tenant Pods when using `s3://` prefetch. Remove the RustFS resource, Ingress and NetworkPolicy from your deployment after cutover. Retain the old PVC until recovery has been verified.
- For per-tenant sources, use `heph data source` with a tenant vault Secret and mount `ext-s3://source/prefix`. Those sources use their own endpoint and credentials.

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

Log in to the dev endpoint before `make verify-cpu`. CPU mode defaults to `cpu-small` and `juicefs-sc` with RWX. For a stock k3s overlay, pass `--storage-class local-path --access-mode ReadWriteOnce`. Use `--resize-flavor cpu-medium` where there is enough CPU capacity. Full mode submits one master and one worker with `gpu-1x` and requires a published commit reachable by Pods from `--working-dir`. Set `HEPH_MCP_TOKEN` when the remote MCP audience differs from CLI login. For `--check-billing-hold`, use a disposable tenant with enough credit for NCCL admission, a balance that subsequent fractional DevPod usage will exhaust, and a short grace period in a dedicated test deployment.

| Symptom | Check |
| --- | --- |
| DevPod or JobSet stays queued | Inspect the tenant LocalQueue, ClusterQueue and Kueue Workload conditions. Compare requested CPU, memory, GPU and transformed HAMi resources with queue quota and node allocatable values. |
| `ImagePullBackOff` on prefetch or export | Use a registry accessible from every eligible node and confirm the helper image matches the server. `--skip-s3-prefetch` skips the DevPod init container for local-image dev setups. The export helper still needs a pullable image or the image preloaded on its eligible nodes. |
| S3 `SignatureDoesNotMatch` or prefetch stalls | Check the public origin, preserved Host and path, region, clock skew, NetworkPolicy and RustFS reachability from the assigned node. |
| MCP returns 401 | Check the token expiry, issuer and audience, and that the ingress forwards `Authorization`. |
| No GPU usage or idle telemetry | Check DCGM/HAMi series labels and the Prometheus query endpoint. Allow a full metering minute with live Pods and compare the tenant billing breakdown. |
| Control plane fails to roll out | Check Secret keys, PostgreSQL connectivity, migration logs, and OIDC discovery from the server Pod. |
