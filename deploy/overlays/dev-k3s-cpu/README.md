# CPU development on k3s

Target `v1.36.5+k3s1` with the bundled Traefik ingress and `local-path` provisioner.

1. Install the Training Operator v1 CRDs and Kueue. Run these commands from the repository root.

   ```sh
   kubectl apply --server-side -k 'github.com/kubeflow/trainer/manifests/overlays/standalone?ref=v1.9.4'
   kubectl apply --server-side -f https://github.com/kubernetes-sigs/kueue/releases/download/v0.19.0/manifests.yaml
   kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m
   kubectl -n kueue-system edit configmap kueue-manager-config
   ```

   In `data.controller_manager_config.yaml`, set `integrations.frameworks` to `[batch/job, kubeflow.org/pytorchjob, pod, deployment]`. Keep `manageJobsWithoutQueueName` false so the bootstrap Job runs without a queue. Reload Kueue.

   ```sh
   kubectl -n kueue-system rollout restart deploy/kueue-controller-manager
   kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m
   ```

2. Point `gitea.dev.test`, `heph.dev.test`, `s3.heph.dev.test`, and the DevPod wildcard `*.apps.heph.dev.test` at the k3s Traefik endpoint. Configure DNS so workstations and cluster Pods can reach Gitea. If the hostnames change, update the corresponding Ingress and configuration. Keep `object_storage.public_endpoint` identical to the S3 origin used by clients. Set the server image in `kustomization.yaml` to the registry and tag you build for your node architecture. The overlay uses the same image for storage helpers.

   In `config.yaml`, set `tenant.network_policy.cluster_cidrs` to the cluster's pod, service, and node networks. For private Git ingress outside those networks, add its address to `allowed_egress_cidrs`. Set `api_server_cidrs` to the exact API endpoint addresses used by Argo pods and set `api_server_port` if that endpoint uses a port other than 443. Platform prefetch reaches RustFS using the included pod selector and port.

   ```sh
   docker buildx build --platform linux/amd64 --push \
     -t registry.example.com/next-hephaestus/hephaestus-server:phase5 .
   ```

3. Create the Gitea and RustFS Secrets once, apply the overlay, and wait for the OAuth bootstrap. Preserve the Secrets and corresponding PVCs when redeploying. The control plane ensures the configured RustFS bucket on the first storage operation.

   ```sh
   kubectl apply -f deploy/base/control-plane/namespace.yaml
   kubectl -n hephaestus-system create secret generic gitea-secrets \
     --from-literal=GITEA__security__SECRET_KEY="$(openssl rand -hex 32)"
   kubectl -n hephaestus-system create secret generic rustfs-credentials \
     --from-literal=access-key="$(openssl rand -hex 16)" \
     --from-literal=secret-key="$(openssl rand -hex 32)"
   kubectl apply -k deploy/overlays/dev-k3s-cpu
   kubectl -n hephaestus-system wait --for=condition=complete job/gitea-oauth-bootstrap --timeout=10m
   kubectl -n hephaestus-system rollout status deploy/hephaestus-server --timeout=5m
   ```

4. Create a Gitea user once and forward the server port. Use the generated password to sign in at Gitea's configured URL.

   ```sh
   kubectl -n hephaestus-system exec deploy/gitea -- gitea admin user create \
     --username alice --email alice@example.com --random-password --admin
   kubectl -n hephaestus-system port-forward svc/hephaestus-server 8080:8080
   ```

   In another terminal, run `heph login --server http://127.0.0.1:8080` followed by `heph whoami`. For a multi-node CPU PyTorch job, all replicas sharing one `ReadWriteOnce` workspace need to fit on the volume's node. Use the `gloo` backend.

Install the Argo Workflows 3.7 controller and CRDs with the emissary executor for pipeline testing. The controller must watch the dynamically provisioned `u-*` namespaces. Install the workflow executor ClusterRole from the control-plane base. The server creates the namespace-scoped ServiceAccount and RoleBinding on submission.
