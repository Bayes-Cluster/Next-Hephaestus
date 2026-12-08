export type Role = "admin" | "member"
export type AccountStatus = "active" | "pending_approval" | "suspended"
export type BillingState = "normal" | "warning" | "suspended"
export type BillingMode = "showback" | "prepaid"
export type AuthSource = "local" | "external_sso"

export type AvatarSource = "gravatar" | "notionists"
export interface AvatarState {
  gravatar_url?: string
  avatar_seed?: string
  avatar_source?: AvatarSource | ""
  avatar_gitea_synced?: boolean
  avatar_url?: string
}
export interface AvatarAccount extends AvatarState {
  id?: string
  username: string
  email?: string
}

export interface MeResponse extends AvatarAccount {
  groups: string[] | null
  namespace: string
  role?: Role
  status?: AccountStatus
  auth_source?: AuthSource
  billing_mode?: BillingMode
  gitea_auth_sources_url?: string
}

export interface GroupMembership {
  id: string
  display_name: string
  role: Role
  default: boolean
  status: string
}
export interface GroupMember {
  tenant_id: string
  username: string
  role: Role
}
export interface GroupMemberCandidate {
  id: string
  username: string
}
export interface Group {
  id: string
  display_name: string
  description: string
  status: string
  cluster_queue: string
  cohort: string
  allowed_datasets: string[] | null
  datasets_overridden: boolean
  billing_state: BillingState
  balance_micros: number
  members: GroupMember[] | null
}

export type ResourceGroups = Record<string, Record<string, string>>
export interface QueueInfo {
  name: string
  cohort?: string
  pending_workloads: number
  reserving_workloads?: number
  admitted_workloads: number
  nominal_quota?: ResourceGroups
  usage?: ResourceGroups
  reservation?: ResourceGroups
}
export interface Quota { local_queue: QueueInfo; cluster_queue: QueueInfo }

export interface FlavorInfo {
  estimated_hourly_rate_micros?: number
  rate_currency?: string
  card_memory_mib?: number
  name: string
  hourly_rate_micros?: number
  description?: string
  cpu: string
  memory: string
  gpu?: number
  gpu_mem_mib?: number
  gpu_cores?: number
  supported_kinds: string[]
  isolation_profile?: string
}
export interface ImageInfo { name: string; image: string; description: string; default_ports?: number[] }
export interface DatasetInfo { name: string; description?: string; mount_path: string }
export interface AdmissionInfo {
  admitted: boolean
  cluster_queue?: string
  reason?: string
  message?: string
}
export interface CloneConfig {
  image: string
  command?: string[]
  bindings?: { type: string; source: string; mount_path: string; mode?: string }[]
  datasets?: string[]
  replicas?: number
  active_deadline_seconds?: number
  backoff_limit?: number
  mounts?: { type: string; name: string; mount_path: string; read_only?: boolean }[]
}

export interface JobInfo {
  clone_config?: CloneConfig
  cursor?: string
  group?: string
  historical?: boolean
  exit_code?: number
  started_at?: string
  finished_at?: string
  reason?: string
  name: string
  uid: string
  kind: string
  flavor?: string
  queue?: string
  status: string
  created_at?: string
  pods: { uid?: string; name: string; phase: string; replica?: string; reason?: string; exit_code?: number; log_path?: string }[] | null
  admission?: AdmissionInfo
}
export const workloadTypes: Record<string, string> = { job: "Job", devpod: "DevPod", workflow: "Workflow" }
/** The durable record of one workload UID, as `GET /api/v1/job-history/{uid}` returns it. */
export interface JobRecord {
  clone_config?: CloneConfig
  uid: string
  group: string
  name: string
  kind: string
  flavor?: string
  status: string
  terminal: boolean
  reason?: string
  exitCode?: number
  runDirectory?: string
  createdAt: string
  startedAt?: string
  finishedAt?: string
}
export interface WorkloadMetrics {
  name: string
  pods: {
    pod: string
    status: "available" | "unavailable" | "disabled"
    sample?: {
      source: string
      sampled_at: string
      cpu_millicores: number
      memory_bytes: number
      gpu_utilization_percent?: number
    }
  }[]
}
export interface DevPodInfo {
  clone_config?: CloneConfig
  group?: string
  name: string
  uid: string
  flavor: string
  image: string
  queue: string
  status: string
  stop_reason?: "" | "idle" | "manual" | "billing_hold" | "max_runtime"
  pod_name: string
  ports: number[] | null
  created_at: string
  last_active_at: string
  started_at: string
  idle_timeout_minutes: number
  on_idle?: string
  max_runtime_minutes: number
  admission?: AdmissionInfo
}
export interface WorkflowNode {
  id: string
  name: string
  display_name: string
  type: string
  phase: string
  pod_name?: string
  message?: string
}
export interface WorkflowInfo {
  group?: string
  name: string
  status: string
  created_at: string
  finished_at?: string
  nodes: WorkflowNode[] | null
}
export interface BillingSummary {
  group_id: string
  display_name: string
  mode: BillingMode
  currency: string
  billing_state: BillingState
  balance_micros: number
  month_spend_micros: number
  total_spend_micros: number
  warning_since?: string
  breakdown: {
    flavor: string; kind: string; cpu_core_hours: number; memory_gib_hours: number
    gpu_hours: number; cost_micros: number
  }[] | null
}
export interface DailyBillingUsage {
  daily: {
    day: string
    cost_micros: number
    gpu_hours: number
  }[]
}
export interface LedgerEntry {
  id?: string | number
  tenant_id?: string
  username?: string
  entry_type: string
  amount_micros: number
  balance_after_micros?: number
  note?: string
  created_at: string
}
export interface Page<T> { entries: T[] | null; total: number }
export interface AdminTenantInfo extends AvatarAccount {
  id: string
  namespace?: string
  auth_source: AuthSource
  role: Role
  status: AccountStatus
  isolation_profile?: string
  public_approval_exempt: boolean
  max_storage?: string
  max_volumes?: number
}
export interface AdminTenants {
  tenants: AdminTenantInfo[] | null
  directory_enabled: boolean
  gitea_auth_sources_url?: string
}
export interface ClusterNode {
  name: string
  ready: boolean
  roles?: string[]
  taints?: (string | { key: string; value?: string; effect?: string })[]
  cpu_allocatable?: string
  memory_allocatable?: string
  gpu_allocatable?: string
}
export interface HamiGPU {
  node?: string
  device_uuid: string
  model?: string
  memory_allocated_bytes?: number
  memory_total_bytes?: number
  memory_used_bytes?: number
  core_allocated_ratio?: number
  core_utilization_ratio?: number
  shared_containers?: number
}
export interface ClusterInfo {
  nodes: ClusterNode[] | null
  queues: QueueInfo[] | null
  hami: { enabled: boolean; gpus: HamiGPU[] | null }
}
export interface GroupBilling {
  group_id: string
  display_name: string
  billing_state?: BillingState
  balance_micros?: number
  topup_micros?: number
  month_spend_micros?: number
  total_spend_micros?: number
}
export interface AdminBilling {
  mode: BillingMode
  currency: string
  total_spend_micros: number
  month_spend_micros: number
  total_balance_micros: number
  total_topup_micros?: number
  rate_card?: {
    cpu_core_hour_micros: number
    memory_gib_hour_micros: number
    gpu_hour_micros: number
    storage_gib_day_micros: number
    flavor_rates?: { flavor: string; hourly_rate_micros: number }[]
  } | null
  groups?: GroupBilling[] | null
}
export interface AuditEntry {
  id?: string | number
  actor: string
  action: string
  target: string
  detail_json?: unknown
  detail?: string
  created_at: string
}
export interface StorageClass {
  name: string
  access_modes: string[]
  allow_expansion: boolean
  default: boolean
  description?: string
}
export interface AdminOptions {
  cluster_queues: { name: string; cohort: string }[]
  default_cluster_queue: string
  isolation_profiles: string[]
}
