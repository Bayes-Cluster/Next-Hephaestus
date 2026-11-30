# Phase 11 live k3s rollout

On 2026-11-30, `hephaestus-system/hephaestus-server` rolled out source revision
`de9dd93e861f480a29ff27448e5f0c97f01f7b22`, including a fresh Web UI build.
The Deployment and `HEPH_SERVER_IMAGE` use
`docker.io/library/hephaestus-server:phase11-de9dd93`. The linux/amd64 image
was imported into containerd on `optiplex5060` and `thinkpadx13-2022`.
Both nodes reported manifest digest
`sha256:8edc1b5f2daae2d8e4fc2995793caed18a90f6ea98d50e53dc5fa2f78b2dbee6`.

Applied `deploy/base/control-plane/rbac.yaml` and created
`hephaestus-server-config` from the prior `hephaestus-server-config-phase8`.
The new ConfigMap preserves OIDC, Gitea, domain and SQLite settings. The storage
pool uses `juicefs-sc` with public approval required. Tenant workspaces use
`juicefs-sc`, `ReadWriteMany` and `20Gi`. Platform object storage is disabled
and the Deployment no longer injects the bundled S3 credentials.

The three inventoried completed artifact-copy Jobs and their Pods were absent
after cleanup, and the three `artifact-source-u-phase11-*` claims were deleted.
The bundled RustFS Deployment, Service and Ingress were deleted. The
`rustfs-data` PVC remains Bound at 20Gi, and `public-artifacts-pvc` remains
Bound at 100Gi RWX.

The Deployment reported a successful rollout. Pod
`hephaestus-server-7565d84ff9-mwgzq` was `1/1` Ready with zero restarts and its
startup log contained only the HTTP listener message. Kubernetes authorization
checks confirmed that the server service account can create Jobs, read
StorageClasses and update the `hephaestus-storage` ResourceQuota.

| Ingress check | Observed result |
| --- | --- |
| `GET /healthz` | `200` with `{"status":"ok"}` |
| `GET /api/v1/auth/config` | `200` with the configured Gitea issuer and `next-hephaestus-cli` client ID |
| `GET /api/v1/artifacts` without credentials | `401 UNAUTHENTICATED` |
| `GET /` and embedded JS and CSS | `200`, byte-for-byte match with the build, OAuth2 sign-in page rendered in Chromium |
