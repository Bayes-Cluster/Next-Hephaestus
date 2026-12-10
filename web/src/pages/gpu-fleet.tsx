import { Fragment } from "react"
import { Status, numeric } from "@/components/dashboard"
import { Badge } from "@/components/ui/badge"
import { Card } from "@/components/ui/card"
import { Progress } from "@/components/ui/progress"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { formatCPU, formatMemory, number, quantity } from "@/lib/format"
import type { ClusterInfo, ClusterNode, HamiGPU } from "@/lib/types"
import { cn } from "@/lib/utils"

const GiB = 2 ** 30

export type DeviceState = "free" | "allocated" | "unknown"

export interface FleetDevice {
  gpu: HamiGPU
  /** Share of card memory reserved by vGPU slices (0..1). Undefined when no metric measures it. */
  reserved?: number
  state: DeviceState
}

export interface FleetNode {
  /** Absent when HAMi reports a device on a node the cluster list does not know. */
  node?: ClusterNode
  name: string
  /** Set when every device reports the same model. */
  model?: string
  devices: FleetDevice[]
  /** GPUs the node advertises without a HAMi device. */
  unreported: number
  /** Devices per model, in order of first device. A device without a model on record is not counted. */
  models: [model: string, count: number][]
  free: number
  unknown: number
  total: number
  /** Card memory sums in bytes; defined only when every device reports its card memory. */
  memory?: { reserved: number; total: number }
  /** Mean core utilization over the devices that report it (0..1). */
  utilization?: number
}

export interface Fleet {
  nodes: FleetNode[]
  telemetry: "off" | "down" | "live"
  total: number
  free: number
  allocated: number
  unknown: number
  /** Card memory left on devices whose allocation is known. */
  freeBytes?: number
}

const memoryOf = (gpu: HamiGPU) => gpu.memory_total_bytes ?? 0

function deviceOf(gpu: HamiGPU): FleetDevice {
  const total = gpu.memory_total_bytes ?? 0
  const allocated = gpu.memory_allocated_bytes ?? 0
  const cores = gpu.core_allocated_ratio ?? 0
  // Memory, cores or containers: any of them holds the device, whatever else is reported.
  const held = allocated > 0 || cores > 0 || (gpu.shared_containers ?? 0) > 0
  // Zeroes are also what an unscraped metric looks like, so a free device needs its card memory on record.
  if (total > 0) {
    const reserved = Math.min(1, Math.max(0, allocated / total))
    return { gpu, reserved, state: held ? "allocated" : "free" }
  }
  if (held) return { gpu, reserved: cores > 0 ? Math.min(1, cores) : undefined, state: "allocated" }
  return { gpu, state: "unknown" }
}

function fleetNode(node: ClusterNode | undefined, name: string, gpus: HamiGPU[]): FleetNode {
  const devices = gpus.map(deviceOf)
  const models = new Map<string, number>()
  for (const { gpu } of devices) if (gpu.model) models.set(gpu.model, (models.get(gpu.model) ?? 0) + 1)
  const advertised = node ? quantity(node.gpu_allocatable ?? "") : 0
  const unreported = Math.max(0, (Number.isFinite(advertised) ? advertised : 0) - devices.length)
  const sized = devices.length > 0 && devices.every(({ gpu }) => memoryOf(gpu) > 0)
  const utilization = devices.flatMap(({ gpu }) => gpu.core_utilization_ratio == null ? [] : [gpu.core_utilization_ratio])
  return {
    node, name, devices, models: [...models], unreported,
    free: devices.filter((device) => device.state === "free").length,
    unknown: devices.filter((device) => device.state === "unknown").length + unreported,
    total: devices.length + unreported,
    memory: sized ? {
      reserved: devices.reduce((sum, device) => sum + (device.gpu.memory_allocated_bytes ?? 0), 0),
      total: devices.reduce((sum, { gpu }) => sum + memoryOf(gpu), 0),
    } : undefined,
    utilization: utilization.length ? utilization.reduce((sum, value) => sum + value, 0) / utilization.length : undefined,
  }
}

export function gpuFleet(info: ClusterInfo): Fleet {
  const gpus = info.hami?.gpus ?? []
  const reported = new Map<string, HamiGPU[]>()
  for (const gpu of gpus) {
    const name = gpu.node || "Unknown node"
    reported.set(name, [...(reported.get(name) ?? []), gpu])
  }
  const listed = info.nodes ?? []
  const nodes = listed.map((node) => fleetNode(node, node.name, reported.get(node.name) ?? []))
  for (const [name, devices] of reported) {
    if (!listed.some((node) => node.name === name)) nodes.push(fleetNode(undefined, name, devices))
  }
  const sized = gpus.filter((gpu) => memoryOf(gpu) > 0)
  const sum = (read: (entry: FleetNode) => number) => nodes.reduce((total, entry) => total + read(entry), 0)
  return {
    nodes,
    telemetry: !info.hami?.enabled ? "off" : gpus.length ? "live" : "down",
    total: sum((entry) => entry.total),
    free: sum((entry) => entry.free),
    unknown: sum((entry) => entry.unknown),
    allocated: sum((entry) => entry.devices.filter((device) => device.state === "allocated").length),
    freeBytes: sized.length ? sized.reduce((bytes, gpu) => bytes + memoryOf(gpu) - Math.min(memoryOf(gpu), Math.max(0, gpu.memory_allocated_bytes ?? 0)), 0) : undefined,
  }
}

export function gpuMetric(fleet: Fleet) {
  const breakdown = [
    fleet.allocated > 0 && `${fleet.allocated} allocated`,
    fleet.unknown > 0 && `${fleet.unknown} unknown`,
    fleet.freeBytes != null && `${inGib(fleet.freeBytes)} GiB free`,
  ].filter(Boolean).join(" · ")
  return {
    label: "Free GPUs",
    value: `${fleet.total > 0 && fleet.unknown === fleet.total ? "—" : fleet.free} / ${number(fleet.total)}`,
    subtitle: fleet.telemetry === "off" ? "HAMi metrics not configured" : fleet.telemetry === "down" ? "HAMi telemetry unavailable" : breakdown,
  }
}

const inGib = (bytes: number) => number(bytes / GiB)

function describe(device: FleetDevice) {
  const { gpu, state, reserved } = device
  if (state === "unknown") return ["Allocation unavailable"]
  const total = memoryOf(gpu)
  const { memory_allocated_bytes: allocated = 0, shared_containers: containers = 0, core_allocated_ratio: cores = 0, memory_used_bytes: used = 0 } = gpu
  // Without card memory the share is unknown: report the reserved amount, or just that the device is reserved.
  const share = reserved != null ? `${Math.round(reserved * 100)}%` : allocated > 0 ? `${inGib(allocated)} GiB` : undefined
  return [
    [share ? `${share} reserved` : "Reserved", total > 0 && `${inGib(allocated)} / ${inGib(total)} GiB`].filter(Boolean).join(" · "),
    containers > 0 || cores > 0
      ? [containers > 0 && `${containers} containers`, cores > 0 && `${Math.round(cores * 100)}% cores`].filter(Boolean).join(" · ") : "",
    gpu.core_utilization_ratio == null ? "" : `${Math.round(gpu.core_utilization_ratio * 100)}% utilization${
      total > 0 ? ` · ${inGib(used)} / ${inGib(total)} GiB used` : used > 0 ? ` · ${inGib(used)} GiB used` : ""}`,
  ].filter(Boolean)
}

function Slot({ state, utilization, index }: { state: DeviceState | "unreported"; utilization?: number; index: number }) {
  const percent = utilization == null || !Number.isFinite(utilization) ? undefined : Math.max(0, Math.min(100, utilization * 100))
  return <span aria-hidden="true" className={cn("grid w-full gap-1 rounded-md border bg-muted/50 px-1 py-1.5 text-center font-mono text-[10px] leading-none",
    (state === "unknown" || state === "unreported") && "border-dashed")}>
    <span className="text-muted-foreground">G{index}</span>
    {percent == null ? <span className="h-1.5" /> : <Progress value={percent}
      tone={percent > 95 ? "critical" : percent >= 80 ? "warning" : "default"} className="h-1.5" />}
    <span>{percent == null ? "?" : `${number(percent)}%`}</span>
  </span>
}

function GpuCell({ device, index, mixed }: { device: FleetDevice; index: number; mixed: boolean }) {
  const details = describe(device)
  // Only a node whose devices do not all share one model needs each device to name its own.
  const lines = mixed && device.gpu.model ? [device.gpu.model, ...details] : details
  return <Tooltip>
    <TooltipTrigger asChild>
      <span role="img" tabIndex={0} aria-label={`GPU ${index} ${device.gpu.device_uuid}: ${lines.join(", ")}`}
        className="grid cursor-default rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring">
        <Slot state={device.state} utilization={device.gpu.core_utilization_ratio} index={index} />
      </span>
    </TooltipTrigger>
    <TooltipContent className="max-w-[min(20rem,calc(100vw-2rem))] space-y-1 [overflow-wrap:anywhere]">
      <div className="font-medium">{device.gpu.device_uuid}</div>
      {lines.map((line) => <div key={line}>{line}</div>)}
    </TooltipContent>
  </Tooltip>
}

function NodeCard({ entry }: { entry: FleetNode }) {
  const { node, devices, models, total } = entry
  const taints = node?.taints?.map((taint) => typeof taint === "string" ? taint : `${taint.key}${taint.value ? `=${taint.value}` : ""}${taint.effect ? `:${taint.effect}` : ""}`) ?? []
  const resources = [node?.roles?.join(", "), node?.cpu_allocatable && formatCPU(node.cpu_allocatable),
    node?.memory_allocatable && `${formatMemory(node.memory_allocatable)} RAM`].filter(Boolean).join(" · ")
  // GPUs without a model on record are counted in the totals but never given one.
  const inventory = models.length
    ? models.map(([model, count], index) => <Fragment key={model}>{index > 0 && " · "}<span className="inline-block max-w-full">{count} × {model}</span></Fragment>)
    : `${total} GPU${total === 1 ? "" : "s"}`
  const mixed = models.length !== 1 || models[0][1] !== devices.length
  const capacity = [
    entry.memory && `${inGib(entry.memory.reserved)} / ${inGib(entry.memory.total)} GiB reserved`,
    entry.utilization != null && `Util ${Math.round(entry.utilization * 100)}%`,
  ].filter(Boolean).join(" · ")
  return <Card className="gap-3 rounded-lg p-4">
    <div className="flex min-w-0 items-start justify-between gap-2">
      <div className="min-w-0">
        <p className="truncate font-mono font-medium" title={entry.name}>{entry.name}</p>
        {resources && <p className="mt-1 wrap-anywhere font-mono text-xs text-muted-foreground">{resources}</p>}
      </div>
      {node && <Status value={node.ready ? "Ready" : "Not ready"} />}
    </div>
    {total === 0 ? <p className="text-sm text-muted-foreground">CPU only</p> : <>
      <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 text-sm">
        <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{inventory}</span>
        <span className={numeric}>{devices.length
          ? `${entry.free} of ${total} free${entry.unknown > 0 ? ` · ${entry.unknown} unknown` : ""}` : "Telemetry unavailable"}</span>
      </div>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(2.25rem,1fr))] gap-1.5">
        {devices.map((device, index) => <GpuCell key={device.gpu.device_uuid} device={device} index={index} mixed={mixed} />)}
        {Array.from({ length: entry.unreported }, (_, index) =>
          <Slot key={index} state="unreported" index={devices.length + index} />)}
      </div>
      {capacity && <p className="text-xs text-muted-foreground">{capacity}</p>}
    </>}
    {taints.length > 0 && <div className="flex flex-wrap items-center gap-1.5 text-xs">
      <span className="text-muted-foreground">Taints</span>
      {taints.map((taint) => <Badge key={taint} variant="outline" className="max-w-full whitespace-normal wrap-anywhere">{taint}</Badge>)}
    </div>}
  </Card>
}

export function GpuFleet({ fleet }: { fleet: Fleet }) {
  if (!fleet.nodes.length) return <Card className="items-center rounded-lg text-sm text-muted-foreground">No nodes</Card>
  return <TooltipProvider delayDuration={150}>
    <ul aria-label="Nodes" className="grid gap-4 items-start [grid-template-columns:repeat(auto-fill,minmax(min(420px,100%),1fr))]">
      {fleet.nodes.map((entry) => <li key={entry.name} className="min-w-0"><NodeCard entry={entry} /></li>)}
    </ul>
  </TooltipProvider>
}
