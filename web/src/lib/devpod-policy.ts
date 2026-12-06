import { duration } from "./format"
import type { DevPodInfo } from "./types"

export interface DevPodPolicy {
  onIdle: string
  idleTimeout: string
  maxRuntime: string
}

export const defaultPolicy: DevPodPolicy = { onIdle: "stop", idleTimeout: "", maxRuntime: "" }

export function policyOf(pod: DevPodInfo): DevPodPolicy {
  const onIdle = pod.on_idle || "stop"
  return {
    onIdle,
    idleTimeout: onIdle !== "off" && pod.idle_timeout_minutes > 0 ? String(pod.idle_timeout_minutes) : "",
    maxRuntime: pod.max_runtime_minutes < 0 ? "off" : pod.max_runtime_minutes > 0 ? String(pod.max_runtime_minutes) : "",
  }
}

export function minutes(input: string, label: string) {
  if (input.trim() === "") return undefined
  const value = Number(input)
  if (!Number.isInteger(value) || value < 1) throw new Error(`${label} must be a whole number of minutes.`)
  return value
}

// runtimeLimitValue turns the three-state runtime policy into the API value: undefined follows
// the platform default, -1 turns the limit off.
export function runtimeLimitValue(value: string, label: string) {
  if (value === "off") return -1
  return minutes(value, label)
}

export function describePolicy(pod: DevPodInfo) {
  if (pod.on_idle === "off") return "Off"
  const action = pod.on_idle === "delete" ? "Delete" : "Stop"
  return pod.idle_timeout_minutes > 0 ? `${action} after ${pod.idle_timeout_minutes} min` : action
}

// List rows carry only the lifecycle fields.
type Lifecycle = Partial<Pick<DevPodInfo, "status" | "stop_reason" | "on_idle" | "idle_timeout_minutes" |
  "last_active_at" | "max_runtime_minutes" | "started_at">>

// Idle detection only runs against a running Pod.
export function idleCountdown(pod: Lifecycle, now: number) {
  if (pod.stop_reason || pod.status !== "Running" || pod.on_idle === "off") return "—"
  const timeout = pod.idle_timeout_minutes ?? 0
  if (timeout <= 0) return "—"
  return duration(Date.parse(pod.last_active_at ?? "") + timeout * 60_000 - now)
}

// The runtime clock starts at every start and keeps running while the Pod is up.
export function runtimeCountdown(pod: Lifecycle, now: number) {
  const limit = pod.max_runtime_minutes ?? 0
  if (pod.stop_reason || limit <= 0) return "—"
  return duration(Date.parse(pod.started_at ?? "") + limit * 60_000 - now)
}
