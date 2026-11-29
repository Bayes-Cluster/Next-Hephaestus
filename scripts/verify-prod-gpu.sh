#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat <<'EOF'
Usage: scripts/verify-prod-gpu.sh [options]

Log in with heph first. Flags override the corresponding environment variables.
  --cpu-only                 Skip fractional GPU, NCCL, and GPU billing checks
  --heph PATH                HEPH_BIN (default: heph on PATH)
  --server URL               HEPH_SERVER (default: saved login server)
  --flavor NAME              HEPH_FLAVOR (default: cpu-small)
  --image NAME               HEPH_IMAGE (default: ubuntu-dev)
  --resize-flavor NAME       HEPH_RESIZE_FLAVOR (optional alternate CPU flavor)
  --storage-class NAME       HEPH_STORAGE_CLASS (default: juicefs-sc in CPU-only mode,
                             shared-rwx otherwise)
  --access-mode MODE         HEPH_ACCESS_MODE (default: ReadWriteMany)
  --skip-s3-prefetch         Skip the DevPod S3 mount, keeping transfers and export
  --gpu-flavor NAME          HEPH_GPU_FLAVOR (default: gpu-quarter)
  --gpu-image NAME           HEPH_GPU_IMAGE (default: pytorch-cu124)
  --ddp-flavor NAME          HEPH_DDP_FLAVOR (default: gpu-1x per replica)
  --working-dir DIR          HEPH_WORKING_DIR (default: repository root)
                             Git checkout with a cluster-reachable origin and commit
  --check-billing-hold       Verify warning and hold using a disposable prepaid tenant
                             with a small positive balance and short grace period
  --timeout SECONDS          HEPH_VERIFY_TIMEOUT (default: 600 per wait)
  --help                     Show this help

Set HEPH_MCP_TOKEN for a separate MCP audience. The CLI ID token is used by default.
EOF
}

die() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
step() { printf '\n==> %s\n' "$*"; }

heph_bin=${HEPH_BIN:-heph}
server=${HEPH_SERVER:-}
flavor=${HEPH_FLAVOR:-cpu-small}
image=${HEPH_IMAGE:-ubuntu-dev}
resize_flavor=${HEPH_RESIZE_FLAVOR:-}
storage_class=${HEPH_STORAGE_CLASS:-}
access_mode=${HEPH_ACCESS_MODE:-ReadWriteMany}
gpu_flavor=${HEPH_GPU_FLAVOR:-gpu-quarter}
gpu_image=${HEPH_GPU_IMAGE:-pytorch-cu124}
ddp_flavor=${HEPH_DDP_FLAVOR:-gpu-1x}
working_dir=${HEPH_WORKING_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
timeout=${HEPH_VERIFY_TIMEOUT:-600}
cpu_only=false
prefetch=true
check_billing_hold=false
while (( $# > 0 )); do
    case $1 in
        --help|-h) usage; exit 0 ;;
        --cpu-only) cpu_only=true; shift ;;
        --skip-s3-prefetch) prefetch=false; shift ;;
        --check-billing-hold) check_billing_hold=true; shift ;;
        --heph|--server|--flavor|--image|--resize-flavor|--storage-class|--access-mode|\
        --gpu-flavor|--gpu-image|--ddp-flavor|--working-dir|--timeout)
            [[ $# -ge 2 && -n $2 && $2 != --* ]] || die "$1 requires a value"
            case $1 in
                --heph) heph_bin=$2 ;;
                --server) server=$2 ;;
                --flavor) flavor=$2 ;;
                --image) image=$2 ;;
                --resize-flavor) resize_flavor=$2 ;;
                --storage-class) storage_class=$2 ;;
                --access-mode) access_mode=$2 ;;
                --gpu-flavor) gpu_flavor=$2 ;;
                --gpu-image) gpu_image=$2 ;;
                --ddp-flavor) ddp_flavor=$2 ;;
                --working-dir) working_dir=$2 ;;
                --timeout) timeout=$2 ;;
            esac
            shift 2 ;;
        *) die "unknown option $1 (see --help)" ;;
    esac
done

[[ $timeout =~ ^[1-9][0-9]{0,5}$ ]] || die '--timeout must be a positive integer in seconds'
for binary in "$heph_bin" jq curl git; do
    command -v "$binary" >/dev/null || die "missing executable $binary"
done
if $cpu_only; then
    storage_class=${storage_class:-juicefs-sc}
    if $check_billing_hold; then die '--check-billing-hold requires GPU mode'; fi
else
    storage_class=${storage_class:-shared-rwx}
    git -C "$working_dir" rev-parse --verify HEAD >/dev/null || die 'GPU mode needs a committed Git checkout'
    git -C "$working_dir" remote get-url origin >/dev/null || die 'GPU mode needs a Git origin reachable by Pods'
fi
credentials=$HOME/.config/next-hephaestus/credentials.json
login_server=$(jq -er '.server' "$credentials") || die 'run heph login first'
server=${server:-$login_server}
server=${server%/}
[[ $server == "$login_server" ]] || die 'run heph login for the selected server'
[[ $server == https://* || $server == http://* ]] || die 'expected an HTTP(S) server origin'

heph() { "$heph_bin" --server "$server" "$@"; }

tmp=$(mktemp -d)
run="smoke-$(date -u +%Y%m%d%H%M%S)-$(basename "$tmp" | tr '[:upper:]' '[:lower:]' | tr -cd 'a-z0-9' | tail -c 8)"
pod="${run}-cpu"
vpod="${run}-vgpu"
job="${run}-nccl"
volume="${run}-vol"
secret="${run}-env"
sync_dest="/workspace/$run"
prefix="$run"
payload="$prefix/input/payload.txt"
volume_created=false
objects_created=false
secret_created=false
pod_created=false
vpod_created=false
job_created=false
sync_written=false

wait_for() {
    local description=$1 deadline=$((SECONDS + timeout))
    shift
    until "$@"; do
        (( SECONDS < deadline )) || die "timed out waiting for $description"
        sleep 3
    done
}

delete_if_present() {
    if heph "$@" >"$tmp/cleanup-error" 2>&1 || grep -q '^NOT_FOUND:' "$tmp/cleanup-error"; then return 0; fi
    cat "$tmp/cleanup-error" >&2
    return 1
}

cleanup() {
    local result=$? failed=0 deadline
    trap - EXIT
    set +e
    if $job_created; then delete_if_present cancel "$job" || failed=1; fi
    if $vpod_created; then delete_if_present dev delete "$vpod" || failed=1; fi
    if $sync_written; then
        heph dev exec "$pod" -- rm -rf -- "$sync_dest" || failed=1
    fi
    if $pod_created; then delete_if_present dev delete "$pod" || failed=1; fi
    if $secret_created; then delete_if_present secret delete "$secret" || failed=1; fi
    if $volume_created; then
        deadline=$((SECONDS + 60))
        until heph volume delete "$volume" >"$tmp/cleanup-volume" 2>&1 ||
            grep -q '^NOT_FOUND:' "$tmp/cleanup-volume"; do
            if (( SECONDS >= deadline )); then
                cat "$tmp/cleanup-volume" >&2
                failed=1
                break
            fi
            sleep 3
        done
    fi
    if $objects_created; then heph data rm "$prefix/" --recursive || failed=1; fi
    rm -rf -- "$tmp"
    if (( failed != 0 )); then
        printf 'Cleanup incomplete. Inspect resources named %s-* and S3 prefix %s/.\n' "$run" "$prefix" >&2
        if (( result == 0 )); then result=1; fi
    fi
    exit "$result"
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

bearer_header() {
    local token=${1:-}
    if [[ -z $token ]]; then token=$(jq -er '.id_token | select(length > 0)' "$credentials") || return 1; fi
    [[ $token != *[[:space:]]* ]] || die 'invalid Bearer token'
    (umask 077; printf 'Authorization: Bearer %s\n' "$token" >"$tmp/auth-header")
}

http_status() {
    curl -q --silent --show-error --connect-timeout 10 --max-time 30 \
        --output "$tmp/http-body" --write-out '%{http_code}' "$@"
}

ready() {
    heph dev exec "$1" -- true >"$tmp/ready-out" 2>"$tmp/ready-error" || {
        cat "$tmp/ready-error" >&2
        return 1
    }
}

delete_volume() {
    if heph volume delete "$volume" >"$tmp/delete-volume" 2>&1; then return 0; fi
    cat "$tmp/delete-volume" >&2
    if ! grep -q '^CONFLICT:' "$tmp/delete-volume"; then die 'volume deletion failed'; fi
    return 1
}

export_finished() {
    local item
    item=$(heph data exports --json | jq -c --arg id "$export_id" '.[]? | select(.id == $id)') || return 1
    case $(jq -r '.status' <<<"$item") in
        succeeded) jq -e '.object_count == 1 and .bytes_transferred > 0' <<<"$item" >/dev/null ;;
        failed) die "export failed: $(jq -r '.error_message' <<<"$item")" ;;
        *) return 1 ;;
    esac
}

step "Identity, catalog and quota ($run)"
heph --json whoami | jq -e '.username and (.namespace | length > 0)' >/dev/null
heph --json flavors >"$tmp/flavors"
heph --json images >"$tmp/images"
jq -e --arg name "$flavor" 'any(.[]; .name == $name and (.supported_kinds | index("devpod")))' "$tmp/flavors" >/dev/null || die "CPU DevPod flavor $flavor is unavailable"
jq -e --arg name "$image" 'any(.[]; .name == $name)' "$tmp/images" >/dev/null || die "image $image is unavailable"
if [[ -n $resize_flavor ]]; then
    [[ $resize_flavor != "$flavor" ]] || die '--resize-flavor must differ from --flavor'
    jq -e --arg name "$resize_flavor" 'any(.[]; .name == $name and (.supported_kinds | index("devpod")))' "$tmp/flavors" >/dev/null || die "resize flavor $resize_flavor is unavailable"
fi
heph --json quota | jq -e '.local_queue.name and .cluster_queue.name' >/dev/null
heph --json billing | jq -e '.mode == "showback" or .mode == "prepaid"' >/dev/null

step 'Self-service volume'
volume_created=true
heph volume create "$volume" --size 1Gi --storage-class "$storage_class" --access-mode "$access_mode" --json
heph volume list --json | jq -e --arg name "$volume" --arg sc "$storage_class" --arg mode "$access_mode" \
    'any(.[]; .name == $name and .storage_class == $sc and .access_mode == $mode)' >/dev/null

step 'Presigned object storage roundtrip'
printf 'smoke payload for %s\n' "$run" >"$tmp/payload.txt"
objects_created=true
heph data put "$tmp/payload.txt" "$payload"
heph data ls "$prefix/input/" --json | jq -e --arg path "$payload" 'any(.objects[]; .path == $path and .size > 0)' >/dev/null
bytes=$(wc -c <"$tmp/payload.txt" | tr -d '[:space:]')
heph data du "$prefix/input/" --json | jq -e --argjson bytes "$bytes" '.object_count == 1 and .total_bytes == $bytes' >/dev/null
heph data get "$payload" "$tmp/download.txt"
cmp "$tmp/payload.txt" "$tmp/download.txt"
heph data rm "$payload"
heph data du "$prefix/input/" --json | jq -e '.object_count == 0' >/dev/null
if $prefetch; then heph data put "$tmp/payload.txt" "$payload"; fi

step 'Secrets Vault metadata and DevPod storage'
secret_created=true
heph secret set "$secret" "HEPH_SMOKE_MARKER=value-$run"
heph secret list --json | jq -e --arg name "$secret" \
    'any(.[]; .name == $name and .keys == ["HEPH_SMOKE_MARKER"] and
        (keys == ["created_at", "keys", "name", "updated_at"]))' >/dev/null

pod_args=(--name "$pod" --image "$image" --flavor "$flavor" --env-secret "$secret"
    --mount "vol:$volume:/smoke-volume" --shm-size 256Mi --scratch-size 256Mi)
if $prefetch; then pod_args+=(--mount "s3://$prefix/input:/smoke-s3"); fi
pod_created=true
heph dev create "${pod_args[@]}"
wait_for "DevPod $pod to accept exec" ready "$pod"
heph dev exec "$pod" -- sh -euc '
    test "$HEPH_SMOKE_MARKER" = "value-$1"
    grep -q " /dev/shm .* - tmpfs " /proc/self/mountinfo
    grep -q " /scratch " /proc/self/mountinfo
    test "$(df -Pk /dev/shm | awk "NR == 2 {print \$2}")" = 262144
    touch /scratch/smoke
    mkdir /smoke-volume/artifacts
    printf "smoke payload for %s\n" "$1" > /smoke-volume/artifacts/payload.txt
    if [ "$2" = true ]; then cmp /smoke-s3/payload.txt /smoke-volume/artifacts/payload.txt; fi
' sh "$run" "$prefetch"

bearer_header
status=$(http_status --header "@$tmp/auth-header" --request DELETE "$server/api/v1/volumes/$volume")
[[ $status == 409 ]] && jq -e '.error.code == "CONFLICT"' "$tmp/http-body" >/dev/null || die "expected in-use volume HTTP 409, got $status"

step 'Non-interactive exec, sync, stop and start'
if heph dev exec "$pod" --json -- sh -c 'printf smoke-out; printf smoke-err >&2; exit 37' >"$tmp/exec.json"; then
    die 'dev exec unexpectedly succeeded for a nonzero command'
fi
jq -e '.stdout == "smoke-out" and .stderr == "smoke-err" and .exit_code == 37' "$tmp/exec.json" >/dev/null
mkdir "$tmp/sync"
printf 'ignored.txt\n' >"$tmp/sync/.gitignore"
printf 'ignored\n' >"$tmp/sync/ignored.txt"
printf '%s\n' "$run" >"$tmp/sync/synced.txt"
sync_written=true
heph sync "$pod" "$tmp/sync" --dest "$sync_dest"
heph dev exec "$pod" -- sh -euc 'test "$(cat "$1/synced.txt")" = "$2"; test ! -e "$1/ignored.txt"; rm -r -- "$1"' sh "$sync_dest" "$run"
sync_written=false
heph dev stop "$pod" --json | jq -e '.stop_reason == "manual"' >/dev/null
if heph dev exec "$pod" -- true >"$tmp/stopped" 2>&1; then die 'manual stop allowed exec'; fi
grep -q '^DEV_POD_STOPPED:' "$tmp/stopped" || die "unexpected stopped exec response: $(cat "$tmp/stopped")"
heph dev start "$pod" --json | jq -e '.stop_reason == ""' >/dev/null
wait_for "DevPod $pod to restart" ready "$pod"
if [[ -n $resize_flavor ]]; then
    heph dev resize "$pod" --flavor "$resize_flavor" --json | jq -e --arg flavor "$resize_flavor" '.flavor == $flavor' >/dev/null
    wait_for "DevPod $pod to accept exec after resize" ready "$pod"
fi
heph dev exec "$pod" -- test -s /smoke-volume/artifacts/payload.txt
heph dev delete "$pod"
pod_created=false
heph secret delete "$secret"
secret_created=false
heph secret list --json | jq -e --arg name "$secret" 'all(.[]?; .name != $name)' >/dev/null

step 'Durable export after DevPod deletion'
export_id=$(heph data export --from "vol:$volume:/artifacts" --to "s3://$prefix/export" --json | jq -er '.id')
wait_for "export $export_id to succeed" export_finished
heph data get "$prefix/export/payload.txt" "$tmp/export.txt"
cmp "$tmp/payload.txt" "$tmp/export.txt"
wait_for 'volume to detach' delete_volume
volume_created=false

step 'Streamable HTTP MCP authentication and platform events'
initialize='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"heph-smoke","version":"1.0"}}}'
mcp_args=(--header 'Content-Type: application/json' --header 'Accept: application/json, text/event-stream'
    --data "$initialize" "$server/mcp")
status=$(http_status "${mcp_args[@]}")
[[ $status == 401 ]] || die "expected unauthenticated MCP HTTP 401, got $status"
bearer_header "${HEPH_MCP_TOKEN:-}"
status=$(http_status --header "@$tmp/auth-header" "${mcp_args[@]}")
[[ $status == 200 ]] || die "expected authenticated MCP HTTP 200, got $status"
jq -e '.id == 1 and .result.protocolVersion and .result.serverInfo.name' "$tmp/http-body" >/dev/null
heph events --json | jq -e '(. // []) | type == "array" and all(.[]; (.id | type) == "number" and (.kind | type) == "string")' >/dev/null

if $cpu_only; then
    step 'CPU acceptance passed'
    exit 0
fi

step 'Fractional HAMi GPU allocation'
fractional=$(jq -ce --arg name "$gpu_flavor" '.[] | select(.name == $name and
    .isolation_profile == "shared-vgpu" and (.gpu_mem_mib > 0) and
    (.gpu_cores > 0 and .gpu_cores < 100) and (.supported_kinds | index("devpod")))' "$tmp/flavors") || die "choose a fractional DevPod flavor with --gpu-flavor"
gpu_count=$(jq -er '.gpu' <<<"$fractional")
gpu_mem=$(jq -er '.gpu_mem_mib' <<<"$fractional")
jq -e --arg name "$ddp_flavor" 'any(.[]; .name == $name and .gpu >= 1 and
    .isolation_profile == "exclusive-gpu" and (.supported_kinds | index("jobset")))' "$tmp/flavors" >/dev/null || die "choose an exclusive JobSet flavor with --ddp-flavor"
jq -e --arg name "$gpu_image" 'any(.[]; .name == $name)' "$tmp/images" >/dev/null || die "GPU image $gpu_image is unavailable"

heph --json billing >"$tmp/billing-before"
jq -e '.mode == "prepaid" and .billing_state == "normal" and .balance_micros > 0' "$tmp/billing-before" >/dev/null || die 'GPU acceptance needs a funded prepaid tenant in normal standing'
gpu_started=$(date -u +%Y-%m-%dT%H:%M:00Z)

vpod_created=true
heph dev create --name "$vpod" --flavor "$gpu_flavor" --image "$gpu_image" --no-workspace --idle-timeout 30
wait_for 'fractional DevPod readiness' ready "$vpod"
heph dev exec "$vpod" -- nvidia-smi --query-gpu=memory.total --format=csv,noheader,nounits >"$tmp/gpu-memory"
awk -v expected_count="$gpu_count" -v expected_mem="$gpu_mem" '
    $0 !~ /^[[:space:]]*[0-9]+[[:space:]]*$/ { bad = 1 }
    $1 > expected_mem || $1 < expected_mem - 256 { bad = 1 }
    END { exit (bad || NR != expected_count) }
' "$tmp/gpu-memory" || die "nvidia-smi expected $gpu_count device(s) limited to $gpu_mem MiB, got $(cat "$tmp/gpu-memory")"

step 'Two-replica NCCL JobSet with Kueue admission'
nccl_check=$(cat <<'PY'
import datetime
import os
import time

import torch
import torch.distributed as dist

assert os.statvfs('/dev/shm').f_blocks * os.statvfs('/dev/shm').f_frsize >= 1024**3
assert torch.cuda.device_count() >= 1
torch.cuda.set_device(0)
dist.init_process_group('nccl', timeout=datetime.timedelta(seconds=180))
assert dist.get_world_size() == 2
value = torch.tensor([dist.get_rank() + 1], device='cuda:0')
dist.all_reduce(value)
assert value.item() == 3, value.item()
print(f'NCCL smoke passed on rank {dist.get_rank()}', flush=True)
# Remain active across the minute billing tick and the admission poll.
time.sleep(75)
dist.barrier()
dist.destroy_process_group()
PY
)
job_created=true
heph run --kind jobset --name "$job" --flavor "$ddp_flavor" --image "$gpu_image" \
    --replicas 2 --shm-size 1Gi --no-workspace --working-dir "$working_dir" -- python -c "$nccl_check"

job_info() {
    local info
    info=$(heph --json ps | jq -c --arg name "$job" '.[]? | select(.name == $name)') || return 1
    if [[ $(jq -r '.status' <<<"$info") == Failed ]]; then
        printf '%s\n' "$info" >&2
        heph logs "$job" --tail 50 >&2 || true
        die "JobSet $job failed"
    fi
    printf '%s\n' "$info" >"$tmp/job-info"
}

job_has() {
    job_info && jq -e "$1" "$tmp/job-info" >/dev/null
}

wait_for 'JobSet Kueue admission' job_has '.admission.admitted == true and (.admission.cluster_queue | length > 0)'
wait_for 'JobSet success with both replicas' job_has '.status == "Succeeded" and ([.pods[]? | select(.phase == "Succeeded")] | length == 2)'
heph logs "$job" --tail 50 >"$tmp/nccl-logs"
grep -q 'NCCL smoke passed on rank 0' "$tmp/nccl-logs"
grep -q 'NCCL smoke passed on rank 1' "$tmp/nccl-logs"

step 'GPU metering and prepaid balance'
gpu_charge_recorded() {
    local status
    heph --json billing >"$tmp/billing-after" || return 1
    bearer_header || return 1
    status=$(http_status --header "@$tmp/auth-header" --get --data-urlencode "from=$gpu_started" \
        "$server/api/v1/billing/usage") || return 1
    [[ $status == 200 ]] || die "billing usage returned HTTP $status"
    jq -e --arg vp "$vpod" --arg vf "$gpu_flavor" --arg job "$job" --arg jf "$ddp_flavor" '
        any(.buckets[]; .workload_name == $vp and .workload_kind == "devpod" and .flavor == $vf and
            .vgpu_fraction > 0 and .vgpu_fraction < 1 and .cost_micros > 0) and
        any(.buckets[]; .workload_name == $job and .workload_kind == "jobset" and .flavor == $jf and
            .vgpu_fraction >= 1 and .cost_micros > 0)
    ' "$tmp/http-body" >/dev/null &&
    jq -e --slurpfile before "$tmp/billing-before" '.mode == "prepaid" and
        .total_spend_micros > $before[0].total_spend_micros and .balance_micros < $before[0].balance_micros' \
        "$tmp/billing-after" >/dev/null
}
wait_for 'fractional and whole GPU usage and prepaid charge' gpu_charge_recorded

if $check_billing_hold; then
    step 'Prepaid arrears and DevPod billing hold'
    warning_recorded() {
        heph --json billing | jq -e '.balance_micros < 0 and .warning_since != null' >/dev/null
    }
    on_hold() {
        heph --json dev ls | jq -e --arg name "$vpod" 'any(.[]?; .name == $name and .stop_reason == "billing_hold")' >/dev/null
    }
    wait_for 'prepaid arrears warning' warning_recorded
    wait_for 'DevPod billing_hold' on_hold
    heph --json billing | jq -e '.billing_state == "suspended"' >/dev/null
    if heph dev exec "$vpod" -- true >"$tmp/billing-hold" 2>&1; then die 'billing hold allowed exec'; fi
    grep -q '^BILLING_HOLD:' "$tmp/billing-hold" || die "unexpected billing hold response: $(cat "$tmp/billing-hold")"
fi

step 'Verify job event and SSE delivery'
event_cursor=0
job_event_recorded() {
    heph events --json --after "$event_cursor" >"$tmp/events" || return 1
    if event_id=$(jq -er --arg name "$job" 'first(.[]? | select(.resource_name == $name and .kind == "job.succeeded") | .id)' "$tmp/events"); then
        return 0
    fi
    event_cursor=$(jq -r --argjson cursor "$event_cursor" '([.[]?.id] + [$cursor]) | max' "$tmp/events")
    return 1
}
wait_for 'NCCL job.succeeded platform event' job_event_recorded
bearer_header
sse_result=0
curl -q --fail --silent --no-buffer --max-time 8 --header "@$tmp/auth-header" \
    --header 'Accept: text/event-stream' --header "Last-Event-ID: $((event_id - 1))" \
    "$server/api/v1/events/stream" >"$tmp/events.sse" || sse_result=$?
[[ $sse_result == 0 || $sse_result == 28 ]] || die "event stream request failed (curl $sse_result)"
sed -n 's/^data: *//p' "$tmp/events.sse" | jq -se --argjson id "$event_id" 'any(.[]; .id == $id and .kind == "job.succeeded")' >/dev/null

step 'CPU and GPU acceptance passed'
