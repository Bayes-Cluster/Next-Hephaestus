#!/usr/bin/env bash
# One-click single-node k3s deployment for Next-Hephaestus.
#
# Boots the full platform on a clean Linux server: k3s (keeping its bundled
# Traefik), JobSet, Kueue with the platform's manager settings, the
# out-of-band Secrets and the Helm release — then prints the sign-in command.
# On a GPU server (--gpu, or auto-detected) it also installs HAMi and labels
# the node for the shared fractional-GPU pool.
#
#   curl -fsSL https://raw.githubusercontent.com/Bayes-Cluster/Next-Hephaestus/master/scripts/install-k3s.sh | bash -s -- [flags]
#   bash scripts/install-k3s.sh [flags]
#
# Every phase is idempotent: an existing cluster is reused, installed
# components are skipped, Secrets are never rewritten, and the Helm release
# converges on re-run. `--uninstall` only prints cleanup commands.
set -euo pipefail

# Pinned versions — bump them deliberately after re-verifying against the
# cluster. JobSet and Kueue match docs/operations.md "Deploy the chart";
# the Helm version matches CI (.github/workflows/ci.yml).
JOBSET_VERSION=v0.13.1
KUEUE_VERSION=v0.19.0
# HAMi helm chart version (release v2.11.0, hami-charts/hami). v2.11 reports
# device memory from NVML and derives the kube-scheduler image from the
# cluster version, so no memory budget or scheduler tag is passed.
HAMI_CHART_VERSION=2.11.0
HELM_VERSION=v3.18.6

HEPHAESTUS_REPO="Bayes-Cluster/Next-Hephaestus"
HEPHAESTUS_BASE="https://github.com/${HEPHAESTUS_REPO}"
K3S_INSTALL_URL="https://get.k3s.io"

release=heph
namespace=hephaestus-system
admin_user=platform-admin
admin_email=""
admin_secret=heph-gitea-admin
channel=stable
image_tag=""
chart_arg=""
mode=auto
card_memory_mib=24576
pod_cidr=""
svc_cidr=""
domain=""
print_uninstall=false
gpu=false
converged_file=""
values_file=""
helm_stage=""

cleanup() {
  if [ -n "$converged_file" ]; then rm -f "$converged_file"; fi
  if [ -n "$values_file" ]; then rm -f "$values_file"; fi
  if [ -n "$helm_stage" ]; then rm -rf "$helm_stage"; fi
}
trap cleanup EXIT

die() { printf 'install-k3s.sh: %s\n' "$1" >&2; exit 1; }
warn() { printf 'install-k3s.sh: warning: %s\n' "$1" >&2; }
step() { printf '\n==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }

usage() {
  cat <<'EOF'
Usage: install-k3s.sh [flags]

Installs k3s (unless a reachable cluster already exists), JobSet, Kueue,
HAMi (--gpu) and the Hephaestus Helm release, then prints the sign-in
command. Run as root (or `curl ... | sudo bash -s -- [flags]`).

Flags:
  --domain HOST          public origin host of the web console
                         (default: the primary IP as <dashed-ip>.nip.io)
  --namespace NAME       release namespace (default: hephaestus-system)
  --release NAME         Helm release name (default: heph)
  --admin-user NAME      first Gitea administrator (default: platform-admin)
  --admin-email ADDR     administrator e-mail (default: <admin-user>@<domain>)
  --gpu | --cpu |        force the GPU or CPU path; the default auto-detects
    --mode cpu|gpu|auto  via nvidia-smi
  --channel NAME         server image channel: stable (default), edge or
                         nightly; only the image tag changes
  --version TAG          server image tag override (implies nothing else)
  --chart DIR            install a local chart directory instead of the
                         default (the checkout's chart, or the OCI stable
                         chart when piped)
  --card-memory-mib N    physical card memory reported to billing for GPU
                         slice metering (default: 24576)
  --pod-cidr CIDR        tenant network-policy pod CIDR override
                         (default: detected from the cluster)
  --service-cidr CIDR    tenant network-policy Service CIDR override
  --uninstall            print cleanup commands; nothing is deleted
  --help                 show this help
EOF
}

while [ $# -gt 0 ]; do
  case $1 in
    -h|--help) usage; exit 0 ;;
    --uninstall) print_uninstall=true ;;
    --gpu) mode=gpu ;;
    --cpu) mode=cpu ;;
    --domain|--namespace|--release|--admin-user|--admin-email|--card-memory-mib|--pod-cidr|--service-cidr|--mode|--channel|--version|--chart)
      [ $# -ge 2 ] || die "$1 requires a value"
      case $2 in
        ''|--*) die "$1 requires a value" ;;
      esac
      if [ "$1" = --card-memory-mib ]; then
        case $2 in *[!0-9]*) die "$1 must be a number (MiB)" ;; esac
      fi
      case $1 in
        --domain) domain=$2 ;;
        --namespace) namespace=$2 ;;
        --release) release=$2 ;;
        --admin-user) admin_user=$2 ;;
        --admin-email) admin_email=$2 ;;
        --card-memory-mib) card_memory_mib=$2 ;;
        --pod-cidr) pod_cidr=$2 ;;
        --service-cidr) svc_cidr=$2 ;;
        --mode) case $2 in cpu|gpu|auto) mode=$2 ;; *) die "--mode must be cpu, gpu or auto" ;; esac ;;
        --channel) case $2 in stable|edge|nightly) channel=$2 ;; *) die "--channel must be stable, edge or nightly" ;; esac ;;
        --version) image_tag=$2 ;;
        --chart) chart_arg=$2 ;;
      esac
      shift ;;
    *) usage >&2; die "unknown flag: $1" ;;
  esac
  shift
done

if $print_uninstall; then
  cat <<EOF
Cleanup for release '$release' in namespace '$namespace' — this script deletes nothing:
  helm uninstall $release -n $namespace
  kubectl delete namespace $namespace
  kubectl delete ns -l next-hephaestus.io/tenant        # tenant namespaces
  # JobSet and Kueue, only if nothing else on the host uses them:
  kubectl delete -f https://github.com/kubernetes-sigs/jobset/releases/download/${JOBSET_VERSION}/manifests.yaml
  kubectl delete -f https://github.com/kubernetes-sigs/kueue/releases/download/${KUEUE_VERSION}/manifests.yaml
  # HAMi (GPU mode only): helm uninstall hami -n kube-system
  # k3s itself: /usr/local/bin/k3s-uninstall.sh
EOF
  exit 0
fi

if [ "$(uname -s)" != Linux ]; then
  die "this script installs k3s and needs Linux (found $(uname -s))"
fi
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture '$(uname -m)' — k3s serves amd64 and arm64" ;;
esac

if [ "$(id -u)" -ne 0 ]; then
  die "root is required for k3s, Secrets and Helm — re-run as: curl -fsSL ${HEPHAESTUS_BASE}/master/scripts/install-k3s.sh | sudo bash -s -- [flags]"
fi

for tool in curl openssl awk sed; do
  command -v "$tool" >/dev/null 2>&1 || die "missing tool: $tool"
done

# kubectl resolves the cluster through KUBECONFIG (kept if the caller set it)
# or the k3s kubeconfig; k3s's own kubectl is the last resort.
if [ -z "${KUBECONFIG:-}" ] && [ -f /etc/rancher/k3s/k3s.yaml ]; then
  export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
fi
if command -v kubectl >/dev/null 2>&1; then
  kube() { kubectl "$@"; }
else
  kube() { k3s kubectl "$@"; }
fi

cluster_ok() { kube get nodes >/dev/null 2>&1; }

ensure_helm() {
  if command -v helm >/dev/null 2>&1; then
    info "helm $(helm version --short) found"
    return
  fi
  step "Installing helm ${HELM_VERSION} (the version CI uses)"
  helm_stage=$(mktemp -d)
  tarball="helm-${HELM_VERSION}-linux-${arch}.tar.gz"
  curl -fsSL --proto '=https' -o "${helm_stage}/${tarball}" "https://get.helm.sh/${tarball}"
  curl -fsSL --proto '=https' -o "${helm_stage}/${tarball}.sha256sum" "https://get.helm.sh/${tarball}.sha256sum"
  (cd "$helm_stage" && sha256sum -c --ignore-missing "${tarball}.sha256sum")
  tar -C "$helm_stage" -xzf "${helm_stage}/${tarball}" "linux-${arch}/helm"
  install -m 0755 "${helm_stage}/linux-${arch}/helm" /usr/local/bin/helm
  info "helm $(/usr/local/bin/helm version --short) installed"
}

case $mode in
  gpu) gpu=true ;;
  cpu) gpu=false ;;
  auto)
    if command -v nvidia-smi >/dev/null 2>&1 && nvidia-smi -L >/dev/null 2>&1; then
      gpu=true
    else
      gpu=false
    fi ;;
esac
if $gpu; then
  info "GPU mode (HAMi fractional scheduling)"
else
  info "CPU mode"
fi

if [ -z "$domain" ]; then
  # || true keeps a missing tool (BusyBox hostname, no iproute2) from tripping
  # set -e — the empty $ip then reaches the die below.
  ip=$(hostname -I 2>/dev/null | awk '{print $1}' || true)
  if [ -z "$ip" ]; then
    ip=$(ip -o -4 addr show scope global 2>/dev/null | awk 'NR==1 {print $4}' | cut -d/ -f1 || true)
  fi
  [ -n "$ip" ] || die "could not detect the primary IP address — pass --domain"
  domain="$(printf '%s' "$ip" | tr '.' '-').nip.io"
fi
if [ -z "$admin_email" ]; then
  admin_email="${admin_user}@${domain}"
fi
info "domain: ${domain}"

# --- Phase 1: cluster ------------------------------------------------------
if cluster_ok; then
  step "Reusing the reachable cluster"
else
  if [ -z "${KUBECONFIG:-}" ] && [ -f /etc/rancher/k3s/k3s.yaml ]; then
    export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
  fi
  if cluster_ok; then
    step "Reusing the k3s cluster"
  elif command -v k3s >/dev/null 2>&1; then
    die "k3s is installed but its cluster is unreachable — check 'systemctl status k3s' or set KUBECONFIG"
  else
    step "Installing k3s (channel stable, bundled Traefik kept)"
    curl -sfL "$K3S_INSTALL_URL" | INSTALL_K3S_CHANNEL=stable sh -s - --write-kubeconfig-mode 644
    if [ -z "${KUBECONFIG:-}" ] && [ -f /etc/rancher/k3s/k3s.yaml ]; then
      export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
    fi
    step "Waiting for the node to become Ready"
    # kubectl wait does not wait for objects that do not exist yet — a fresh
    # k3s registers its node object a few seconds after the installer returns,
    # so poll for the node to appear before waiting for Ready.
    deadline=$((SECONDS + 300))
    until [ "$(kube get nodes --no-headers 2>/dev/null | wc -l)" -ge 1 ]; do
      [ "$SECONDS" -lt "$deadline" ] || die "k3s registered no node within 300s"
      sleep 2
    done
    kube wait --for=condition=Ready nodes --all --timeout=300s
  fi
fi
if kube -n kube-system get deploy traefik >/dev/null 2>&1; then
  info "k3s Traefik ingress found"
else
  warn "no Traefik deployment in kube-system — the platform Ingress needs an ingress controller (see charts/next-hephaestus/README.md)"
fi

# --- Phase 2: Helm and cluster dependencies ---------------------------------
ensure_helm
if kube get crd jobsets.jobset.x-k8s.io >/dev/null 2>&1; then
  step "JobSet already installed"
else
  step "Installing JobSet ${JOBSET_VERSION}"
  kube apply --server-side -f "https://github.com/kubernetes-sigs/jobset/releases/download/${JOBSET_VERSION}/manifests.yaml"
fi
if kube get crd clusterqueues.kueue.x-k8s.io >/dev/null 2>&1; then
  step "Kueue already installed"
else
  step "Installing Kueue ${KUEUE_VERSION}"
  kube apply --server-side -f "https://github.com/kubernetes-sigs/kueue/releases/download/${KUEUE_VERSION}/manifests.yaml"
fi
step "Waiting for the Kueue controller"
kube -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m

# --- Phase 3: Kueue manager config -----------------------------------------
# The platform needs the JobSet integration, a namespace selector on the
# tenant label, fair sharing and a bounded waitForPodsReady (docs/operations.md,
# "Deploy the chart" step 2); GPU mode adds the HAMi resource transformations.
# The stock ${KUEUE_VERSION} config is replaced by the converged one below; a
# config that matches neither is left untouched with a warning (die in GPU
# mode, where the transformations are required).
step "Converging the Kueue manager config"
current_config=$(kube -n kueue-system get configmap kueue-manager-config \
  -o jsonpath='{.data.controller_manager_config\.yaml}')
[ -n "$current_config" ] || die "kueue-system/kueue-manager-config has no controller_manager_config.yaml key — is Kueue ${KUEUE_VERSION} installed?"

normalize_yaml() { printf '%s' "$1" | sed -e 's/#.*//' -e 's/"//g' -e 's/[[:space:]]*$//' | sed '/^$/d'; }

stock_config=$(cat <<'EOF'
apiVersion: config.kueue.x-k8s.io/v1beta2
kind: Configuration
health:
  healthProbeBindAddress: :8081
metrics:
  bindAddress: :8443
webhook:
  port: 9443
leaderElection:
  leaderElect: true
  resourceName: c1f6bfd2.kueue.x-k8s.io
controller:
  groupKindConcurrency:
    Job.batch: 5
    Pod: 5
    Workload.kueue.x-k8s.io: 10
    LocalQueue.kueue.x-k8s.io: 5
    Cohort.kueue.x-k8s.io: 1
    ClusterQueue.kueue.x-k8s.io: 5
    ResourceFlavor.kueue.x-k8s.io: 1
clientConnection:
  qps: 300
  burst: 500
integrations:
  frameworks:
  - batch/job
  - kubeflow.org/mpijob
  - ray.io/rayjob
  - ray.io/raycluster
  - ray.io/rayservice
  - jobset.x-k8s.io/jobset
  - workload.codeflare.dev/appwrapper
  - trainer.kubeflow.org/trainjob
  - pod
  - deployment
  - statefulset
  - leaderworkerset.x-k8s.io/leaderworkerset
EOF
)

converged_file=$(mktemp)
cat > "$converged_file" <<'EOF'
apiVersion: config.kueue.x-k8s.io/v1beta2
kind: Configuration
health:
  healthProbeBindAddress: :8081
metrics:
  bindAddress: :8443
webhook:
  port: 9443
leaderElection:
  leaderElect: true
  resourceName: c1f6bfd2.kueue.x-k8s.io
controller:
  groupKindConcurrency:
    Job.batch: 5
    Pod: 5
    Workload.kueue.x-k8s.io: 10
    LocalQueue.kueue.x-k8s.io: 5
    Cohort.kueue.x-k8s.io: 1
    ClusterQueue.kueue.x-k8s.io: 5
    ResourceFlavor.kueue.x-k8s.io: 1
clientConnection:
  qps: 300
  burst: 500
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
EOF
if $gpu; then
  cat >> "$converged_file" <<'EOF'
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
EOF
fi

current_norm=$(normalize_yaml "$current_config")
if [ "$current_norm" = "$(normalize_yaml "$(< "$converged_file")")" ]; then
  info "Kueue manager config already converged"
elif [ "$current_norm" = "$(normalize_yaml "$stock_config")" ]; then
  info "replacing the stock ${KUEUE_VERSION} config with:"
  cat "$converged_file"
  kube create configmap kueue-manager-config -n kueue-system \
    --from-file=controller_manager_config.yaml="$converged_file" \
    --dry-run=client -o yaml | kube apply -f -
  kube -n kueue-system rollout restart deploy/kueue-controller-manager
  kube -n kueue-system rollout status deploy/kueue-controller-manager --timeout=5m
else
  warn "kueue-system/kueue-manager-config matches neither the stock ${KUEUE_VERSION} config nor this script's converged config — leaving it untouched"
  warn "merge the platform settings into it by hand (docs/operations.md, 'Deploy the chart' step 2) and re-run this script"
  if $gpu; then
    die "GPU mode needs the HAMi resource transformations in the Kueue manager config"
  fi
fi

# --- Phase 4: HAMi (GPU mode) ----------------------------------------------
if $gpu; then
  step "Checking the NVIDIA driver"
  nvidia-smi -L >/dev/null 2>&1 || die "nvidia-smi found no GPU — install the NVIDIA driver first (docs/operations.md, 'Deploy the chart' step 1)"
  if ! command -v nvidia-ctk >/dev/null 2>&1 && ! command -v nvidia-container-toolkit >/dev/null 2>&1; then
    warn "NVIDIA container toolkit not found on PATH — the HAMi device plugin needs an NVIDIA-capable container runtime"
  fi
  if kube -n kube-system get deploy hami-scheduler >/dev/null 2>&1; then
    step "HAMi already installed"
  else
    step "Installing HAMi ${HAMI_CHART_VERSION} (chart hami-charts/hami)"
    helm repo add hami-charts "https://project-hami.github.io/HAMi/" --force-update
    helm upgrade --install hami hami-charts/hami \
      --version "$HAMI_CHART_VERSION" -n kube-system
  fi
  step "Labeling the node for the shared GPU pool"
  node=$(hostname)
  if kube get node "$node" >/dev/null 2>&1; then
    kube label node "$node" gpu=on next-hephaestus.io/gpu-pool=shared --overwrite
  else
    warn "node '$node' not found — labeling every node instead"
    for n in $(kube get nodes -o name); do
      kube label "$n" gpu=on next-hephaestus.io/gpu-pool=shared --overwrite
    done
  fi
  step "Waiting for the HAMi scheduler and device plugin"
  kube -n kube-system rollout status deploy/hami-scheduler --timeout=5m
  kube -n kube-system rollout status daemonset/hami-device-plugin --timeout=5m
  warn "quickstart scope: point Prometheus at DCGM/HAMi metrics to meter GPU usage (docs/operations.md)"
fi

# --- Phase 5: cluster CIDRs -------------------------------------------------
# The /16 rooting assumes k3s's IPv4 layout; anything else (IPv6, kubeadm
# CIDR shapes) leaves the CIDRs unset and the values file defaults apply.
if [ -z "$pod_cidr" ]; then
  p=$(kube get nodes -o jsonpath='{.items[0].spec.podCIDR}')
  [ -n "$p" ] || die "could not detect the pod CIDR — pass --pod-cidr"
  case $p in
    [0-9]*.[0-9]*.[0-9]*.[0-9]*/[0-9]*)
      pod_cidr=$(printf '%s' "$p" | awk -F. '{print $1"."$2".0.0/16"}') ;;
    *)
      warn "detected pod CIDR '${p}' is not IPv4 — leaving the tenant network policy CIDRs to the values file; pass --pod-cidr for full isolation" ;;
  esac
fi
if [ -z "$svc_cidr" ]; then
  s=$(kube get svc kubernetes -n default -o jsonpath='{.spec.clusterIP}')
  [ -n "$s" ] || die "could not detect the Service CIDR — pass --service-cidr"
  case $s in
    [0-9]*.[0-9]*.[0-9]*.[0-9]*)
      svc_cidr=$(printf '%s' "$s" | awk -F. '{print $1"."$2".0.0/16"}') ;;
    *)
      warn "detected Service CIDR base '${s}' is not IPv4 — leaving the tenant network policy CIDRs to the values file; pass --service-cidr for full isolation" ;;
  esac
fi
info "tenant network policy CIDRs: pod ${pod_cidr:-<values-file default>}, service ${svc_cidr:-<values-file default>}"

# --- Phase 6: Secrets -------------------------------------------------------
# Created only when absent — re-runs never rewrite or rotate them.
step "Creating the out-of-band Secrets (existing ones stay untouched)"
if ! kube get namespace "$namespace" >/dev/null 2>&1; then
  kube create namespace "$namespace"
fi
if kube -n "$namespace" get secret hephaestus-server-secrets >/dev/null 2>&1; then
  info "secret hephaestus-server-secrets exists — untouched"
else
  kube -n "$namespace" create secret generic hephaestus-server-secrets \
    --from-literal=HEPH_WEB_SIGNING_KEY="$(openssl rand -hex 32)"
  info "created secret hephaestus-server-secrets (HEPH_WEB_SIGNING_KEY)"
fi
if kube -n "$namespace" get secret gitea-secrets >/dev/null 2>&1; then
  info "secret gitea-secrets exists — untouched"
else
  kube -n "$namespace" create secret generic gitea-secrets \
    --from-literal=GITEA__security__SECRET_KEY="$(openssl rand -hex 32)"
  info "created secret gitea-secrets (GITEA__security__SECRET_KEY)"
fi
admin_password=""
if kube -n "$namespace" get secret "$admin_secret" >/dev/null 2>&1; then
  # Re-runs converge on the stored administrator: a --admin-user that differs
  # from the first run's choice would otherwise name a user with no password.
  stored_user=$(kube -n "$namespace" get secret "$admin_secret" -o jsonpath='{.data.username}' | base64 -d)
  [ -n "$stored_user" ] || die "secret ${admin_secret} exists but carries no username key — delete it and re-run"
  if [ "$stored_user" != "$admin_user" ]; then
    info "secret ${admin_secret} already names administrator '${stored_user}' — wiring that username instead of '${admin_user}'"
    admin_user=$stored_user
  fi
  info "secret ${admin_secret} exists — untouched"
else
  admin_password=$(openssl rand -hex 16)
  kube -n "$namespace" create secret generic "$admin_secret" \
    --from-literal=username="$admin_user" \
    --from-literal=email="$admin_email" \
    --from-literal=password="$admin_password"
  info "created secret ${admin_secret} (username ${admin_user})"
fi

# --- Phase 7: Helm release --------------------------------------------------

# The release tag names the server image (release.yml pushes that tag,
# pre-releases included) and, for piped runs, the values-file ref.
# Chart.yaml carries appVersion: main as a transitional default, so the
# stable channel must pin the tag explicitly — without it the release would
# run the rolling, IfNotPresent-cached :main edge image.
release_tag=""
if [ "$channel" = stable ] && [ -z "$image_tag" ]; then
  final=$(curl -fsSL --proto '=https' -o /dev/null -w '%{url_effective}' "${HEPHAESTUS_BASE}/releases/latest") \
    || die "could not resolve the latest release"
  release_tag=${final##*/}
  case $release_tag in
    ''|*[!A-Za-z0-9._-]*) die "unexpected release tag from ${HEPHAESTUS_BASE}/releases/latest: ${release_tag}" ;;
  esac
  info "stable channel: pinning the server image to release ${release_tag}"
fi

# The chart comes from the checkout when the script runs from one, otherwise
# from the OCI chart published by releases (builds.yml publishes no chart).
# The scenario values file always comes with the chart so both stay in step.
script_dir=""
if [ -n "${BASH_SOURCE[0]:-}" ]; then
  script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd) || script_dir=""
fi
if [ -n "$chart_arg" ]; then
  chart_ref=$chart_arg
  [ -f "${chart_ref}/Chart.yaml" ] || die "--chart must name a chart directory (found no Chart.yaml in ${chart_ref})"
elif [ -n "$script_dir" ] && [ -f "${script_dir}/../charts/next-hephaestus/Chart.yaml" ]; then
  chart_ref="${script_dir}/../charts/next-hephaestus"
else
  chart_ref="oci://ghcr.io/bayes-cluster/charts/next-hephaestus"
fi
if [ -f "${chart_ref}/values-dev-cpu.yaml" ]; then
  if $gpu; then
    values_file="${chart_ref}/values-dev-gpu.yaml"
  else
    values_file="${chart_ref}/values-dev-cpu.yaml"
  fi
  [ -f "$values_file" ] || die "chart ${chart_ref} does not carry $(basename "$values_file")"
else
  step "Fetching the scenario values"
  if [ -n "$release_tag" ]; then
    values_ref=$release_tag
  else
    values_ref=master
  fi
  values_name=$([ "$gpu" = true ] && printf values-dev-gpu.yaml || printf values-dev-cpu.yaml)
  values_file=$(mktemp)
  curl -fsSL --proto '=https' -o "$values_file" \
    "https://raw.githubusercontent.com/${HEPHAESTUS_REPO}/${values_ref}/charts/next-hephaestus/${values_name}" \
    || die "could not fetch ${values_name} from ${HEPHAESTUS_REPO}@${values_ref} — pass --chart pointing at a checkout's charts/next-hephaestus (the values file ships with the chart)"
  [ -s "$values_file" ] || die "could not fetch ${values_name} from ${HEPHAESTUS_REPO}@${values_ref} — pass --chart pointing at a checkout's charts/next-hephaestus (the values file ships with the chart)"
  info "${values_name} @ ${values_ref} (chart: ${chart_ref})"
fi

set_args=(
  --set "domain=${domain}"
  --set "appsDomain=*.apps.${domain}"
  --set "gitea.host=gitea.${domain}"
  --set "gitea.admin.existingSecret=${admin_secret}"
  --set "config.auth.admin_usernames[0]=${admin_user}"
)
if [ -n "$pod_cidr" ] && [ -n "$svc_cidr" ]; then
  set_args+=(
    --set "config.tenant.network_policy.cluster_cidrs[0]=${pod_cidr}"
    --set "config.tenant.network_policy.cluster_cidrs[1]=${svc_cidr}"
  )
fi
if $gpu; then
  set_args+=(--set "config.billing.card_memory_mib=${card_memory_mib}")
fi
case $channel in
  edge) set_args+=(--set image.tag=main --set imagePullPolicy=Always) ;;
  nightly) set_args+=(--set image.tag=nightly --set imagePullPolicy=Always) ;;
esac
if [ -n "$release_tag" ]; then
  set_args+=(--set "image.tag=${release_tag}")
fi
if [ -n "$image_tag" ]; then
  set_args+=(--set "image.tag=${image_tag}")
fi

step "Installing the release '${release}' into namespace '${namespace}'"
helm upgrade --install "$release" "$chart_ref" -n "$namespace" \
  "${set_args[@]}" -f "$values_file" --timeout 10m

step "Waiting for the control plane"
kube -n "$namespace" rollout status deploy/hephaestus-server --timeout=10m
kube -n "$namespace" rollout status deploy/gitea --timeout=10m

# --- Summary -----------------------------------------------------------------
step "Deployment complete"
printf '  Web console   : http://%s\n' "$domain"
printf '  Admin user    : %s\n' "$admin_user"
if [ -n "$admin_password" ]; then
  printf '  Admin password: %s\n' "$admin_password"
else
  printf '  Admin password: kubectl -n %s get secret %s -o jsonpath="{.data.password}" | base64 -d\n' "$namespace" "$admin_secret"
fi
printf '  Sign in       : heph login http://%s\n' "$domain"
if ! command -v heph >/dev/null 2>&1; then
  printf '  CLI not found — install it first:\n'
  printf '    curl -fsSL https://raw.githubusercontent.com/%s/master/scripts/install.sh | sh\n' "$HEPHAESTUS_REPO"
fi
if $gpu; then
  printf '  GPU metering  : point Prometheus at DCGM/HAMi metrics (docs/operations.md)\n'
fi
