import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import type { ClusterInfo, ClusterNode, HamiGPU } from "./lib/types"
import { GpuFleet, gpuFleet, gpuMetric } from "./pages/gpu-fleet"

const GiB = 2 ** 30

function node(name: string, overrides: Partial<ClusterNode> = {}): ClusterNode {
  return {
    name, ready: true, roles: ["worker"], taints: [], cpu_allocatable: "31.5", memory_allocatable: "250Gi", gpu_allocatable: "0", ...overrides,
  }
}

// Mirrors the complete internal/k8s.ClusterGPU payload of GET /api/v1/admin/cluster.
function gpu(overrides: Partial<HamiGPU> = {}): HamiGPU {
  return {
    node: "gpu-01", device_uuid: "GPU-aaa1", model: "NVIDIA A100-SXM4-80GB", memory_allocated_bytes: 0,
    memory_used_bytes: 0, memory_total_bytes: 80 * GiB, core_allocated_ratio: 0, core_utilization_ratio: 0,
    shared_containers: 0, ...overrides,
  }
}

function cluster(nodes: ClusterNode[], gpus: HamiGPU[] | null = [], enabled = true): ClusterInfo {
  return { nodes, queues: [], hami: { enabled, gpus } }
}

function states(fleet: ReturnType<typeof gpuFleet>) {
  return fleet.nodes[0].devices.map(({ state, reserved }) => [state, reserved])
}

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
})

afterEach(cleanup)

test("gpuFleet derives each device's reserved share and state from HAMi memory", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "5" })], [
    gpu({ device_uuid: "half", memory_allocated_bytes: 40 * GiB }),
    gpu({ device_uuid: "full", memory_allocated_bytes: 80 * GiB }),
    gpu({ device_uuid: "over", memory_allocated_bytes: 96 * GiB }),
    gpu({ device_uuid: "idle" }),
    gpu({ device_uuid: "blind", memory_total_bytes: 0 }),
  ]))
  expect(states(fleet)).toEqual([
    ["allocated", 0.5], ["allocated", 1], ["allocated", 1], ["free", 0], ["unknown", undefined],
  ])
  expect(fleet.nodes[0]).toMatchObject({ name: "gpu-01", models: [["NVIDIA A100-SXM4-80GB", 5]], free: 1, unknown: 1, total: 5 })
  expect(fleet).toMatchObject({ telemetry: "live", total: 5, free: 1, allocated: 3, unknown: 1 })
})

test("allocated cores or shared containers mark a device allocated when card memory is unknown", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [
    gpu({ device_uuid: "cores", memory_total_bytes: 0, core_allocated_ratio: 0.25 }),
    gpu({ device_uuid: "shared", memory_total_bytes: 0, shared_containers: 2 }),
  ]))
  expect(states(fleet)).toEqual([["allocated", 0.25], ["allocated", undefined]])
})

test("allocated cores or shared containers keep a device from counting as free when card memory is reported", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "3" })], [
    gpu({ device_uuid: "GPU-cores", core_allocated_ratio: 0.25 }),
    gpu({ device_uuid: "GPU-shared", shared_containers: 2 }),
    gpu({ device_uuid: "GPU-idle" }),
  ]))
  expect(states(fleet)).toEqual([["allocated", 0], ["allocated", 0], ["free", 0]])
  expect(fleet).toMatchObject({ free: 1, allocated: 2, unknown: 0 })
  // Their card memory is still unreserved.
  expect(gpuMetric(fleet)).toEqual({ label: "Free GPUs", value: "1 / 3", subtitle: "2 allocated · 240 GiB free" })
  expect(fleet.nodes[0].memory).toEqual({ reserved: 0, total: 240 * GiB })
  render(<GpuFleet fleet={fleet} />)
  expect(screen.getByRole("img", { name: /^GPU 0 GPU-cores: 0% reserved · 0 \/ 80 GiB, 25% cores, / })).toBeInTheDocument()
  expect(screen.getByRole("img", { name: /^GPU 1 GPU-shared: 0% reserved · 0 \/ 80 GiB, 2 containers, / })).toBeInTheDocument()
  expect(screen.getByText("1 of 3 free")).toBeVisible()
})

test("GPUs the node reports without a HAMi device count as unreported", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "8" })], [
    gpu({ device_uuid: "a" }), gpu({ device_uuid: "b", memory_allocated_bytes: 80 * GiB }), gpu({ device_uuid: "c" }),
  ]))
  expect(fleet.nodes[0]).toMatchObject({ free: 2, unknown: 5, total: 8 })
})

test("HAMi devices stay visible when the node reports no allocatable GPUs", () => {
  const fleet = gpuFleet(cluster([node("gpu-01"), node("gpu-02", { gpu_allocatable: "n/a" })], [gpu({ device_uuid: "a" }), gpu({ device_uuid: "b" })]))
  expect(fleet.nodes.map(({ free, unknown, total }) => ({ free, unknown, total }))).toEqual([
    { free: 2, unknown: 0, total: 2 }, { free: 0, unknown: 0, total: 0 },
  ])
})

test("devices join their node and unlisted nodes keep their devices", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "1" }), node("gpu-02")], [
    gpu({ device_uuid: "on-2", node: "gpu-02" }), gpu({ device_uuid: "gone", node: "gpu-09" }), gpu({ device_uuid: "adrift", node: undefined }),
  ]))
  expect(fleet.nodes.map(({ name, total }) => [name, total])).toEqual([["gpu-01", 1], ["gpu-02", 1], ["gpu-09", 1], ["Unknown node", 1]])
})

test("node memory totals only cover devices that report their card memory", () => {
  const a = gpu({ device_uuid: "a", memory_allocated_bytes: 40 * GiB })
  const known = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [a, gpu({ device_uuid: "b", memory_allocated_bytes: 60 * GiB })]))
  expect(known.nodes[0].memory).toEqual({ reserved: 100 * GiB, total: 160 * GiB })
  expect(known.freeBytes).toBe(60 * GiB)
  const partial = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [a, gpu({ device_uuid: "b", memory_total_bytes: 0, memory_allocated_bytes: 20 * GiB })]))
  expect(partial.nodes[0].memory).toBeUndefined()
  expect(partial.freeBytes).toBe(40 * GiB)
})

test("node utilization averages the devices that report it", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [
    gpu({ device_uuid: "a", core_utilization_ratio: 0.2 }), gpu({ device_uuid: "b", core_utilization_ratio: 0.8 }),
  ]))
  expect(fleet.nodes[0].utilization).toBe(0.5)
  const silent = gpuFleet(cluster([node("gpu-01")], [gpu({ device_uuid: "a", core_utilization_ratio: undefined })]))
  expect(silent.nodes[0].utilization).toBeUndefined()
})

test("GPU KPI reports free of total with the allocated and free-memory breakdown", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "4" })], [
    gpu({ device_uuid: "a" }), gpu({ device_uuid: "b" }),
    gpu({ device_uuid: "c", memory_allocated_bytes: 40 * GiB }), gpu({ device_uuid: "d", memory_allocated_bytes: 80 * GiB }),
  ]))
  expect(gpuMetric(fleet)).toEqual({ label: "Free GPUs", value: "2 / 4", subtitle: "2 allocated · 200 GiB free" })
})

test("GPU KPI reports zero free memory on a fully reserved fleet", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [
    gpu({ device_uuid: "a", memory_allocated_bytes: 80 * GiB }), gpu({ device_uuid: "b", memory_allocated_bytes: 96 * GiB }),
  ]))
  expect(gpuMetric(fleet)).toEqual({ label: "Free GPUs", value: "0 / 2", subtitle: "2 allocated · 0 GiB free" })
})

test("GPU KPI counts GPUs without telemetry as unknown instead of free", () => {
  const fleet = gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "4" }), node("gpu-02", { gpu_allocatable: "2" })], [
    gpu({ device_uuid: "a" }), gpu({ device_uuid: "b", memory_total_bytes: 0 }),
    gpu({ device_uuid: "c", node: "gpu-02", memory_allocated_bytes: 80 * GiB }),
  ]))
  expect(gpuMetric(fleet)).toEqual({ label: "Free GPUs", value: "1 / 6", subtitle: "1 allocated · 4 unknown · 80 GiB free" })
})

test("GPU KPI explains missing telemetry", () => {
  const nodes = [node("gpu-01", { gpu_allocatable: "4" })]
  expect(gpuMetric(gpuFleet(cluster(nodes, [], false)))).toEqual({ label: "Free GPUs", value: "— / 4", subtitle: "HAMi metrics not configured" })
  expect(gpuMetric(gpuFleet(cluster(nodes, null)))).toEqual({ label: "Free GPUs", value: "— / 4", subtitle: "HAMi telemetry unavailable" })
  expect(gpuMetric(gpuFleet(cluster(nodes, [gpu({ device_uuid: "a", memory_total_bytes: 0 })])))).toEqual({ label: "Free GPUs", value: "— / 4", subtitle: "4 unknown" })
  expect(gpuMetric(gpuFleet(cluster([node("cpu-01")], [], false)))).toEqual({ label: "Free GPUs", value: "0 / 0", subtitle: "HAMi metrics not configured" })
})

test("a cluster without nodes says so instead of rendering an empty grid", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([], null, false))} />)
  expect(screen.getByText("No nodes")).toBeVisible()
  expect(screen.queryByRole("list", { name: "Nodes" })).toBeNull()
})

test("node cards show health, GPU model, free count and one cell per GPU", () => {
  render(<GpuFleet fleet={gpuFleet(cluster(
    [node("gpu-01", { gpu_allocatable: "1" }), node("gpu-02", { gpu_allocatable: "2", ready: false, taints: [{ key: "dedicated", value: "ml", effect: "NoSchedule" }] })],
    [
      gpu({ device_uuid: "GPU-1111", memory_allocated_bytes: 40 * GiB, shared_containers: 2, core_allocated_ratio: 0.5, core_utilization_ratio: 0.62, memory_used_bytes: 49 * GiB }),
      gpu({ device_uuid: "GPU-2222", node: "gpu-02", memory_allocated_bytes: 80 * GiB }),
      gpu({ device_uuid: "GPU-3333", node: "gpu-02" }),
    ],
  ))} />)
  const [first, second] = screen.getAllByRole("listitem")
  expect(within(first).getByText("gpu-01")).toBeVisible()
  expect(within(first).getByText("Ready")).toBeVisible()
  expect(within(first).getByText("1 × NVIDIA A100-SXM4-80GB")).toBeVisible()
  expect(within(first).getByText("0 of 1 free")).toBeVisible()
  expect(within(first).getByText("40 / 80 GiB reserved · Util 62%")).toBeVisible()
  expect(within(first).getAllByRole("img")).toHaveLength(1)
  expect(within(second).getByText("Not ready")).toBeVisible()
  expect(within(second).getByText("2 × NVIDIA A100-SXM4-80GB")).toBeVisible()
  expect(within(second).getByText("1 of 2 free")).toBeVisible()
  expect(within(second).getByText("80 / 160 GiB reserved · Util 0%")).toBeVisible()
  expect(within(second).getByText("dedicated=ml:NoSchedule")).toBeVisible()
  expect(within(second).getAllByRole("img")).toHaveLength(2)
})

test("node cards count each GPU model instead of adopting the first device's", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "3" })], [
    gpu({ device_uuid: "GPU-1111", model: "NVIDIA L40S-48GB", memory_total_bytes: 48 * GiB }),
    gpu({ device_uuid: "GPU-2222", memory_allocated_bytes: 80 * GiB }),
    gpu({ device_uuid: "GPU-3333" }),
  ]))} />)
  const card = screen.getByRole("listitem")
  const groups = within(card).getAllByText(/^\d+ × /)
  expect(groups.map((group) => group.textContent)).toEqual(["1 × NVIDIA L40S-48GB", "2 × NVIDIA A100-SXM4-80GB"])
  for (const group of groups) expect(group).toHaveClass("inline-block", "max-w-full")
  expect(within(card).getByText("2 of 3 free")).toBeVisible()
  expect(within(card).getByText("80 / 208 GiB reserved · Util 0%")).toBeVisible()
  // Only here, where the node holds several models, does a device name its own.
  expect(within(card).getByRole("img", { name: /^GPU 0 GPU-1111: NVIDIA L40S-48GB, / })).toBeInTheDocument()
  expect(within(card).getByRole("img", { name: /^GPU 1 GPU-2222: NVIDIA A100-SXM4-80GB, / })).toBeInTheDocument()
})

test("GPUs without a model on record are counted without being given one", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "5" }), node("gpu-02", { gpu_allocatable: "1" })], [
    gpu({ device_uuid: "GPU-1111", model: "NVIDIA L40S-48GB" }), gpu({ device_uuid: "GPU-2222" }),
    gpu({ device_uuid: "GPU-3333", model: undefined }), gpu({ device_uuid: "GPU-4444", node: "gpu-02", model: undefined }),
  ]))} />)
  const [mixed, unnamed] = screen.getAllByRole("listitem")
  // One of three devices and two unreported GPUs carry no model: none is named for them.
  expect(within(mixed).getAllByText(/^\d+ × /).map((group) => group.textContent)).toEqual(["1 × NVIDIA L40S-48GB", "1 × NVIDIA A100-SXM4-80GB"])
  expect(within(mixed).getByText("3 of 5 free · 2 unknown")).toBeVisible()
  expect(within(mixed).getByRole("img", { name: /^GPU 0 GPU-1111: NVIDIA L40S-48GB, / })).toBeInTheDocument()
  expect(within(mixed).getByRole("img", { name: "GPU 2 GPU-3333: 0% reserved · 0 / 80 GiB, 0% utilization · 0 / 80 GiB used" })).toBeInTheDocument()
  expect(within(unnamed).getByText("1 GPU")).toBeVisible()
})

test("a node whose devices all share one model does not repeat it per device", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "4" })], [
    gpu({ device_uuid: "GPU-1111" }), gpu({ device_uuid: "GPU-2222", memory_allocated_bytes: 80 * GiB }),
  ]))} />)
  const card = screen.getByRole("listitem")
  expect(within(card).getByText("2 × NVIDIA A100-SXM4-80GB")).toBeVisible()
  expect(within(card).getByRole("img", { name: /^GPU 0 GPU-1111: 0% reserved/ })).toBeInTheDocument()
  expect(within(card).queryByRole("img", { name: /NVIDIA A100/ })).toBeNull()
})

test("CPU-only nodes show their role without GPU cells", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("cpu-01", { roles: ["control-plane", "worker"] })]))} />)
  const card = screen.getByRole("listitem")
  expect(within(card).getByText("CPU only")).toBeVisible()
  expect(within(card).queryByRole("img")).toBeNull()
  expect(within(card).getByText(/control-plane, worker/)).toBeVisible()
})

test("node cards format allocatable capacity and show individual taint badges", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("cpu-01", {
    cpu_allocatable: "63500m",
    memory_allocatable: "262144000Ki",
    taints: ["dedicated=gpu:NoSchedule", { key: "maintenance", effect: "NoExecute" }],
  })]))} />)
  expect(screen.getByText(/63.5 cores · 250 GiB RAM/)).toBeVisible()
  expect(screen.getByText("dedicated=gpu:NoSchedule")).toHaveAttribute("data-slot", "badge")
  expect(screen.getByText("maintenance:NoExecute")).toHaveAttribute("data-slot", "badge")
})

test("GPUs without telemetry render as placeholders instead of free cells", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "4" }), node("gpu-02", { gpu_allocatable: "4" })], [gpu({ device_uuid: "a", node: "gpu-02" })]))} />)
  const [silent, partial] = screen.getAllByRole("listitem")
  expect(within(silent).getByText("4 GPUs")).toBeVisible()
  expect(within(silent).getByText("Telemetry unavailable")).toBeVisible()
  expect(within(silent).queryByRole("img")).toBeNull()
  expect(within(silent).getAllByText("?")).toHaveLength(4)
  expect(within(silent).queryByText(/GiB reserved|Util/)).toBeNull()
  expect(within(partial).getByText("1 of 4 free · 3 unknown")).toBeVisible()
  expect(within(partial).getAllByRole("img")).toHaveLength(1)
  expect(within(partial).getAllByText("?")).toHaveLength(3)
})

test("GPU cells describe their allocation and utilization to assistive technology", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [
    gpu({ device_uuid: "GPU-1111", memory_allocated_bytes: 40 * GiB, shared_containers: 2, core_allocated_ratio: 0.5, core_utilization_ratio: 0.62, memory_used_bytes: 49 * GiB }),
    gpu({ device_uuid: "GPU-2222", memory_total_bytes: 0 }),
  ]))} />)
  expect(screen.getByRole("img", { name: /^GPU 0 GPU-1111: 50% reserved.*40 \/ 80 GiB, 2 containers.*50% cores, 62% utilization.*49 \/ 80 GiB used$/ })).toBeInTheDocument()
  expect(screen.getByRole("img", { name: "GPU 1 GPU-2222: Allocation unavailable" })).toBeInTheDocument()
})

test("allocated devices without a measurable share are not described as 0% reserved", () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "2" })], [
    gpu({ device_uuid: "GPU-1111", memory_total_bytes: 0, memory_allocated_bytes: 20 * GiB }),
    gpu({ device_uuid: "GPU-2222", memory_total_bytes: 0, shared_containers: 2 }),
  ]))} />)
  expect(screen.getByRole("img", { name: /^GPU 0 GPU-1111: 20 GiB reserved, / })).toBeInTheDocument()
  expect(screen.getByRole("img", { name: /^GPU 1 GPU-2222: Reserved, 2 containers/ })).toBeInTheDocument()
})

test("focusing a GPU cell reveals its allocation and utilization details", async () => {
  render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "1" })], [
    gpu({ memory_allocated_bytes: 40 * GiB, shared_containers: 2, core_utilization_ratio: 0.62, memory_used_bytes: 49 * GiB }),
  ]))} />)
  const cell = screen.getByRole("img", { name: /GPU-aaa1/ })
  expect(screen.queryByRole("tooltip")).toBeNull()
  fireEvent.focus(cell)
  expect(await screen.findByRole("tooltip")).toHaveTextContent(/50% reserved.*40 \/ 80 GiB.*2 containers.*62% utilization.*49 \/ 80 GiB used/)
})

test.each([[0.79, "default"], [0.8, "warning"], [0.95, "warning"], [0.951, "critical"]])(
  "GPU utilization %s uses the %s tracker color",
  (ratio, tone) => {
    render(<GpuFleet fleet={gpuFleet(cluster([node("gpu-01", { gpu_allocatable: "1" })], [
      gpu({ memory_allocated_bytes: 8 * GiB, core_utilization_ratio: ratio }),
    ]))} />)
    expect(screen.getByRole("img").querySelector("[data-slot=progress-indicator]")).toHaveAttribute("data-tone", tone)
  },
)
