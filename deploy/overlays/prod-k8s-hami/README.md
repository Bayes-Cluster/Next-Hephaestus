# Production on Kubernetes 1.33

1. On `v1.33.7`, install HAMi in classic Device Plugin mode, Training Operator v1 with the `PyTorchJob` CRD, Kueue `v0.16+` compatible with Kubernetes 1.33, and JuiceFS CSI. Install the NVIDIA runtime and use a distinct node pool for each GPU flavor. Apply the label `next-hephaestus.io/gpu-pool=shared` to shared nodes, and `next-hephaestus.io/gpu-pool=exclusive` to dedicated 24 GiB GPU nodes. Configure HAMi's per-node split count to one on exclusive nodes. Size the quotas in `queues.yaml` to schedulable capacity.

2. Merge the keys from [kueue-manager-config-patch.yaml](kueue-manager-config-patch.yaml) into `data.controller_manager_config.yaml` in `kueue-manager-config`. Keep the existing listener and leader-election settings. Keep `manageJobsWithoutQueueName` false so the bootstrap Job runs without a queue.

   ```sh
   kubectl -n kueue-system edit configmap kueue-manager-config
   kubectl -n kueue-system rollout restart deploy/kueue-controller-manager
   kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m
   ```

   Both queues can borrow CPU and memory in the `gpu-pools` Cohort. GPU quotas stay tied to the node labels for their respective flavors. Kueue reserves quota for all PyTorch replicas together and requeues workloads that exceed the Pods Ready timeout.

3. Configure a cluster-pullable server image in `kustomization.yaml` and the Gitea HTTPS hostname in both `kustomization.yaml` and `config.yaml`. Route that hostname to `gitea:3000` in `hephaestus-system` and expose `hephaestus-server:8080` over HTTPS. Make the issuer reachable by both clients and Pods. Use a default CSI block storage class with a POSIX filesystem for the Gitea SQLite PVC, or patch that claim to select one.

4. Create the namespace and both Secrets. Use [the Gitea Secret template](../../base/gitea/secret.example.yaml) or the command below. Provision `juicefs-secret` in `hephaestus-system` with the CSI filesystem credentials and ensure the `juicefs-sc` StorageClass exists. Set the dataset path and groups in `config.yaml` for your filesystem.

   ```sh
   kubectl apply -f deploy/base/control-plane/namespace.yaml
   kubectl -n hephaestus-system create secret generic gitea-secrets \
     --from-literal=GITEA__security__SECRET_KEY="$(openssl rand -hex 32)"
   kubectl apply -k deploy/overlays/prod-k8s-hami
   kubectl -n hephaestus-system wait --for=condition=complete job/gitea-oauth-bootstrap --timeout=10m
   kubectl -n hephaestus-system rollout status deploy/hephaestus-server --timeout=5m
   ```

   Create the first Gitea administrator with `kubectl -n hephaestus-system exec deploy/gitea -- gitea admin user create --username platform-admin --email admin@example.com --random-password --admin`.

   The control plane provisions static JuiceFS mounts per tenant. For manually provisioned datasets, omit `juicefs_subdir` from the server config and prebind each tenant claim before onboarding. Use the CSI `subdir` and `ReadOnlyMany` settings in the example and mount the claim in the workload with `readOnly: true`. [Dataset PV/PVC example](juicefs-dataset.example.yaml)

The bootstrap is tied to the pinned Gitea SQLite schema because the Gitea API generates its own client IDs. To rerun it after restoring or replacing the database, delete the completed bootstrap Job and reapply the overlay.

For a future Kubernetes `1.36+` upgrade, validate HAMi `2.9+` DRA compatibility mode in staging. Keep the `nvidia.com/gpu`, `nvidia.com/gpumem`, and `nvidia.com/gpucores` workload contract and verify admission accounting and multi-replica placement before switching pools.
