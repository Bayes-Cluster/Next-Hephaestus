# Production on Kubernetes 1.33

Set the console's HTTPS origin in `web.public_url` and register that origin plus `/auth/callback` on the OIDC application. The bundled Gitea bootstrap Job uses `HEPH_BROWSER_CALLBACK` for this registration. Configure at least one `auth.admin_usernames` or `auth.admin_groups` entry before first sign-in.

The overlay mounts a PVC for SQLite and runs one server replica. For PostgreSQL, set `storage.driver` to `postgres` and supply `HEPH_STORAGE_DSN` and a shared `HEPH_WEB_SIGNING_KEY` through the optional `hephaestus-server-secrets` Secret before increasing replicas.

1. On `v1.33.7`, install HAMi in classic Device Plugin mode, Kubernetes SIG JobSet, Kueue `v0.16+` compatible with Kubernetes 1.33, and Argo Workflows 3.7 with the emissary executor. Configure distinct NVIDIA node pools with `next-hephaestus.io/gpu-pool=shared`, `exclusive`, and `mig`. Use whole-device allocation on exclusive nodes. Configure the NVIDIA device plugin's mixed MIG strategy on MIG nodes to advertise `nvidia.com/mig-1g.10gb`. Size the quotas in `queues.yaml` to schedulable capacity.

2. Merge the keys from [kueue-manager-config-patch.yaml](kueue-manager-config-patch.yaml) into `data.controller_manager_config.yaml` in `kueue-manager-config`. Keep the existing listener and leader-election settings. Keep `manageJobsWithoutQueueName` false so the bootstrap Job runs without a queue.

   ```sh
   kubectl -n kueue-system edit configmap kueue-manager-config
   kubectl -n kueue-system rollout restart deploy/kueue-controller-manager
   kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m
   ```

   Both queues can borrow CPU and memory in the `gpu-pools` Cohort. GPU quotas stay tied to the node labels for their respective flavors. Kueue reserves quota for all JobSet pods together and requeues workloads that exceed the Pods Ready timeout.

   Every group routes all of its workloads to one ClusterQueue, so create a group for each pool a team may use. Bind a group with `PATCH /api/v1/admin/groups/{id}`; for example, `{"cluster_queue":"gpu-mig-cq","cohort":"external-gpu-pools"}` confines an external group to the MIG pool in the separate `external-gpu-pools` Cohort. Groups without a binding use `gpu-exclusive-cq`. Argo must watch tenant namespaces, including those created after installation.

   [Enable Argo Workflow Pod cleanup](../../base/argo-workflows/README.md) on the installed controller.

   Provide `tenant.network_policy.cluster_cidrs` through your deployment configuration. Include all Pod, Service, and node ranges and any public addresses used to front internal services. The policy permits intra-namespace traffic and CoreDNS by its `k8s-app=kube-dns` label. For private Git outside those ranges, add the endpoint CIDRs for HTTP or HTTPS. Supply exact Kubernetes API endpoint CIDRs and port for Argo's executor and confirm the behavior with the cluster CNI. Keep the cluster-specific values outside this repository.

3. Configure a cluster-pullable server image in `kustomization.yaml` and the Gitea HTTPS hostname in both `kustomization.yaml` and `config.yaml`. Route that hostname to `gitea:3000` in `hephaestus-system` and expose `hephaestus-server:8080` over HTTPS. Make the issuer reachable by both clients and Pods. Use a default CSI block storage class with a POSIX filesystem for the Gitea SQLite PVC, or patch that claim to select one.

4. Create the namespace and Gitea Secret using the command below or the template. In `config.yaml`, set `tenant.workspace_pvc.storage_class` and the default entry in `tenant.storage_classes` to a provisioned class that supports ReadWriteMany. [Gitea Secret template](../../base/gitea/secret.example.yaml)

   ```sh
   kubectl apply -f deploy/base/control-plane/namespace.yaml
   kubectl -n hephaestus-system create secret generic gitea-secrets \
     --from-literal=GITEA__security__SECRET_KEY="$(openssl rand -hex 32)"
   kubectl apply -k deploy/overlays/prod-k8s-hami
   kubectl -n hephaestus-system wait --for=condition=complete job/gitea-oauth-bootstrap --timeout=10m
   kubectl -n hephaestus-system rollout status deploy/hephaestus-server --timeout=5m
   ```

   Create the first Gitea administrator with `kubectl -n hephaestus-system exec deploy/gitea -- gitea admin user create --username platform-admin --email admin@example.com --random-password --admin`.

   To configure a dataset, declare its PVC name, authorized groups, and mount path. Set `storage_class` for dynamic provisioning with ReadOnlyMany, or configure `csi` with a driver and optional volume handle, mount options, attributes, and node-publish Secret reference. The CSI settings accept `{namespace}` and `{name}` in handles, options, and attribute values. To use a manually provisioned dataset, omit both `storage_class` and `csi` and create the ReadOnlyMany claim in the tenant namespace before onboarding.

The bootstrap is tied to the pinned Gitea SQLite schema because the Gitea API generates its own client IDs. To rerun it after restoring or replacing the database, delete the completed bootstrap Job and reapply the overlay.

For a future Kubernetes `1.36+` upgrade, validate HAMi `2.9+` DRA compatibility mode in staging. Keep the `nvidia.com/gpu`, `nvidia.com/gpumem`, and `nvidia.com/gpucores` workload contract and verify admission accounting and multi-replica placement before switching pools.
