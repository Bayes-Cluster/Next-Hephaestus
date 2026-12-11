import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react"
import type { ReactNode } from "react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import { toast } from "sonner"
import { MemoryRouter, Route, Routes } from "react-router"
import { App } from "./app"
import { QueryState } from "./components/dashboard"
import { WorkloadLogs } from "./components/workload-logs"
import { useQuery } from "./lib/api"
import { useDashboardEvents } from "./lib/dashboard-events"
import { amountInput, formatCredits, parseAmount } from "./lib/format"
import { useGroupScope } from "./lib/groups"
import { Artifacts } from "./pages/artifacts"
import { clearDiscoveryBudgets } from "./pages/workload-details"
import { Workloads } from "./pages/workloads"
import type { GroupMembership, MeResponse } from "./lib/types"

// The drawers poll on real intervals; tests drive time instead of waiting seconds for the
// discovery budget, import transfers and convergence polls to run their course.
vi.mock("./lib/intervals", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./lib/intervals")>()),
  workloadPollMs: 20,
  convergencePollMs: 30,
}))

// Radix scrolls the focused option into view when a select opens.
Element.prototype.scrollIntoView ??= () => {}

// jsdom has no PointerEvent, so pointer-down events fall back to plain Events whose `button`
// is undefined — Radix then dismisses sheets immediately instead of deferring the dismissal
// to the click, which is what real pointers do and what the sheet tests below rely on.
class PointerEvent extends MouseEvent {}
if (!("PointerEvent" in window)) (window as { PointerEvent?: unknown }).PointerEvent = PointerEvent

const member = { username: "riley", namespace: "riley", groups: [], role: "member" }
const admin = { ...member, role: "admin" }
const tenants = [
  { id: "local", username: "riley", auth_source: "local", status: "active", role: "admin", public_approval_exempt: false },
  { id: "external", username: "lee", auth_source: "external_sso", status: "pending_approval", role: "member", public_approval_exempt: false },
  { id: "", username: "avery", auth_source: "external_sso", status: "pending_approval", role: "member", public_approval_exempt: false },
]
// The default fixture account belongs to one group, which the dashboard acts under.
const memberships = [{ id: "lab", display_name: "Lab", role: "member", default: true, status: "active" }]
const scoped = (path: string) => `${path}${path.includes("?") ? "&" : "?"}group=lab`
// The artifact listing is one server-paginated page of a Dataset or Model tab.
const artifactPage = (type: string, filter = "") => scoped(`/api/v1/artifacts?type=${type}&limit=50&offset=0${filter ? `&visibility=${filter}` : ""}`)
// What the server lets a form pick from.
const adminOptions = {
  cluster_queues: [{ name: "cpu-cq", cohort: "" }, { name: "research-cq", cohort: "pool" }, { name: "vision-cq", cohort: "vision-pool" }],
  default_cluster_queue: "default-cq",
  isolation_profiles: ["shared-vgpu", "exclusive-gpu", "mig"],
}
const storageClasses = [
  { name: "local-path", access_modes: ["ReadWriteOnce"], allow_expansion: true, default: true, description: "Node-local" },
  { name: "shared", access_modes: ["ReadWriteMany", "ReadOnlyMany"], allow_expansion: true, default: false, description: "Shared file storage" },
  { name: "fixed", access_modes: ["ReadWriteOnce"], allow_expansion: false, default: false, description: "Cannot grow" },
]
// Routes every mock answers unless a test overrides them.
const candidates: Record<string, unknown> = {
  "/api/v1/admin/options": adminOptions,
  "/api/v1/storage-classes": storageClasses,
  "/api/v1/billing/ledger": { entries: [], total: 0 },
}
// choose picks an option of a select. The option list opens from the keyboard.
async function choose(combobox: HTMLElement, name: string) {
  fireEvent.keyDown(combobox, { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name }))
}

async function versionAction(name: string) {
  const trigger = await screen.findByRole("button", { name: /^Version v\d+ actions$/ })
  trigger.focus()
  fireEvent.keyDown(trigger, { key: "Enter" })
  return screen.findByRole("menuitem", { name })
}

async function chooseDevPodAction(drawer: ReturnType<typeof within>, name: string) {
  fireEvent.keyDown(await drawer.findByRole("button", { name: "More DevPod actions" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name }))
}

async function chooseJobAction(name: string) {
  fireEvent.keyDown(await screen.findByRole("button", { name: "Job actions" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name }))
}

class SyntheticEventSource extends EventTarget {
  close = vi.fn()

  constructor(public url: string) {
    super()
    streams.push(this)
  }
}

const streams: SyntheticEventSource[] = []

function mockAPI(me: object | null, routes: Record<string, unknown> = {}) {
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    const url = new URL(path, location.origin)
    const scopedJobRead = init?.method !== "DELETE" && url.pathname.startsWith("/api/v1/jobs/") && url.searchParams.has("uid")
    if (scopedJobRead) url.searchParams.delete("uid")
    const route = routes[`${init?.method ?? "GET"} ${path}`] ?? routes[url.pathname + url.search] ?? candidates[url.pathname] ??
      (path.startsWith("/api/v1/jobs?history=true&") ? routes["/api/v1/jobs?history=true"] ?? routes["/api/v1/jobs"] : undefined)
    if (typeof route === "function") return route(init)
    if (init?.method && init.method !== "GET") return new Response(null, { status: 204 })
    if (path === "/api/v1/me" && !me) return new Response(null, { status: 401 })
    const name = path.split("?", 1)[0]
    const fallback = name === "/api/v1/usage" ? { active_jobs: 0, active_devpods: 0, active_workflows: 0 }
      : name === "/api/v1/groups" ? memberships : []
    const body = path === "/api/v1/me" ? me : route ?? fallback
    return body instanceof Response ? body : Response.json(body)
  })
  vi.stubGlobal("fetch", fetch)
  return fetch
}

// A toast delivers `message`.
async function expectToast(message: string) {
  const notice = await screen.findByText(message)
  expect(notice.closest("[data-sonner-toast]")).not.toBeNull()
}

// Picks from a Combobox field: open it, narrow the options by typing, then choose.
async function chooseCombobox(label: string, option: RegExp, search?: string) {
  fireEvent.click(await screen.findByRole("combobox", { name: label }))
  const options = await screen.findByRole("listbox", { name: `${label} options` })
  if (search) fireEvent.change(screen.getByRole("combobox", { name: `Search ${label.toLowerCase()}` }), { target: { value: search } })
  fireEvent.click(await within(options).findByRole("option", { name: option }))
}

beforeEach(() => {
  streams.length = 0
  // Each test is its own session: the discovery budgets of the last one are gone.
  clearDiscoveryBudgets()
  vi.stubGlobal("EventSource", SyntheticEventSource)
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
  const storage = new Map<string, string>()
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
  })
})

test.each(["ctrlKey", "metaKey"])("command palette navigates with %s and Enter", async (modifier) => {
  history.replaceState({}, "", "/overview")
  mockAPI(member)
  render(<App />)
  await screen.findByRole("heading", { name: "Overview" })
  fireEvent.keyDown(window, { key: "k", [modifier]: true })
  const dialog = await screen.findByRole("dialog", { name: "Command palette" })
  const search = within(dialog).getByRole("combobox")
  fireEvent.change(search, { target: { value: "Workloads" } })
  await waitFor(() => expect(within(dialog).getByRole("option", { name: "Workloads" })).toHaveAttribute("data-selected", "true"))
  fireEvent.keyDown(search, { key: "Enter" })
  await screen.findByRole("heading", { name: "Workloads" })
  expect(location.pathname).toMatch(/^\/workloads(?:\/|$)/)
})

test("command palette switches the linked workload group and drops the old detail", async () => {
  history.replaceState({}, "", "/workloads/jobs/training?group=lab&uid=old&after=cursor")
  mockAPI(member, {
    "/api/v1/groups": [...memberships, { id: "vision", display_name: "Vision team", role: "member", status: "active" }],
  })
  render(<App />)
  await screen.findByRole("button", { name: "Group Lab" })
  fireEvent.keyDown(window, { key: "k", ctrlKey: true })
  const dialog = await screen.findByRole("dialog", { name: "Command palette" })
  const search = within(dialog).getByRole("combobox")
  fireEvent.change(search, { target: { value: "Vision team" } })
  await waitFor(() => expect(within(dialog).getByRole("option", { name: "Vision team" })).toHaveAttribute("data-selected", "true"))
  fireEvent.keyDown(search, { key: "Enter" })
  await screen.findByRole("button", { name: "Group Vision team" })
  expect(location.pathname + location.search).toBe("/workloads/jobs?group=vision")
})

test("members cannot open platform settings", async () => {
  history.replaceState({}, "", "/admin/settings")
  const fetch = mockAPI(member)
  render(<App />)
  await screen.findByRole("heading", { name: "Overview" })
  expect(screen.queryByRole("link", { name: "Platform settings" })).toBeNull()
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/admin/settings")
})

test.each(["git.allowed_hosts", "git.credential_hosts"])("admins can edit and reset %s", async (key) => {
  const label = key === "git.allowed_hosts" ? "Allowed Git Hosts" : "Git Credential Hosts"
  history.replaceState({}, "", "/admin/settings")
  const base = "/api/v1/admin/settings"
  const initial = { key, default: ["default.example"], effective: ["default.example"], override: null }
  let setting = initial
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (String(input) === `${base}/${key}` && init?.method === "PATCH") {
      const { value } = JSON.parse(String(init.body))
      if (value.includes("invalid")) return Response.json({ error: { message: "Invalid host" } }, { status: 400 })
      setting = { ...initial, effective: value, override: value }
      return Response.json(setting)
    }
    if (String(input) === `${base}/${key}` && init?.method === "DELETE") {
      setting = initial
      return Response.json(setting)
    }
    return Response.json(String(input) === base ? [setting] : String(input) === "/api/v1/me" ? admin : [])
  })
  vi.stubGlobal("fetch", fetch)
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: `Edit ${label}` }))
  fireEvent.change(screen.getByLabelText("Hosts (one per line)"), { target: { value: "invalid" } })
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  expect(await screen.findByText("Invalid host")).toBeInTheDocument()
  fireEvent.change(screen.getByLabelText("Hosts (one per line)"), { target: { value: "one.example\ntwo.example" } })
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  expect(await screen.findByText("one.example, two.example")).toBeInTheDocument()
  expect(screen.getByText("Overridden")).toBeVisible()
  fireEvent.keyDown(screen.getByRole("button", { name: `Actions for ${label}` }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Reset" }))
  expect(screen.getByRole("dialog", { name: `Reset ${label}?` })).toBeVisible()
  expect(fetch.mock.calls.some(([, init]) => init?.method === "DELETE")).toBe(false)
  fireEvent.click(screen.getByRole("button", { name: "Reset to YAML default" }))
  await waitFor(() => {
    expect(screen.queryByText("one.example, two.example")).toBeNull()
    expect(screen.queryByRole("button", { name: `Actions for ${label}` })).toBeNull()
  })
})

test("admins can set the DevPod maximum runtime", async () => {
  history.replaceState({}, "", "/admin/settings")
  const base = "/api/v1/admin/settings"
  const key = "server.devpod_max_runtime_minutes"
  const initial = { key, default: 0, effective: 0, override: null }
  let setting = initial
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (String(input) === `${base}/${key}` && init?.method === "PATCH") {
      const { value } = JSON.parse(String(init.body))
      setting = { ...initial, effective: value, override: value }
      return Response.json(setting)
    }
    return Response.json(String(input) === base ? [setting] : String(input) === "/api/v1/groups" ? [] : admin)
  }))
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit DevPod Runtime" }))
  fireEvent.change(screen.getByLabelText("DevPod Runtime (minutes)"), { target: { value: "480" } })
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  expect(await screen.findByText(/8h 0m/)).toBeVisible()
  expect(setting.effective).toBe(480)
})

afterEach(() => {
  cleanup()
  // Toasts outlive the dashboard that raised them.
  toast.dismiss()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  history.replaceState({}, "", "/")
})

test("signed-out users can start OAuth2 with their current page as the return path", async () => {
  history.replaceState({}, "", "/workloads/jobs/training?from=bookmark")
  mockAPI(null)
  const { container } = render(<App />)
  const link = await screen.findByRole("link", { name: "Sign in with OAuth2" })
  expect(streams).toHaveLength(0)
  expect(link).toHaveAttribute("href", "/auth/login?next=%2Fworkloads%2Fjobs%2Ftraining%3Ffrom%3Dbookmark")
  expect(screen.getByRole("heading", { name: "Sign in to Hephaestus" }).closest("[data-slot=card]")).toContainElement(link)
  expect(container.querySelector("main > svg[aria-hidden=true]")).toBeInTheDocument()
  expect(container.querySelectorAll("input")).toHaveLength(0)
  fireEvent.click(screen.getByRole("button", { name: "Use dark theme" }))
  expect(document.documentElement).toHaveClass("dark")
})

test("dashboard reconciles a workload that transitioned before the checkpoint and handles later events", async () => {
  history.replaceState({}, "", "/overview")
  const routes = {
    "/api/v1/jobs": [{ name: "training", status: "Running" }],
    "/api/v1/jobs/training": { name: "training", status: "Running" },
    "/api/v1/jobs/training/metrics": { name: "training", pods: [] },
  }
  const fetch = mockAPI(member, routes)
  const { unmount } = render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "Active Workloads" }))
  fireEvent.click(await screen.findByRole("link", { name: "training" }))
  await waitFor(() => expect(screen.getAllByText("Running")).toHaveLength(2))
  expect(streams.map((stream) => stream.url)).toEqual(["/api/v1/events/stream?tail=1"])
  const [stream] = streams
  const setStatus = (status: string) => {
    routes["/api/v1/jobs"][0].status = status
    routes["/api/v1/jobs/training"].status = status
  }

  fetch.mockClear()
  // The checkpoint includes this event, so the browser only sees the stream open.
  setStatus("Succeeded")
  act(() => stream.dispatchEvent(new Event("open")))
  await waitFor(() => expect(screen.getAllByText("Succeeded")).toHaveLength(2))
  expect(fetch.mock.calls.map(([path]) => path).sort()).toEqual([
    scoped("/api/v1/billing/summary"), "/api/v1/jobs/training", "/api/v1/jobs/training/metrics", scoped("/api/v1/jobs?history=true&limit=51"), "/api/v1/me",
  ])

  fetch.mockClear()
  act(() => {
    stream.dispatchEvent(new Event("error"))
    stream.dispatchEvent(new Event("open"))
  })
  // A stream error re-checks the session once, in case the cookie died with the stream; the
  // follow-up open invalidates nothing beyond it, and no workload read joins the re-check.
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/me", expect.objectContaining({ credentials: "include" })))
  expect(fetch.mock.calls.filter(([path]) => path !== "/api/v1/me")).toEqual([])

  fetch.mockClear()
  setStatus("Completed")
  act(() => stream.dispatchEvent(new MessageEvent("job.succeeded", {
    data: JSON.stringify({ kind: "job.succeeded", resource_kind: "job", resource_name: "training" }),
    lastEventId: "18",
  })))
  await waitFor(() => expect(screen.getAllByText("Completed")).toHaveLength(2))
  expect(fetch.mock.calls.map(([path]) => path).sort()).toEqual([
    "/api/v1/jobs/training", "/api/v1/jobs/training/metrics", scoped("/api/v1/jobs?history=true&limit=51"),
  ])
  expect(streams).toHaveLength(1)
  expect(stream.close).not.toHaveBeenCalled()
  unmount()
  expect(stream.close).toHaveBeenCalledOnce()
})

test.each([{ namespace: "other" }, { id: "new-id" }])("dashboard replaces the stream after a session change %o", async (change) => {
  history.replaceState({}, "", "/overview")
  const me = { ...member, id: "old-id" }
  const fetch = mockAPI(me)
  render(<App />)
  const refresh = (await screen.findAllByRole("button", { name: "Refresh" }))[0]
  const [original] = streams
  expect(original).toBeDefined()

  Object.assign(me, change)
  fireEvent.click(refresh)
  await waitFor(() => expect(streams).toHaveLength(2))
  const replacement = streams[1]
  expect(original.close).toHaveBeenCalledOnce()
  expect(replacement.url).toBe("/api/v1/events/stream?tail=1")

  fetch.mockClear()
  act(() => original.dispatchEvent(new MessageEvent("job.succeeded", { data: '{"resource_name":"training"}' })))
  expect(fetch).not.toHaveBeenCalled()

  const read = fetch.getMockImplementation()!
  fetch.mockImplementation(async (path, init) => String(path) === "/api/v1/me"
    ? new Response(null, { status: 401 })
    : read(path, init))
  fireEvent.click(refresh)
  await screen.findByRole("heading", { name: "Sign in to Hephaestus" })
  expect(replacement.close).toHaveBeenCalledOnce()
  expect(streams).toHaveLength(2)
})

test("first stream open refreshes only active event-related queries", async () => {
  const client = new QueryClient()
  const read = vi.fn(async (_path: string) => [])
  client.setQueryData(["api", "/api/v1/devpods"], [])
  const { result } = renderHook(() => {
    useDashboardEvents("test-session")
    const logs = useQuery("/api/v1/workflows/pipe/logs?tail_lines=100&node=worker", read)
    const billing = useQuery("/api/v1/billing/usage?aggregate=daily", read)
    const volumes = useQuery("/api/v1/volumes", read)
    const ports = useQuery("/api/v1/devpods/training/ports", read)
    return [logs, billing, volumes, ports]
  }, {
    wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
  await waitFor(() => expect(result.current.every((query) => query.data !== undefined)).toBe(true))
  read.mockClear()

  act(() => streams[0].dispatchEvent(new Event("open")))
  expect(read.mock.calls.map(([path]) => path).sort()).toEqual([
    "/api/v1/billing/usage?aggregate=daily", "/api/v1/workflows/pipe/logs?tail_lines=100&node=worker",
  ])
  expect(client.getQueryState(["api", "/api/v1/devpods"])?.isInvalidated).toBe(false)
})

test("Overview quota distinguishes zero, unavailable, and borrowed capacity", async () => {
  history.replaceState({}, "", "/")
  mockAPI(member, { [scoped("/api/v1/quota")]: {
    local_queue: { name: "local" },
    cluster_queue: {
      name: "shared",
      nominal_quota: { gpu: { cpu: "8", memory: "0", "nvidia.com/gpu": "4", storage: "1Gi" } },
      usage: { gpu: { cpu: "0", memory: "0", "nvidia.com/gpu": "6" } },
    },
  } })
  render(<App />)
  expect(await screen.findByRole("progressbar", { name: "shared gpu CPU usage" })).toHaveAttribute("aria-valuenow", "0")
  const gpuQuota = screen.getByRole("progressbar", { name: "shared gpu GPUs usage" })
  expect(gpuQuota).toHaveAttribute("aria-valuenow", "100")
  expect(gpuQuota).toHaveAttribute("aria-valuetext", "6 of 4 nominal quota")
  expect(screen.getByText("Zero nominal quota")).toBeVisible()
  expect(screen.getByText("Usage ratio unavailable")).toBeVisible()
})

test("Overview refreshes quota and usage for a workload event", async () => {
  history.replaceState({}, "", "/overview")
  const quota = { local_queue: { name: "before-event" } }
  const fetch = mockAPI(member, { [scoped("/api/v1/quota")]: quota })
  render(<App />)
  await screen.findByText("before-event")
  fetch.mockClear()

  quota.local_queue.name = "after-event"
  act(() => streams[0].dispatchEvent(new MessageEvent("job.succeeded", { data: '{"resource_name":"training"}' })))
  await screen.findByText("after-event")
  expect(fetch.mock.calls.map(([path]) => path).sort()).toEqual(["/api/v1/jobs", scoped("/api/v1/quota"), scoped("/api/v1/usage")])
})

test.each([
  ["job.failed", "job", [
    "/api/v1/quota", "/api/v1/usage", "/api/v1/jobs", "/api/v1/jobs?status=failed",
    "/api/v1/jobs/training", "/api/v1/jobs/training/logs?tail_lines=100", "/api/v1/jobs/training/metrics",
  ]],
  ["devpod.idle_stopped", "devpod", [
    "/api/v1/quota", "/api/v1/usage", "/api/v1/devpods", "/api/v1/devpods/training",
    "/api/v1/devpods/training/logs?tail_lines=100", "/api/v1/devpods/training/metrics",
  ]],
  ["devpod.idle_deleted", "devpod", [
    "/api/v1/quota", "/api/v1/usage", "/api/v1/devpods", "/api/v1/devpods/training",
    "/api/v1/devpods/training/logs?tail_lines=100", "/api/v1/devpods/training/metrics",
  ]],
  ["workflow.succeeded", "workflow", [
    "/api/v1/quota", "/api/v1/usage", "/api/v1/workflows", "/api/v1/workflows/training",
    "/api/v1/workflows/training/logs?tail_lines=100&node=worker",
  ]],
  ["billing.warning", "billing", [
    "/api/v1/me", "/api/v1/billing/summary", "/api/v1/billing/usage?aggregate=daily",
    "/api/v1/billing/ledger?limit=10&offset=20", "/api/v1/admin/billing/summary", "/api/v1/admin/groups",
  ]],
  ["artifact.approved", "artifact", []],
] as const)("%s invalidates only the associated API cache keys", (kind, resourceKind, expected) => {
  const paths = [
    "/api/v1/usage", "/api/v1/jobs", "/api/v1/jobs?status=failed",
    "/api/v1/jobs/training", "/api/v1/jobs/training/logs?tail_lines=100", "/api/v1/jobs/training/metrics",
    "/api/v1/devpods", "/api/v1/devpods/training",
    "/api/v1/devpods/training/logs?tail_lines=100", "/api/v1/devpods/training/metrics",
    "/api/v1/workflows", "/api/v1/workflows/training", "/api/v1/workflows/training/logs?tail_lines=100&node=worker",
    "/api/v1/me", "/api/v1/billing/summary", "/api/v1/billing/usage?aggregate=daily",
    "/api/v1/billing/ledger?limit=10&offset=20", "/api/v1/admin/billing/summary", "/api/v1/admin/groups",
    "/api/v1/jobs/training-next", "/api/v1/jobs/training-next/logs?tail_lines=100",
    "/api/v1/quota", "/api/v1/artifacts?type=model", "/api/v1/admin/billing/rates", "/api/v1/volumes",
  ]
  const client = new QueryClient()
  for (const path of paths) client.setQueryData(["api", path], {})
  client.setQueryData(["other", "/api/v1/usage"], {})
  renderHook(() => useDashboardEvents("test-session"), {
    wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })

  const [stream] = streams
  stream.dispatchEvent(new MessageEvent(kind, {
    data: JSON.stringify({ kind, resource_kind: resourceKind, resource_name: resourceKind === "billing" ? "" : "training" }),
  }))
  expect(paths.filter((path) => client.getQueryState(["api", path])?.isInvalidated).sort()).toEqual([...expected].sort())
  expect(client.getQueryState(["other", "/api/v1/usage"])?.isInvalidated).toBe(false)
  client.clear()
})

test.each(["open", "job.succeeded"])("dashboard %s restarts an affected initial fetch", async (type) => {
  const client = new QueryClient()
  const read = vi.fn<(_path: string, _signal: AbortSignal) => Promise<string>>()
    .mockImplementationOnce(() => new Promise(() => {}))
    .mockResolvedValue("Succeeded")
  const { result } = renderHook(() => {
    useDashboardEvents("test-session")
    return useQuery("/api/v1/jobs/training", read)
  }, {
    wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
  await waitFor(() => expect(read).toHaveBeenCalledOnce())
  const [, initialSignal] = read.mock.calls[0]

  act(() => streams[0].dispatchEvent(new MessageEvent(type, {
    data: JSON.stringify({ kind: "job.succeeded", resource_kind: "job", resource_name: "training" }),
  })))
  await waitFor(() => expect(result.current.data).toBe("Succeeded"))
  expect(initialSignal.aborted).toBe(true)
})

test("the OAuth return path follows browser history after sign-out", async () => {
  history.replaceState({}, "", "/overview")
  mockAPI(member, { "/api/v1/jobs": [{ name: "training", status: "Running" }] })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "Active Workloads" }))
  fireEvent.click(await screen.findByRole("link", { name: "training" }))
  history.back()
  // The URL changes before React Router renders the traversal. Opening the account menu while
  // the job sheet is still mounted closes it with a second back().
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
  fireEvent.keyDown(await screen.findByRole("button", { name: "Account menu for riley" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Sign out" }))
  const signIn = await screen.findByRole("link", { name: "Sign in with OAuth2" })
  expect(signIn).toHaveAttribute("href", "/auth/login?next=%2Fworkloads")
  history.forward()
  await waitFor(() => expect(signIn).toHaveAttribute("href", "/auth/login?next=%2Fworkloads%2Fjobs%2Ftraining"))
  history.back()
  await waitFor(() => expect(signIn).toHaveAttribute("href", "/auth/login?next=%2Fworkloads"))
})

test.each(["/admin/cluster", "/jobs", "/devpods", "/workflows", "/account"])("members opening %s land on Overview", async (path) => {
  history.replaceState({}, "", path)
  const fetch = mockAPI(member)
  render(<App />)
  await screen.findByRole("heading", { name: "Overview" })
  const navigation = screen.getByRole("navigation", { name: "Workspace" })
  expect(location.pathname).toBe("/overview")
  expect(within(navigation).getAllByRole("link").map((link) => link.textContent)).toEqual(["Overview", "Workloads", "Storage & Secrets", "Artifacts", "Billing"])
  expect(screen.queryByRole("navigation", { name: "Admin" })).toBeNull()
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/admin/cluster")
  fireEvent.click(within(navigation).getByRole("link", { name: "Billing" }))
  expect(await screen.findByRole("heading", { level: 1, name: "Billing" })).toBeVisible()
  // The billing page loads as its own chunk, so its content arrives one tick after the heading.
  expect(await screen.findByRole("link", { name: "Export CSV" })).toHaveAttribute("href", scoped("/api/v1/billing/usage?format=csv"))
})

const volumePath = "/api/v1/volumes"
async function openStorageActions(name: string) {
  const trigger = await screen.findByRole("button", { name: `Actions for ${name}` })
  fireEvent.keyDown(trigger, { key: "Enter" })
  return screen.findByRole("menuitem", { name: "Delete" })
}

const cacheVolume = {
  name: "cache", size: "1Gi", storage_class: "local-path", access_mode: "ReadWriteOnce",
  phase: "Bound", created_at: "2026-04-01T00:00:00Z", mounted_by: [] as { kind: string; name: string }[],
}

test.each([
  { me: member, path: "/storage" },
  { me: admin, path: "/storage/volumes" },
])("$me.role can manage namespace volumes", async ({ me, path }) => {
  history.replaceState({}, "", path)
  let volumes: typeof cacheVolume[] = []
  let refuseFirstSize = true
  const fetch = mockAPI(me, {
    [volumePath]: (init: RequestInit) => {
      if (init.method === "POST") {
        const body = JSON.parse(String(init.body))
        if (refuseFirstSize) {
          refuseFirstSize = false
          return Response.json({ error: { message: "Invalid volume size" } }, { status: 400 })
        }
        volumes = [{
          ...cacheVolume, ...body, mounted_by: [{ kind: "job", name: "training" }],
        }]
        return Response.json(volumes[0], { status: 201 })
      }
      return Response.json(volumes)
    },
    [`${volumePath}/cache`]: (init: RequestInit) => {
      if (init.method === "PATCH") {
        const { size } = JSON.parse(String(init.body))
        if (size === "512Mi") return Response.json({ error: { message: "Volume size cannot decrease" } }, { status: 400 })
        volumes = [{ ...volumes[0], size }]
        return Response.json(volumes[0])
      }
      if (init.method === "DELETE") {
        volumes = []
        return new Response(null, { status: 204 })
      }
      return new Response(null, { status: 405 })
    },
  })
  render(<App />)
  expect(await screen.findByRole("tab", { name: "Volumes", selected: true })).toBeVisible()
  const navigation = screen.getByRole("navigation", { name: "Workspace" })
  const storage = within(navigation).getByRole("link", { name: "Storage & Secrets" })
  expect(storage).toHaveAttribute("href", "/storage")
  expect(storage).toHaveAttribute("aria-current", "page")
  expect(await screen.findByText("No volumes")).toBeVisible()

  // A size is a number and a unit. Leaving the class and the mode at their default sends neither.
  fireEvent.click(screen.getByRole("button", { name: "Create volume" }))
  const create = within(screen.getByRole("dialog", { name: "Create volume" }))
  expect(create.getByRole("combobox", { name: "Storage class" })).toHaveTextContent("Default (local-path)")
  expect(create.getByRole("combobox", { name: "Access mode" })).toHaveTextContent("Default (ReadWriteOnce)")
  fireEvent.change(create.getByLabelText("Name"), { target: { value: "cache" } })
  fireEvent.change(create.getByLabelText("Size"), { target: { value: "1" } })
  fireEvent.click(create.getByRole("button", { name: "Create volume" }))
  expect(await create.findByRole("alert")).toHaveTextContent("Invalid volume size")
  // A refused request leaves what was typed in place.
  expect(create.getByLabelText("Name")).toHaveValue("cache")
  expect(create.getByLabelText("Size")).toHaveValue("1")
  fireEvent.click(create.getByRole("button", { name: "Create volume" }))

  const row = within(await screen.findByRole("row", { name: /cache.*1 GiB/ }))
  expect(row.getByRole("link", { name: "job/training" })).toHaveAttribute("href", "/workloads/jobs/training")
  expect(row.getByText("ReadWriteOnce")).toBeVisible()
  await openStorageActions("cache")
  expect(screen.getByRole("menuitem", { name: "Delete" })).toHaveAttribute("aria-disabled", "true")
  fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" })
  expect(fetch).toHaveBeenCalledWith(volumePath, expect.objectContaining({
    method: "POST", body: JSON.stringify({ name: "cache", size: "1Gi" }),
  }))
  fireEvent.click(row.getByRole("button", { name: "Expand cache" }))
  const expand = within(screen.getByRole("dialog", { name: "Expand cache" }))
  // The current size comes back as it was saved.
  expect(expand.getByLabelText("New size")).toHaveValue("1")
  expect(expand.getByRole("combobox", { name: "New size unit" })).toHaveTextContent("GiB")
  fireEvent.change(expand.getByLabelText("New size"), { target: { value: "512" } })
  await choose(expand.getByRole("combobox", { name: "New size unit" }), "MiB")
  fireEvent.click(expand.getByRole("button", { name: "Expand volume" }))
  expect(await expand.findByRole("alert")).toHaveTextContent("Volume size cannot decrease")
  fireEvent.change(expand.getByLabelText("New size"), { target: { value: "2" } })
  await choose(expand.getByRole("combobox", { name: "New size unit" }), "GiB")
  fireEvent.click(expand.getByRole("button", { name: "Expand volume" }))
  expect(await row.findByText("2 GiB")).toBeVisible()

  volumes = [{ ...volumes[0], mounted_by: [] }]
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  await waitFor(() => expect(screen.getByRole("status")).toBeEmptyDOMElement())
  fireEvent.click(await openStorageActions("cache"))
  const confirm = within(screen.getByRole("dialog", { name: "Delete cache?" }))
  fireEvent.click(confirm.getByRole("button", { name: "Delete volume" }))
  expect(await screen.findByText("No volumes")).toBeVisible()
  expect(screen.getByRole("button", { name: "Create volume" })).toHaveFocus()
})

test("volumes show list errors and a delete conflict after a workload mounts the volume", async () => {
  history.replaceState({}, "", "/overview")
  let unavailable = true
  mockAPI(member, {
    [volumePath]: () => unavailable
      ? Response.json({ error: { message: "Storage is unavailable" } }, { status: 500 })
      : Response.json([cacheVolume]),
    [`${volumePath}/cache`]: (init: RequestInit) => init.method === "DELETE"
      ? Response.json({ error: { message: 'volume "cache" is still referenced by pod "training"' } }, { status: 409 })
      : new Response(null, { status: 405 }),
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "Storage & Secrets" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("Storage is unavailable")
  expect(screen.queryByText("No volumes")).toBeNull()
  unavailable = false
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  fireEvent.click(await openStorageActions("cache"))
  const dialog = within(screen.getByRole("dialog", { name: "Delete cache?" }))
  fireEvent.click(dialog.getByRole("button", { name: "Delete volume" }))
  expect(await dialog.findByRole("alert")).toHaveTextContent('volume "cache" is still referenced by pod "training"')
  fireEvent.click(dialog.getByRole("button", { name: "Cancel" }))
  expect(screen.getByRole("row", { name: /cache.*1 GiB/ })).toBeVisible()
})

test("a volume on a class without expansion cannot be expanded", async () => {
  history.replaceState({}, "", "/storage")
  mockAPI(member, {
    "/api/v1/storage-classes": [{ name: "fixed", access_modes: ["ReadWriteOnce"], allow_expansion: false, default: true, description: "Cannot grow" }],
    [volumePath]: Response.json([{ ...cacheVolume, storage_class: "fixed" }]),
  })
  render(<App />)
  const row = within(await screen.findByRole("row", { name: /cache/ }))
  expect(row.getByRole("button", { name: "Expand cache" })).toBeDisabled()
})

test("volumes close the create form while the list refreshes", async () => {
  history.replaceState({}, "", "/storage")
  let created = false
  let finishRefresh!: (response: Response) => void
  const refresh = new Promise<Response>((resolve) => { finishRefresh = resolve })
  const fetch = mockAPI(member, {
    [volumePath]: (init: RequestInit) => {
      if (init.method === "POST") {
        created = true
        return Response.json(cacheVolume, { status: 201 })
      }
      return created ? refresh : Response.json([])
    },
  })
  render(<App />)
  expect(await screen.findByText("No volumes")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Create volume" }))
  const create = within(screen.getByRole("dialog", { name: "Create volume" }))
  fireEvent.change(create.getByLabelText("Name"), { target: { value: "cache" } })
  fireEvent.change(create.getByLabelText("Size"), { target: { value: "1" } })
  // The classes come from the server, and the access modes from the class that was picked.
  await choose(create.getByRole("combobox", { name: "Storage class" }), "shared — Shared file storage")
  fireEvent.keyDown(create.getByRole("combobox", { name: "Access mode" }), { key: "Enter" })
  expect((await screen.findAllByRole("option")).map((option) => option.textContent))
    .toEqual(["Default (ReadWriteMany)", "ReadWriteMany", "ReadOnlyMany"])
  fireEvent.click(screen.getByRole("option", { name: "ReadWriteMany" }))
  fireEvent.click(create.getByRole("button", { name: "Create volume" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(screen.getByRole("status")).toHaveTextContent("Refreshing")
  expect(fetch).toHaveBeenCalledWith(volumePath, expect.objectContaining({
    method: "POST", body: JSON.stringify({ name: "cache", size: "1Gi", storage_class: "shared", access_mode: "ReadWriteMany" }),
  }))
  finishRefresh(Response.json([{ ...cacheVolume, storage_class: "shared", access_mode: "ReadWriteMany" }]))
  expect(await screen.findByRole("row", { name: /cache.*shared.*ReadWriteMany/ })).toBeVisible()
})

test("a volume size is sent as the number and unit that were typed, and a failed class listing is reported", async () => {
  history.replaceState({}, "", "/storage")
  let created: object | undefined
  let unavailable = false
  mockAPI(member, {
    "/api/v1/storage-classes": () => unavailable
      ? Response.json({ error: { message: "Storage classes unavailable" } }, { status: 500 })
      : Response.json(storageClasses),
    [volumePath]: (init: RequestInit) => {
      if (init.method === "POST") {
        created = JSON.parse(String(init.body))
        return Response.json({ ...cacheVolume, ...created }, { status: 201 })
      }
      return Response.json([])
    },
  })
  render(<App />)
  await screen.findByText("No volumes")
  fireEvent.click(screen.getByRole("button", { name: "Create volume" }))
  const dialog = within(screen.getByRole("dialog", { name: "Create volume" }))
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "cache" } })
  fireEvent.change(dialog.getByLabelText("Size"), { target: { value: "0.5" } })
  await choose(dialog.getByRole("combobox", { name: "Size unit" }), "TiB")
  fireEvent.click(dialog.getByRole("button", { name: "Create volume" }))
  await waitFor(() => expect(created).toEqual({ name: "cache", size: "0.5Ti" }))

  // Without the classes the form still opens and says so.
  unavailable = true
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  fireEvent.click(screen.getByRole("button", { name: "Create volume" }))
  const failed = within(screen.getByRole("dialog", { name: "Create volume" }))
  expect(await failed.findByRole("alert")).toHaveTextContent("Storage classes unavailable")
  expect(failed.getByRole("combobox", { name: "Storage class" })).toHaveTextContent("Default")
  expect(failed.getByRole("combobox", { name: "Access mode" })).toHaveTextContent("Default (ReadWriteOnce)")
})

test("an expanded volume keeps its saved size unless the size is edited", async () => {
  history.replaceState({}, "", "/storage")
  const patches: object[] = []
  mockAPI(member, {
    // A size that was saved in bytes, which the form does not spell with one of its units.
    [volumePath]: () => Response.json([{ ...cacheVolume, size: "1073741824" }]),
    [`${volumePath}/cache`]: (init: RequestInit) => {
      if (init.method === "PATCH") patches.push(JSON.parse(String(init.body)))
      return Response.json(cacheVolume)
    },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Expand cache" }))
  const expand = within(screen.getByRole("dialog", { name: "Expand cache" }))
  expect(expand.getByLabelText("New size")).toHaveValue("1073741824")
  expect(expand.getByRole("combobox", { name: "New size unit" })).toHaveTextContent("Bytes")
  fireEvent.click(expand.getByRole("button", { name: "Expand volume" }))
  await waitFor(() => expect(patches).toEqual([{ size: "1073741824" }]))
  fireEvent.click(await screen.findByRole("button", { name: "Expand cache" }))
  const grown = within(screen.getByRole("dialog", { name: "Expand cache" }))
  fireEvent.change(grown.getByLabelText("New size"), { target: { value: "2" } })
  await choose(grown.getByRole("combobox", { name: "New size unit" }), "GiB")
  fireEvent.click(grown.getByRole("button", { name: "Expand volume" }))
  await waitFor(() => expect(patches).toEqual([{ size: "1073741824" }, { size: "2Gi" }]))
})

const secretsPath = "/api/v1/secrets"
const demoSecret = { name: "demo", keys: ["OLD_KEY"] }
const demoValue = " synthetic-value=42 "
const multilineValue = "  synthetic-first\r\n\r\nsynthetic-second\nsynthetic-third\r  "

async function openSecrets() {
  history.replaceState({}, "", "/storage")
  render(<App />)
  const tab = await screen.findByRole("tab", { name: "Secrets" })
  fireEvent.mouseDown(tab, { button: 0, ctrlKey: false })
  return screen.getByRole("tabpanel", { name: "Secrets" })
}

test("secrets show key names and refresh metadata after setting and deleting", async () => {
  let secrets = [{ ...demoSecret, values: { OLD_KEY: demoValue } }]
  const fetch = mockAPI(member, {
    [secretsPath]: () => Response.json(secrets),
    [`${secretsPath}/demo`]: (init: RequestInit) => {
      if (init.method === "PUT") {
        secrets = [{ name: "demo", keys: ["FIRST", "SECOND"], values: { OLD_KEY: multilineValue } }]
        return Response.json(secrets[0])
      }
      secrets = []
      return new Response(null, { status: 204 })
    },
  })
  const panel = within(await openSecrets())
  expect(await panel.findByText("OLD_KEY")).toHaveAttribute("data-slot", "badge")
  expect(panel.getByRole("table")).not.toHaveTextContent(demoValue.trim())

  fireEvent.click(screen.getByRole("button", { name: "Set secret" }))
  const form = within(screen.getByRole("dialog", { name: "Set secret" }))
  fireEvent.change(form.getByLabelText("Name"), { target: { value: "demo" } })
  fireEvent.change(form.getByLabelText("Key 1"), { target: { value: "FIRST" } })
  const masked = form.getByLabelText("Value 1")
  expect(masked).toHaveAttribute("type", "password")
  fireEvent.change(masked, { target: { value: demoValue } })
  fireEvent.click(form.getByRole("button", { name: "Add key" }))
  fireEvent.change(form.getByLabelText("Key 2"), { target: { value: "SECOND" } })
  const multiline = form.getByLabelText<HTMLInputElement>("Value 2")
  expect(fireEvent.paste(multiline, { clipboardData: { getData: () => multilineValue } })).toBe(false)
  expect(multiline).toHaveAttribute("type", "password")
  expect(multiline).toBeValid()
  expect(multiline.value).toBeTruthy()
  expect(multiline.value).not.toContain("synthetic-first")
  fireEvent.click(form.getByRole("button", { name: "Set secret" }))
  expect(await panel.findByText("SECOND")).toBeVisible()
  expect(panel.queryByText("OLD_KEY")).toBeNull()
  expect(panel.getByRole("table")).not.toHaveTextContent(demoValue.trim())
  expect(panel.getByRole("table")).not.toHaveTextContent("synthetic-first")
  expect(screen.queryByRole("dialog")).toBeNull()
  expect(fetch).toHaveBeenCalledWith(`${secretsPath}/demo`, expect.objectContaining({
    method: "PUT", body: JSON.stringify({ FIRST: demoValue, SECOND: multilineValue }),
  }))

  fireEvent.click(await openStorageActions("demo"))
  const confirm = within(screen.getByRole("dialog", { name: "Delete demo?" }))
  fireEvent.click(confirm.getByRole("button", { name: "Delete secret" }))
  expect(await panel.findByText("No secrets")).toBeVisible()
  expect(fetch).toHaveBeenCalledWith(`${secretsPath}/demo`, expect.objectContaining({ method: "DELETE" }))
  expect(fetch.mock.calls.filter(([path]) => path === secretsPath)).toHaveLength(3)
  expect(screen.getByRole("button", { name: "Set secret" })).toHaveFocus()
})

test("secrets keep failures free of values and cancel without changing the list", async () => {
  const failure = () => Response.json({ error: { message: multilineValue } }, { status: 500 })
  let unavailable = true
  const fetch = mockAPI(member, {
    [secretsPath]: () => unavailable ? failure() : Response.json([demoSecret]),
    [`${secretsPath}/demo`]: failure,
  })
  const panel = within(await openSecrets())
  expect(await panel.findByRole("alert")).toHaveTextContent("Could not load secrets.")
  unavailable = false
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  expect(await panel.findByText("OLD_KEY")).toBeVisible()

  const setButton = screen.getByRole("button", { name: "Set secret" })
  fireEvent.click(setButton)
  const form = within(screen.getByRole("dialog", { name: "Set secret" }))
  fireEvent.change(form.getByLabelText("Name"), { target: { value: "demo" } })
  fireEvent.change(form.getByLabelText("Key 1"), { target: { value: "FIRST" } })
  const masked = form.getByLabelText<HTMLInputElement>("Value 1")
  fireEvent.paste(masked, { clipboardData: { getData: () => multilineValue } })
  fireEvent.click(form.getByRole("button", { name: "Add key" }))
  fireEvent.change(form.getByLabelText("Key 2"), { target: { value: "FIRST" } })
  fireEvent.click(form.getByRole("button", { name: "Set secret" }))
  expect(await form.findByRole("alert")).toHaveTextContent("Secret keys must be unique.")
  expect(fetch.mock.calls.filter(([path]) => path === `${secretsPath}/demo`)).toHaveLength(0)
  fireEvent.click(form.getByRole("button", { name: "Remove key 2" }))
  fireEvent.click(form.getByRole("button", { name: "Set secret" }))
  expect(await form.findByText("Could not set secret.")).toBeVisible()
  expect(screen.getByRole("dialog")).not.toHaveTextContent("synthetic-first")
  fireEvent.click(form.getByRole("button", { name: "Cancel" }))

  fireEvent.click(setButton)
  const reopened = screen.getByLabelText("Value 1")
  expect(reopened).toHaveValue("")
  fireEvent.paste(reopened, { clipboardData: { getData: () => multilineValue } })
  fireEvent.click(screen.getByRole("button", { name: "Clear value 1" }))
  expect(reopened).toHaveValue("")
  expect(reopened).toHaveFocus()
  fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel" }))

  fireEvent.click(await openStorageActions("demo"))
  let confirm = within(screen.getByRole("dialog", { name: "Delete demo?" }))
  fireEvent.click(confirm.getByRole("button", { name: "Cancel" }))
  fireEvent.click(await openStorageActions("demo"))
  confirm = within(screen.getByRole("dialog", { name: "Delete demo?" }))
  fireEvent.click(confirm.getByRole("button", { name: "Delete secret" }))
  expect(await confirm.findByRole("alert")).toHaveTextContent("Could not delete secret.")
  expect(screen.getByRole("dialog")).not.toHaveTextContent("synthetic-first")
  fireEvent.click(confirm.getByRole("button", { name: "Cancel" }))
  expect(panel.getByText("OLD_KEY")).toBeVisible()
  expect(fetch.mock.calls.filter(([path]) => path === `${secretsPath}/demo`).map(([, init]) => init?.method)).toEqual(["PUT", "DELETE"])
  expect(fetch.mock.calls.filter(([path]) => path === secretsPath)).toHaveLength(2)
})

test("billing presents each usage cost once", async () => {
  history.replaceState({}, "", "/billing")
  mockAPI(member, {
    [scoped("/api/v1/billing/summary")]: { currency: "USD", breakdown: [
      { flavor: "cpu", kind: "job", cost_micros: 0 },
      { flavor: "a100", kind: "job", cost_micros: 2_000_000 },
      { flavor: "h100", kind: "job", cost_micros: 8_000_000 },
    ] },
  })
  render(<App />)
  const charge = await screen.findByRole("row", { name: /^h100 job/ })
  expect(within(charge).getByText("$8.00")).toBeVisible()
  expect(screen.getAllByText(/^h100\b/)).toHaveLength(1)
})

test("billing trends request daily usage and display GPU-hours from the API", async () => {
  history.replaceState({}, "", "/billing")
  const dailyPath = scoped("/api/v1/billing/usage?aggregate=daily")
  const fetch = mockAPI(member, {
    [scoped("/api/v1/billing/summary")]: { currency: "USD", group_id: "lab" },
    [dailyPath]: { daily: [
      { day: "2026-04-01T00:00:00Z", cost_micros: 3_750_001, gpu_hours: 0.0375 },
      { day: "2026-04-03T00:00:00Z", cost_micros: 8_000_000, gpu_hours: 1 },
    ] },
  })
  const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(500)
  const height = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(224)
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    disconnect() {}
  })
  try {
    render(<App />)
    const spend = await screen.findByRole("figure", { name: "Daily spend" })
    fireEvent.focus(await within(spend).findByRole("application"))
    expect(await within(spend).findByText("$3.750001")).toBeVisible()
    fireEvent.mouseDown(screen.getByRole("tab", { name: "GPU-h" }), { button: 0 })
    const gpu = await screen.findByRole("figure", { name: "Daily GPU-hours" })
    fireEvent.focus(await within(gpu).findByRole("application"))
    expect(await within(gpu).findByText("0.038 GPU-h")).toBeVisible()
    fireEvent.keyDown(within(gpu).getByRole("application"), { key: "ArrowRight" })
    expect(await within(gpu).findByText("Apr 2, 2026 (UTC)")).toBeVisible()
    fireEvent.keyDown(within(gpu).getByRole("application"), { key: "ArrowRight" })
    expect(await within(gpu).findByText("Apr 3, 2026 (UTC)")).toBeVisible()
    const usageRequests = () => fetch.mock.calls.map(([path]) => path).filter((path) => String(path).startsWith("/api/v1/billing/usage"))
    expect(usageRequests()).toEqual([dailyPath])
    fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
    await waitFor(() => expect(usageRequests()).toEqual([dailyPath, dailyPath]))
  } finally {
    width.mockRestore()
    height.mockRestore()
  }
})

test.each([
  ["empty", () => Response.json({ daily: [] }), "No daily usage this month."],
  ["failed", () => Response.json({ error: { message: "Usage is unavailable" } }, { status: 500 }), "Usage is unavailable"],
])("billing keeps CSV available when the usage request is %s", async (_, response, message) => {
  history.replaceState({}, "", "/billing")
  mockAPI(member, { [scoped("/api/v1/billing/usage?aggregate=daily")]: response() })
  render(<App />)
  expect(await screen.findByText(message)).toBeVisible()
  expect(screen.queryByRole("figure", { name: "Daily spend" })).toBeNull()
  expect(screen.getByRole("link", { name: "Export CSV" })).toHaveAttribute("href", scoped("/api/v1/billing/usage?format=csv"))
})

test.each([
  { kind: "jobs", label: "Jobs", fields: {
    queue: "gpu-queue", pods: [{ name: "training-worker", phase: "Failed", reason: "OOMKilled" }],
    admission: { admitted: true, cluster_queue: "gpu-cluster" },
  }, details: ["gpu-queue", "training-worker", "OOMKilled", "gpu-cluster"] },
  { kind: "devpods", label: "DevPods", fields: {
    image: "heph/pytorch:latest", ports: [8888, 8080], on_idle: "stop", idle_timeout_minutes: 30,
  }, details: ["heph/pytorch:latest", "8888", "8080", "Stop after 30 min"] },
  { kind: "workflows", label: "Workflows", fields: {
    nodes: [{ id: "training-1", name: "training.compile", display_name: "compile", type: "Pod", phase: "Succeeded" }],
  }, details: ["compile", "Succeeded"] },
])("members can inspect $kind in a sheet and request a bounded log tail", async ({ kind, label, fields, details }) => {
  history.replaceState({}, "", "/workloads")
  const detail = `/api/v1/${kind}/training`
  const logs = `${detail}/logs?tail_lines=100`
  const fetch = mockAPI(member, {
    [`/api/v1/${kind}`]: [{ name: "training", status: "Running" }],
    [detail]: { name: "training", status: "Running", ...fields },
    [logs]: new Response("training failed\n"),
  })
  render(<App />)
  const tab = await screen.findByRole("tab", { name: label })
  if (kind !== "jobs") fireEvent.mouseDown(tab, { button: 0 })
  expect(tab).toHaveAttribute("aria-selected", "true")
  const panel = screen.getByRole("tabpanel", { name: label })
  const link = await within(panel).findByRole("link", { name: "training" })
  expect(link).toHaveAttribute("href", `/workloads/${kind}/training`)
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain(detail)
  fireEvent.click(link)
  const drawer = await screen.findByRole("dialog", { name: "training" })
  for (const value of details) expect(await within(drawer).findByText(value)).toBeVisible()
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain(logs)
  fireEvent.click(within(drawer).getByRole("button", { name: "Load logs" }))
  expect(await within(drawer).findByText("training failed")).toBeVisible()
  expect(fetch).toHaveBeenCalledWith(logs, expect.objectContaining({ credentials: "include" }))
})

const devPods = "/api/v1/devpods"
const studio = `${devPods}/studio`
const studioPod = {
  name: "studio", uid: "studio-old", status: "Running", flavor: "cpu-small", image: "heph/pytorch:latest", ports: [8888, 8080],
  queue: "default", pod_name: "studio-abc", created_at: "2026-12-03T10:00:00Z", last_active_at: "2026-12-03T10:05:00Z",
  stop_reason: "", on_idle: "stop", idle_timeout_minutes: 30,
}
const devPodCatalog = {
  "/api/v1/flavors": [
    { name: "cpu-small", supported_kinds: ["devpod"] },
    { name: "gpu-large", supported_kinds: ["devpod", "job"] },
    { name: "job-only", supported_kinds: ["job"] },
  ],
  "/api/v1/images": [{ name: "pytorch", image: "heph/pytorch:latest", default_ports: [8888] }],
}

test.each([false, true])("DevPod creation reconciles a stale inventory (externally deleted: %s)", async (externallyDeleted) => {
  history.replaceState({}, "", "/workloads/devpods")
  const pods: typeof studioPod[] = []
  let existing = true
  let informerReady = false
  let laggingReads = 0
  const fetch = mockAPI(member, { ...devPodCatalog,
    [studio]: () => pods.length ? Response.json(pods[0]) : new Response(null, { status: 404 }),
    [devPods]: (init?: RequestInit) => {
    if (init?.method !== "POST") {
      if (pods.length && !informerReady) laggingReads++
      return Response.json(informerReady ? pods : [])
    }
    if (existing) return Response.json({ error: { message: "DevPod already exists" } }, { status: 409 })
    pods.push({ ...studioPod, status: "Queued" })
    return Response.json(pods[0], { status: 201 })
  } })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Create DevPod" }))
  const form = within(screen.getByRole("dialog", { name: "Create DevPod" }))
  fireEvent.change(form.getByLabelText("Name"), { target: { value: "studio" } })
  await chooseCombobox("Image", /^pytorch/, "torch")
  fireEvent.click(await screen.findByRole("combobox", { name: "Flavor" }))
  const flavors = within(await screen.findByRole("listbox", { name: "Flavor options" }))
  expect(await flavors.findAllByRole("option")).toHaveLength(2)
  expect(flavors.queryByRole("option", { name: /^job-only/ })).toBeNull()
  fireEvent.click(flavors.getByRole("option", { name: /^cpu-small$/ }))
  fireEvent.change(form.getByLabelText("Ports"), { target: { value: "8888, 8080" } })
  const submit = form.getByRole("button", { name: "Create DevPod" })
  fireEvent.click(submit)
  expect(await form.findByRole("alert")).toHaveTextContent("DevPod already exists")
  existing = false
  fireEvent.click(submit)
  await waitFor(() => expect(laggingReads).toBeGreaterThan(0))
  const row = (await screen.findByRole("link", { name: "studio" })).closest("tr")!
  expect(within(row).getByText("Queued")).toBeVisible()
  expect(fetch).toHaveBeenCalledWith(devPods, expect.objectContaining({ method: "POST",
    body: JSON.stringify({ group: "lab", name: "studio", image: "pytorch", flavor: "cpu-small", ports: [8888, 8080] }) }))
  if (externallyDeleted) {
    pods.length = 0
    expect(await screen.findByText("No devpods", {}, { timeout: 3000 })).toBeVisible()
    return
  }
  informerReady = true
  pods[0] = { ...pods[0], status: "Running" }
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  expect(await within(row).findByText("Running")).toBeVisible()
})

test.each([
  { action: "Start", initial: "Stopped", method: "POST", endpoint: `${studio}/start`, status: "Queued" },
  { action: "Stop", initial: "Running", method: "POST", endpoint: `${studio}/stop`, status: "Stopped" },
  { action: "Resize", initial: "Running", method: "PATCH", endpoint: studio, status: "Queued" },
  { action: "Delete", initial: "Running", method: "DELETE", endpoint: `${studio}?uid=${studioPod.uid}`, status: "Deleted" },
])("DevPod $action shows API errors and refreshes after a successful retry", async ({ action, initial, method, endpoint, status }) => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  let pod = { ...studioPod, status: initial }
  let rejected = true
  let removed = false
  let replacement: typeof studioPod | undefined
  let laggingReads = 0
  const update = (init?: RequestInit) => {
    if (init?.method !== method) {
      if (!removed) return Response.json(pod)
      return replacement ? Response.json(replacement) : new Response(null, { status: 404 })
    }
    if (rejected) return Response.json({ error: { message: "Operation temporarily unavailable" } }, { status: 409 })
    removed = action === "Delete"
    pod = { ...pod, status, flavor: action === "Resize" ? "gpu-large" : pod.flavor }
    return removed ? new Response(null, { status: 204 }) : Response.json(pod)
  }
  const fetch = mockAPI(member, {
    ...devPodCatalog, [devPods]: () => {
      if (removed && !replacement) laggingReads++
      return Response.json(removed ? [replacement ?? studioPod] : [pod])
    },
    [studio]: update, [endpoint]: update,
    [`${studio}/metrics`]: () => Response.json({ name: "studio", pods: action === "Stop" && pod.status === "Running" ? [{
      pod: "studio-abc", status: "available", sample: {
        source: "metrics-server", sampled_at: "2026-12-03T10:05:00Z", cpu_millicores: 250, memory_bytes: 536870912,
      },
    }] : [] }),
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  expect(await drawer.findByText(action === "Stop" ? "0.25 cores" : "No metrics sample yet")).toBeVisible()
  if (action === "Start" || action === "Stop") fireEvent.click(await drawer.findByRole("button", { name: action }))
  else await chooseDevPodAction(drawer, action)
  const form = within(screen.getByRole("dialog", { name: `${action} studio${action === "Delete" ? "?" : ""}` }))
  if (action === "Resize") await chooseCombobox("Flavor", /^gpu-large/)
  const submit = form.getByRole("button", { name: action })
  fireEvent.click(submit)
  expect(await form.findByRole("alert")).toHaveTextContent("Operation temporarily unavailable")
  expect(location.pathname).toBe("/workloads/devpods/studio")
  rejected = false
  fireEvent.click(submit)
  if (action === "Delete") {
    await waitFor(() => expect(laggingReads).toBeGreaterThan(0))
    expect(await screen.findByText("No devpods")).toBeVisible()
    expect(location.pathname).toBe("/workloads/devpods")
    replacement = { ...studioPod, uid: "studio-new", status: "Queued" }
    fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
    const row = (await screen.findByRole("link", { name: "studio" })).closest("tr")!
    expect(within(row).getByText("Queued")).toBeVisible()
  } else {
    expect(await drawer.findByText(status)).toBeVisible()
    if (action === "Stop") expect(await drawer.findByText("No metrics sample yet")).toBeVisible()
    if (action === "Resize") expect(drawer.getByText("gpu-large")).toBeVisible()
    if (action === "Start") {
      pod = { ...pod, status: "Running" }
      fireEvent.click(drawer.getByRole("button", { name: "Refresh DevPod" }))
      expect(await drawer.findByText("Running")).toBeVisible()
      expect(drawer.getByRole("link", { name: "Open port 8888" })).toBeVisible()
    }
    fireEvent.click(drawer.getByRole("button", { name: "Close" }))
    const row = (await screen.findByRole("link", { name: "studio" })).closest("tr")!
    expect(within(row).getByText(pod.status)).toBeVisible()
  }
  const writes = fetch.mock.calls.filter(([path, init]) => path === endpoint && init?.method === method)
  expect(writes).toHaveLength(2)
  expect(writes.map(([, init]) => init?.body)).toEqual(Array(2).fill(action === "Resize" ? '{"flavor":"gpu-large"}' : undefined))
}, 15000)

// Stopping converges on its own: the drawer polls the DevPod while it is unsettled — the stub
// answers Stopping once, then Stopped — and stops polling once it settles.
test("the devpod drawer polls after stopping until the pod settles", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  let stopRequested = false
  let polls = 0
  const stopping = { ...studioPod, status: "Stopping" }
  const stopped = { ...studioPod, status: "Stopped", stop_reason: "manual" }
  // After the stop the first read answers Stopping, the second Stopped. Every detail read
  // after the stop is a poll.
  const pod = () => {
    if (!stopRequested) return studioPod
    return polls >= 2 ? stopped : stopping
  }
  const fetch = mockAPI(member, {
    ...devPodCatalog,
    "/api/v1/groups": memberships,
    [devPods]: () => Response.json(stopRequested ? [pod()] : [studioPod]),
    [studio]: () => {
      if (stopRequested) polls++
      return Response.json(pod())
    },
    [`${studio}/stop`]: () => {
      stopRequested = true
      return Response.json(stopping)
    },
    [`${studio}/metrics`]: () => Response.json({ name: "studio", pods: [] }),
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  fireEvent.click(await drawer.findByRole("button", { name: "Stop" }))
  const form = within(screen.getByRole("dialog", { name: "Stop studio" }))
  fireEvent.click(form.getByRole("button", { name: "Stop" }))

  // The action's own response leaves the pod unsettled, so the drawer polls until Stopped.
  await waitFor(() => expect(drawer.getByText("Stopped")).toBeVisible(), { timeout: 5000 })
  expect(polls).toBeGreaterThan(0)
  // Settled: the polling stops. waitFor resolves on its first pass, so wait real time longer
  // than the test interval before comparing.
  const readsAtSettle = polls
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 100)) })
  expect(polls).toBe(readsAtSettle)
}, 15000)

test("stopping a DevPod refreshes the overview counts within the freshness window", async () => {
  history.replaceState({}, "", "/overview")
  let active = 1
  const pod = () => ({ ...studioPod, status: active ? "Running" : "Stopped" })
  const fetch = mockAPI(member, {
    ...devPodCatalog,
    "/api/v1/groups": memberships,
    [devPods]: () => Response.json([pod()]),
    [studio]: () => Response.json(pod()),
    [`${studio}/stop`]: () => {
      active = 0
      return Response.json(pod())
    },
    [scoped("/api/v1/usage")]: () => Response.json({ active_jobs: 0, active_devpods: active, active_workflows: 0 }),
  })
  render(<App />)
  // The metric card's value lands once the usage read for the group has returned.
  const stat = await screen.findByRole("link", { name: "Active Workloads" })
  expect(await within(stat).findByText("1")).toBeVisible()
  const usage = (calls: typeof fetch.mock.calls) => calls.filter(([path]) => String(path).startsWith("/api/v1/usage")).length
  expect(usage(fetch.mock.calls)).toBe(1)

  const navigation = screen.getByRole("navigation", { name: "Workspace" })
  fireEvent.click(within(navigation).getByRole("link", { name: "Workloads" }))
  fireEvent.keyDown(await screen.findByRole("tab", { name: "DevPods" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("link", { name: "studio" }))
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  fireEvent.click(await drawer.findByRole("button", { name: "Stop" }))
  fireEvent.click(within(screen.getByRole("dialog", { name: "Stop studio" })).getByRole("button", { name: "Stop" }))
  expect(await drawer.findByText("Stopped")).toBeVisible()

  // Back on Overview inside the freshness window, the stop must have marked the summary stale.
  fireEvent.click(within(screen.getByRole("navigation", { name: "Workspace" })).getByRole("link", { name: "Overview" }))
  expect(await within(await screen.findByRole("link", { name: "Active Workloads" })).findByText("0")).toBeVisible()
  expect(usage(fetch.mock.calls)).toBe(2)
})

test("a stale DevPod delete confirmation cannot delete a replacement until it is confirmed separately", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  const replacement = { ...studioPod, uid: "studio-new", image: "heph/replacement:latest" }
  let pod: typeof studioPod | null = studioPod
  const changed = "DevPod instance changed. Reopen the DevPod to continue."
  const fetch = mockAPI(member, {
    [devPods]: () => Response.json(pod ? [pod] : []),
    [studio]: () => Response.json(pod),
    [`${studio}?uid=${studioPod.uid}`]: () => Response.json({ error: { message: changed } }, { status: 409 }),
    [`${studio}?uid=${replacement.uid}`]: () => {
      pod = null
      return new Response(null, { status: 204 })
    },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  await chooseDevPodAction(drawer, "Delete")
  const stale = within(await screen.findByRole("dialog", { name: "Delete studio?" }))
  pod = replacement
  fireEvent.click(stale.getByRole("button", { name: "Delete" }))
  expect(await stale.findByRole("alert")).toHaveTextContent(changed)
  expect(location.pathname).toBe("/workloads/devpods/studio")
  fireEvent.click(stale.getByRole("button", { name: "Cancel" }))
  fireEvent.click(drawer.getByRole("button", { name: "Refresh DevPod" }))
  expect(await drawer.findByText(replacement.image)).toBeVisible()
  await chooseDevPodAction(drawer, "Delete")
  const current = within(screen.getByRole("dialog", { name: "Delete studio?" }))
  fireEvent.click(current.getByRole("button", { name: "Delete" }))
  expect(await screen.findByText("No devpods")).toBeVisible()
  expect(fetch.mock.calls.filter(([, init]) => init?.method === "DELETE").map(([path]) => path)).toEqual([
    `${studio}?uid=${studioPod.uid}`, `${studio}?uid=${replacement.uid}`,
  ])
})

test("DevPod detail copies the sync and exec command for the selected DevPod", async () => {
  history.replaceState({}, "", "/workloads/devpods")
  const lab = { ...studioPod, name: "lab" }
  const writeText = vi.fn(async (_text: string) => {})
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  mockAPI(member, { [devPods]: [studioPod, lab], [studio]: studioPod, [`${devPods}/lab`]: lab })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "studio" }))
  const detail = within(await screen.findByRole("dialog", { name: "studio" }))
  const commands = within(await detail.findByRole("group", { name: "DevPod commands" }))
  expect(commands.getByText("heph dev exec --sync studio --", { normalizer: (text) => text })).toBeVisible()
  fireEvent.click(commands.getByRole("button", { name: "Copy sync command" }))
  await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("heph dev exec --sync studio --"))
  fireEvent.click(detail.getByRole("button", { name: "Close" }))
  // This drain exists only for jsdom, which splits a close's back-step traversal over several
  // timers: a real browser completes it before the next click, jsdom's stale popstate would
  // yank the router back mid-test.
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads/devpods")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
  fireEvent.click(await screen.findByRole("link", { name: "lab" }))
  const next = within(await screen.findByRole("dialog", { name: "lab" }))
  const nextCommands = within(await next.findByRole("group", { name: "DevPod commands" }))
  expect(nextCommands.getByText("heph dev exec --sync lab --", { normalizer: (text) => text })).toBeVisible()
  expect(nextCommands.queryByText("heph dev exec --sync studio --")).toBeNull()
  fireEvent.click(nextCommands.getByRole("button", { name: "Copy sync command" }))
  await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("heph dev exec --sync lab --"))
})

test("DevPod detail reports when its command cannot be copied", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), {
    clipboard: { writeText: vi.fn(async (_text: string) => { throw new Error("denied") }) },
  }))
  mockAPI(member, { [devPods]: [studioPod], [studio]: studioPod })
  render(<App />)
  const detail = within(await screen.findByRole("dialog", { name: "studio" }))
  const commands = within(await detail.findByRole("group", { name: "DevPod commands" }))
  fireEvent.click(commands.getByRole("button", { name: "Copy sync command" }))
  expect(await commands.findByRole("alert")).toHaveTextContent("Clipboard access failed. Select the text to copy it manually.")
})

test("DevPod metrics preserve zero GPU utilization and port links follow the selected DevPod, including idle pods", async () => {
  history.replaceState({}, "", "/workloads/devpods")
  const lab = { ...studioPod, name: "lab", status: "Stopped", stop_reason: "idle", ports: [8888] }
  let cpu = 250
  let gpu: number | undefined = 0
  mockAPI(member, {
    [devPods]: [studioPod, lab], [studio]: studioPod, [`${devPods}/lab`]: lab,
    [`${studio}/metrics`]: () => Response.json({ name: "studio", pods: [{ pod: "studio-abc", status: "available", sample: {
      source: "metrics-server", sampled_at: "2026-12-03T10:05:00Z", cpu_millicores: cpu, memory_bytes: 536870912, gpu_utilization_percent: gpu,
    } }] }),
    [`${devPods}/lab/metrics`]: { name: "lab", pods: [{ pod: "lab-abc", status: "disabled" }] },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "studio" }))
  const detail = within(await screen.findByRole("dialog", { name: "studio" }))
  for (const metric of ["0.25 cores", "512 MiB", "0%"]) expect(await detail.findByText(metric)).toBeVisible()
  expect(detail.getByRole("link", { name: "Open port 8888" })).toHaveAttribute("href", "/auth/app-redirect?devpod=studio&port=8888")
  cpu = 500
  gpu = undefined
  fireEvent.click(detail.getByRole("button", { name: "Refresh DevPod" }))
  expect(await detail.findByText("0.5 cores")).toBeVisible()
  expect(detail.getByText("Not sampled")).toBeVisible()
  fireEvent.click(detail.getByRole("button", { name: "Close" }))
  // jsdom-only drain, as in the command-copy test above.
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads/devpods")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
  fireEvent.click(await screen.findByRole("link", { name: "lab" }))
  const next = within(await screen.findByRole("dialog", { name: "lab" }))
  expect(await next.findByText("Metrics collection disabled")).toBeVisible()
  expect(next.getByRole("link", { name: "Open port 8888" })).toHaveAttribute("href", "/auth/app-redirect?devpod=lab&port=8888")
  expect(next.queryByRole("link", { name: "Open port 8080" })).toBeNull()
})

test("DevPod creation sends the idle policy and runtime limit", async () => {
  history.replaceState({}, "", "/workloads/devpods")
  const fetch = mockAPI(member, { ...devPodCatalog, [devPods]: (init?: RequestInit) => init?.method === "POST"
    ? Response.json({ ...studioPod, status: "Queued", on_idle: "delete", idle_timeout_minutes: 15, max_runtime_minutes: 240 }, { status: 201 })
    : Response.json([]) })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Create DevPod" }))
  const form = within(screen.getByRole("dialog", { name: "Create DevPod" }))
  await chooseCombobox("Image", /^pytorch/)
  await chooseCombobox("Flavor", /^cpu-small$/)
  await choose(form.getByLabelText("Idle policy"), "Delete")
  fireEvent.change(form.getByLabelText("Idle timeout (minutes)"), { target: { value: "15" } })
  fireEvent.change(form.getByLabelText("Max runtime (minutes)"), { target: { value: "240" } })
  fireEvent.click(form.getByRole("button", { name: "Create DevPod" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Create DevPod" })).toBeNull())
  expect(fetch.mock.calls.filter(([path, init]) => path === devPods && init?.method === "POST").map(([, init]) => init?.body))
    .toEqual([JSON.stringify({ group: "lab", image: "pytorch", flavor: "cpu-small", on_idle: "delete", idle_timeout_minutes: 15, max_runtime_minutes: 240 })])
  await waitFor(() => expect(location.pathname).toBe(`/workloads/devpods/${studioPod.name}`))
})

test("DevPod creation drops an image that left the catalog instead of submitting it", async () => {
  history.replaceState({}, "", "/workloads/devpods")
  const routes: Record<string, unknown> = {
    ...devPodCatalog, "/api/v1/images": [
      { name: "pytorch", image: "heph/pytorch:latest", default_ports: [8888] },
      { name: "alpine", image: "alpine:3" },
    ],
    [devPods]: (init?: RequestInit) => init?.method === "POST"
      ? Response.json({ ...studioPod, status: "Queued" }, { status: 201 }) : Response.json([]),
  }
  const fetch = mockAPI(member, routes)
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Create DevPod" }))
  await chooseCombobox("Image", /^pytorch/)
  await chooseCombobox("Flavor", /^cpu-small$/)
  // A refresh brings back the catalog without the chosen image.
  routes["/api/v1/images"] = [{ name: "alpine", image: "alpine:3" }]
  // The open dialog hides the page behind it from assistive technology.
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh", hidden: true })[0])
  await waitFor(() => expect(screen.getByRole("combobox", { name: "Image" })).toHaveTextContent("Select image"))
  fireEvent.click(screen.getByRole("button", { name: "Create DevPod" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("Select an image and flavor.")
  expect(fetch.mock.calls.filter(([, init]) => init?.method === "POST")).toHaveLength(0)
  await chooseCombobox("Image", /^alpine/)
  fireEvent.click(screen.getByRole("button", { name: "Create DevPod" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith(devPods, expect.objectContaining({ method: "POST",
    body: JSON.stringify({ group: "lab", image: "alpine", flavor: "cpu-small" }) })))
})

test("DevPod edit saves only the limits that changed", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  const pod = { ...studioPod, max_runtime_minutes: 480 }
  const fetch = mockAPI(member, {
    [devPods]: [pod], [studio]: pod, [`${studio}/metrics`]: { name: "studio", pods: [] },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  await chooseDevPodAction(drawer, "Edit")
  const form = within(screen.getByRole("dialog", { name: "Edit studio" }))
  const save = form.getByRole("button", { name: "Edit" })
  expect(save).toBeDisabled()
  expect(form.getByLabelText("Idle timeout (minutes)")).toHaveValue(30)
  expect(form.getByLabelText("Max runtime (minutes)")).toHaveValue(480)
  fireEvent.change(form.getByLabelText("Max runtime (minutes)"), { target: { value: "120" } })
  fireEvent.click(save)
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit studio" })).toBeNull())
  // Turning idle reaping off must not resend the stored idle timeout.
  await chooseDevPodAction(drawer, "Edit")
  const off = within(screen.getByRole("dialog", { name: "Edit studio" }))
  await choose(off.getByLabelText("Idle policy"), "Off")
  expect(off.queryByLabelText("Idle timeout (minutes)")).toBeNull()
  fireEvent.click(off.getByRole("button", { name: "Edit" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit studio" })).toBeNull())
  expect(fetch.mock.calls.filter(([path, init]) => path === studio && init?.method === "PATCH").map(([, init]) => init?.body))
    .toEqual([JSON.stringify({ max_runtime_minutes: 120 }), JSON.stringify({ on_idle: "off" })])
})

test("DevPod edit rewrites the preview ports without touching the policy", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  const fetch = mockAPI(member, {
    [devPods]: [studioPod], [studio]: studioPod, [`${studio}/metrics`]: { name: "studio", pods: [] },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  await chooseDevPodAction(drawer, "Edit")
  const form = within(screen.getByRole("dialog", { name: "Edit studio" }))
  const save = form.getByRole("button", { name: "Edit" })
  expect(form.getByLabelText("Ports")).toHaveValue("8888, 8080")
  expect(save).toBeDisabled()
  // A formatting-only edit parses to the same list and must not enable the button.
  fireEvent.change(form.getByLabelText("Ports"), { target: { value: "8888,8080" } })
  expect(save).toBeDisabled()
  fireEvent.change(form.getByLabelText("Ports"), { target: { value: "9000" } })
  expect(save).toBeEnabled()
  fireEvent.click(save)
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit studio" })).toBeNull())
  // An empty field clears every port.
  await chooseDevPodAction(drawer, "Edit")
  const clear = within(screen.getByRole("dialog", { name: "Edit studio" }))
  fireEvent.change(clear.getByLabelText("Ports"), { target: { value: "" } })
  fireEvent.click(clear.getByRole("button", { name: "Edit" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit studio" })).toBeNull())
  expect(fetch.mock.calls.filter(([path, init]) => path === studio && init?.method === "PATCH").map(([, init]) => init?.body))
    .toEqual([JSON.stringify({ ports: [9000] }), JSON.stringify({ ports: [] })])
})

test("the DevPod resize dialog warns that the flavor change restarts the pod", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  mockAPI(member, {
    ...devPodCatalog, [devPods]: [studioPod], [studio]: studioPod, [`${studio}/metrics`]: { name: "studio", pods: [] },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  await chooseDevPodAction(drawer, "Resize")
  const form = within(screen.getByRole("dialog", { name: "Resize studio" }))
  expect(await form.findByText("Changing the flavor restarts the DevPod.")).toBeVisible()
})

test("the DevPod edit dialog turns the runtime limit off", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  const pod = { ...studioPod, max_runtime_minutes: 480 }
  const fetch = mockAPI(member, {
    [devPods]: [pod], [studio]: pod, [`${studio}/metrics`]: { name: "studio", pods: [] },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  await chooseDevPodAction(drawer, "Edit")
  const form = within(screen.getByRole("dialog", { name: "Edit studio" }))
  await choose(form.getByLabelText("Max runtime"), "Off")
  expect(form.queryByLabelText("Max runtime (minutes)")).toBeNull()
  fireEvent.click(form.getByRole("button", { name: "Edit" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit studio" })).toBeNull())
  expect(fetch.mock.calls.filter(([path, init]) => path === studio && init?.method === "PATCH").map(([, init]) => init?.body))
    .toEqual([JSON.stringify({ max_runtime_minutes: -1 })])
})

test("DevPod list and drawer show lifecycle countdowns and stop reasons", async () => {
  const half = 30_000
  // Boundaries are avoided so the displayed minute cannot flip while the test runs.
  const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000 - half).toISOString()
  // Idle for 25 of 30 minutes; 474 of 600 runtime minutes used, leaving 2h 5m.
  const running = { ...studioPod, last_active_at: ago(25), max_runtime_minutes: 600, started_at: ago(474) }
  const expired = { ...studioPod, name: "lab", uid: "lab-old", status: "Stopped", stop_reason: "max_runtime" }
  const held = { ...studioPod, name: "hold", uid: "hold-old", status: "Stopped", stop_reason: "billing_hold" }
  mockAPI(member, {
    [devPods]: [held, expired, running], [studio]: running, [`${studio}/metrics`]: { name: "studio", pods: [] },
    [`${devPods}/lab`]: expired, [`${devPods}/lab/metrics`]: { name: "lab", pods: [] },
  })
  history.replaceState({}, "", "/workloads/devpods")
  render(<App />)
  const row = async (name: string) => (await screen.findByRole("link", { name })).closest("tr")!
  const active = await row("studio")
  expect(within(active).getByText(/^4m \d+s$/)).toBeVisible()
  expect(within(active).getByText("2h 5m")).toBeVisible()
  const lab = await row("lab")
  expect(within(lab).getByText("Max runtime")).toBeVisible()
  expect(within(lab).getAllByText("—")).toHaveLength(2)
  expect(within(await row("hold")).getByText("Billing hold")).toBeVisible()
  fireEvent.click(screen.getByRole("link", { name: "lab" }))
  const drawer = within(await screen.findByRole("dialog", { name: "lab" }))
  expect(await drawer.findByText("Max runtime")).toBeVisible()
  expect(drawer.getByText("Runtime left")).toBeVisible()
  expect(drawer.getAllByText("—")).toHaveLength(2)
})

test("Job drawer shows Pod usage and keeps a zero GPU sample visible", async () => {
  history.replaceState({}, "", "/workloads/jobs/train")
  const path = "/api/v1/jobs/train"
  mockAPI(member, {
    [path]: {
      name: "train", kind: "job", status: "Running", queue: "gpu",
      pods: [{ name: "train-pod", phase: "Running" }],
      admission: { admitted: true, cluster_queue: "research" },
    },
    [`${path}/metrics`]: {
      name: "train",
      pods: [{ pod: "train-pod", status: "available", sample: {
        source: "prometheus", sampled_at: "2026-12-03T00:00:00Z",
        cpu_millicores: 250, memory_bytes: 536870912, gpu_utilization_percent: 0,
      } }],
    },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "train" }))
  const metrics = within(await drawer.findByRole("region", { name: "Pod resource usage" }))
  for (const value of ["train-pod", "0.25 cores", "512 MiB", "0%"]) {
    expect(await metrics.findByText(value)).toBeVisible()
  }
  for (const value of ["gpu", "Kueue admission", "Admitted", "research"]) {
    expect(drawer.getByText(value)).toBeVisible()
  }
})

test.each([
  {
    status: "Queued", pods: [], metrics: [],
    admission: { admitted: false, reason: "Pending", message: "Waiting for quota" },
    details: ["Not admitted", /Waiting for quota/, "No pods"], sampling: "No metric samples", action: "Cancel job",
  },
  {
    status: "Failed", pods: [{ name: "distributed-worker", phase: "Failed", replica: "1", reason: "OOMKilled", exit_code: 137 }],
    metrics: [{ pod: "distributed-worker", status: "unavailable" }],
    details: [/OOMKilled · Exit code 137/], sampling: "No sample available", action: "Delete job",
  },
  {
    status: "Succeeded", pods: [{ name: "distributed-worker", phase: "Succeeded", reason: "Completed", exit_code: 0 }],
    metrics: [{ pod: "distributed-worker", status: "disabled" }],
    details: ["Completed · Exit code 0"], sampling: "Metrics collection disabled", action: "Delete job",
  },
])("Job drawer shows $status diagnostics and sampling status", async ({ status, pods, admission, metrics, details, sampling, action }) => {
  history.replaceState({}, "", "/workloads/jobs/distributed")
  const path = "/api/v1/jobs/distributed"
  mockAPI(member, {
    [path]: { name: "distributed", uid: "distributed-uid", kind: "job", queue: "training", status, pods, admission },
    [`${path}/metrics`]: { name: "distributed", pods: metrics },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "distributed" }))
  expect(await drawer.findAllByText(status)).not.toHaveLength(0)
  for (const value of details) expect(drawer.getByText(value)).toBeVisible()
  expect(await drawer.findByText(sampling)).toBeVisible()
  const actions = drawer.getByRole("button", { name: "Job actions" })
  expect(actions).toBeEnabled()
  expect(drawer.getByRole("tablist", { name: "Job details" }).parentElement).toContainElement(actions)
  expect(drawer.getByRole("tabpanel", { name: "Overview" })).not.toContainElement(actions)
  fireEvent.keyDown(actions, { key: "Enter" })
  const menu = await screen.findByRole("menu")
  expect(within(menu).getByRole("menuitem", { name: action })).not.toHaveAttribute("aria-disabled", "true")
})

test.each([undefined, "2026-12-03T00:00:00Z"])("cancelling a Job hides only the removed UID with created_at %s", async (created_at) => {
  history.replaceState({}, "", "/workloads")
  const base = "/api/v1/jobs"
  const job = { name: "train", uid: "train-old", kind: "job", status: "Running", pods: [], created_at }
  let jobs = [job]
  function remove() {
    jobs = [job, { ...job, name: "next-job", uid: "next-job" }]
    return new Response(null, { status: 204 })
  }
  const fetch = mockAPI(member, {
    [base]: () => Response.json(jobs),
    [`${base}/train`]: job,
    [`${base}/train?uid=train-old`]: remove,
    [`${base}/train/metrics`]: { name: "train", pods: [] },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await chooseJobAction("Cancel job")
  const confirmation = await screen.findByRole("dialog", { name: "Cancel job?" })
  expect(within(confirmation).getByText(/This also deletes/)).toBeVisible()
  expect(fetch.mock.calls.some(([, init]) => init?.method === "DELETE")).toBe(false)
  fireEvent.click(within(confirmation).getByRole("button", { name: "Cancel job" }))
  await expectToast("Job cancelled.")
  expect(await screen.findByRole("link", { name: "next-job" })).toBeVisible()
  expect(screen.queryByRole("link", { name: "train" })).toBeNull()
  expect(location.pathname).toBe("/workloads")
  jobs = [{ ...job, uid: "train-new" }]
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  expect(await screen.findByRole("link", { name: "train" })).toBeVisible()
  expect(fetch).toHaveBeenCalledWith(`${base}/train?uid=train-old`, expect.objectContaining({ method: "DELETE" }))
})

test("deleting a completed job from a direct link reports failure and supports retry", async () => {
  history.replaceState({}, "", "/workloads/jobs/distributed")
  const base = "/api/v1/jobs"
  const job = { name: "distributed", uid: "set-old", kind: "job", status: "Succeeded", pods: [] }
  let jobs = [job]
  let attempts = 0
  function remove() {
    if (++attempts === 1) return Response.json({ error: { message: "Deletion failed" } }, { status: 500 })
    jobs = []
    return new Response(null, { status: 204 })
  }
  mockAPI(member, {
    [base]: () => Response.json(jobs),
    [`${base}/distributed`]: job,
    [`${base}/distributed?uid=set-old`]: remove,
    [`${base}/distributed/metrics`]: { name: "distributed", pods: [] },
  })
  render(<App />)
  await chooseJobAction("Delete job")
  const confirmation = within(await screen.findByRole("dialog", { name: "Delete job?" }))
  fireEvent.click(confirmation.getByRole("button", { name: "Delete job" }))
  expect(await confirmation.findByRole("alert")).toHaveTextContent("Deletion failed")
  expect(location.pathname).toBe("/workloads/jobs/distributed")
  fireEvent.click(confirmation.getByRole("button", { name: "Delete job" }))
  await expectToast("Job deleted.")
  expect(await screen.findByText("No jobs")).toBeVisible()
  expect(location.pathname).toBe("/workloads/jobs")
})

test("revisiting a removed job waits for fresh details, metrics and logs", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const base = "/api/v1/jobs"
  const path = `${base}/distributed`
  const oldJob = { name: "distributed", uid: "old", kind: "job", status: "Succeeded", pods: [], queue: "previous-queue" }
  const newJob = { ...oldJob, uid: "new", status: "Running", queue: "current-queue" }
  let current = oldJob
  let metrics = { name: "distributed", pods: [{ pod: "previous-pod", status: "unavailable" }] }
  let logs = "previous logs"
  let detailPending: Promise<Response> | undefined
  let metricsPending: Promise<Response> | undefined
  let logsPending: Promise<Response> | undefined
  const fetch = mockAPI(member, {
    [base]: () => Response.json([current]),
    [path]: () => detailPending ?? Response.json(current),
    [`${path}?uid=old`]: remove,
    [`${path}/metrics`]: () => metricsPending ?? Response.json(metrics),
    [`${path}/logs?tail_lines=100`]: () => logsPending ?? new Response(logs),
  })
  function remove() {
    current = newJob
    metrics = { name: "distributed", pods: [{ pod: "current-pod", status: "unavailable" }] }
    logs = "current logs"
    return new Response(null, { status: 204 })
  }
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "distributed" }))
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  expect(await screen.findByText("previous logs")).toBeVisible()
  expect(await screen.findByText("previous-pod")).toBeVisible()
  await chooseJobAction("Delete job")
  const confirmation = within(await screen.findByRole("dialog", { name: "Delete job?" }))
  fireEvent.click(confirmation.getByRole("button", { name: "Delete job" }))
  await expectToast("Job deleted.")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  await screen.findByRole("row", { name: /distributed.*Running/ })

  let finishDetail!: (response: Response) => void
  let finishMetrics!: (response: Response) => void
  let finishLogs!: (response: Response) => void
  detailPending = new Promise((resolve) => { finishDetail = resolve })
  metricsPending = new Promise((resolve) => { finishMetrics = resolve })
  logsPending = new Promise((resolve) => { finishLogs = resolve })
  fireEvent.click(screen.getByRole("link", { name: "distributed" }))
  const drawer = within(await screen.findByRole("dialog", { name: "distributed" }))
  expect(drawer.queryByText("previous-queue")).toBeNull()
  expect(drawer.queryByRole("button", { name: "Job actions" })).toBeNull()
  finishDetail(Response.json(newJob))
  expect(await drawer.findByText("current-queue")).toBeVisible()
  expect(drawer.queryByText("previous-pod")).toBeNull()
  fireEvent.click(drawer.getByRole("button", { name: "Load logs" }))
  expect(drawer.queryByText("previous logs")).toBeNull()
  finishMetrics(Response.json(metrics))
  finishLogs(new Response(logs))
  expect(await drawer.findByText("current-pod")).toBeVisible()
  expect(await drawer.findByText("current logs")).toBeVisible()
  expect(fetch.mock.calls.filter(([, init]) => init?.method === "DELETE")).toHaveLength(1)
})

test("a cancelled Job stays hidden if the drawer closes before DELETE completes", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const base = "/api/v1/jobs"
  const job = { name: "train", uid: "old", kind: "job", status: "Running", pods: [] }
  let jobs = [job]
  let finishRemoval!: (response: Response) => void
  const pending = new Promise<Response>((resolve) => { finishRemoval = resolve })
  const fetch = mockAPI(member, {
    [base]: () => Response.json(jobs),
    [`${base}/train`]: job,
    [`${base}/train?uid=old`]: () => pending,
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await chooseJobAction("Cancel job")
  const confirmation = within(await screen.findByRole("dialog", { name: "Cancel job?" }))
  fireEvent.click(confirmation.getByRole("button", { name: "Cancel job" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith(`${base}/train?uid=old`, expect.objectContaining({ method: "DELETE" })))
  history.back()
  expect(await screen.findByRole("link", { name: "train" })).toBeVisible()
  jobs = [job, { ...job, name: "next-job", uid: "next" }]
  finishRemoval(new Response(null, { status: 204 }))
  expect(await screen.findByRole("link", { name: "next-job" })).toBeVisible()
  expect(screen.queryByRole("link", { name: "train" })).toBeNull()
  expect(location.pathname).toBe("/workloads/jobs")
})

test("a Job confirmation cannot submit during detail revalidation", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const base = "/api/v1/jobs"
  const path = `${base}/train`
  const job = { name: "train", uid: "old", kind: "job", status: "Running", pods: [] }
  let pending: Promise<Response> | undefined
  const fetch = mockAPI(member, {
    [base]: [job],
    [path]: () => pending ?? Response.json(job),
  })
  render(<App />)
  const link = await screen.findByRole("link", { name: "train" })
  const refresh = screen.getAllByRole("button", { name: "Refresh" })[0]
  fireEvent.click(link)
  await chooseJobAction("Cancel job")
  const confirmation = within(await screen.findByRole("dialog", { name: "Cancel job?" }))
  const submit = confirmation.getByRole("button", { name: "Cancel job" })
  let finishRefresh!: (response: Response) => void
  pending = new Promise((resolve) => { finishRefresh = resolve })
  fireEvent.click(refresh)
  await waitFor(() => expect(submit).toBeDisabled())
  fireEvent.click(submit)
  expect(fetch.mock.calls.some(([, init]) => init?.method === "DELETE")).toBe(false)
  finishRefresh(Response.json({ ...job, uid: "new", status: "Succeeded" }))
  expect(await screen.findByText("Job instance changed")).toBeVisible()
  expect(screen.queryByRole("dialog", { name: "Cancel job?" })).toBeNull()
})

test("workload tabs and selection follow browser history and closing returns to the originating list", async () => {
  history.replaceState({}, "", "/workloads")
  mockAPI(member, {
    "/api/v1/devpods": [{ name: "workspace", status: "Running" }],
    "/api/v1/devpods/workspace": { name: "workspace", status: "Running", image: "heph/pytorch" },
    "/api/v1/workflows": [{ name: "pipeline", status: "Succeeded" }],
  })
  render(<App />)
  fireEvent.keyDown(await screen.findByRole("tab", { name: "DevPods" }), { key: "Enter" })
  expect(location.pathname).toBe("/workloads/devpods")
  const rowLink = await screen.findByRole("link", { name: "workspace" })
  fireEvent.click(rowLink)
  expect(await screen.findByRole("dialog", { name: "workspace" })).toBeVisible()
  expect(rowLink).toHaveAttribute("aria-current", "true")
  expect(location.pathname).toBe("/workloads/devpods/workspace")
  history.back()
  // The URL changes before React Router renders the traversal.
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads/devpods")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
  expect(await screen.findByRole("tabpanel", { name: "DevPods" })).toBeVisible()
  history.forward()
  expect(await screen.findByRole("dialog", { name: "workspace" })).toBeVisible()

  fireEvent.keyDown(document.activeElement!, { key: "Escape" })
  await waitFor(() => expect(location.pathname).toBe("/workloads/devpods"))
  expect(await screen.findByRole("tabpanel", { name: "DevPods" })).toBeVisible()
  expect(location.pathname).toBe("/workloads/devpods")
  await waitFor(() => expect(rowLink).toHaveFocus())
  expect(rowLink).not.toHaveAttribute("aria-current")
  fireEvent.mouseDown(screen.getByRole("tab", { name: "Workflows" }), { button: 0 })
  expect(await screen.findByRole("link", { name: "pipeline" })).toBeVisible()
  expect(screen.queryByRole("link", { name: "workspace" })).toBeNull()
  history.back()
  expect(await screen.findByRole("link", { name: "workspace" })).toBeVisible()
  expect(screen.queryByRole("dialog")).toBeNull()
  history.forward()
  expect(await screen.findByRole("tabpanel", { name: "Workflows" })).toBeVisible()
})

test("an administrator can reload a workflow deep link and close it to its list", async () => {
  history.replaceState({}, "", "/workloads/workflows/pipeline")
  mockAPI(admin, {
    "/api/v1/workflows": [{ name: "pipeline", status: "Succeeded" }],
    "/api/v1/workflows/pipeline": { name: "pipeline", status: "Succeeded" },
  })
  const first = render(<App />)
  expect(await screen.findByRole("dialog", { name: "pipeline" })).toBeVisible()
  first.unmount()
  render(<App />)
  const drawer = await screen.findByRole("dialog", { name: "pipeline" })
  fireEvent.click(within(drawer).getByRole("button", { name: "Close" }))
  const panel = await screen.findByRole("tabpanel", { name: "Workflows" })
  expect(await within(panel).findByRole("link", { name: "pipeline" })).toBeVisible()
  expect(within(panel).getByRole("columnheader", { name: /Nodes/ })).toBeVisible()
  expect(within(panel).getByRole("columnheader", { name: /Created/ })).toBeVisible()
  expect(location.pathname).toBe("/workloads/workflows")
  expect(screen.queryByRole("dialog")).toBeNull()
})

test("a reload keeps a drawer whose history state names the group it was opened under", async () => {
  mockAPI(member, {
    "/api/v1/devpods": [{ name: "workspace", status: "Running" }],
    "/api/v1/devpods/workspace": { name: "workspace", status: "Running", image: "heph/pytorch" },
  })
  history.replaceState({}, "", "/workloads/devpods")
  const opened = render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "workspace" }))
  await screen.findByRole("dialog", { name: "workspace" })
  opened.unmount()
  // The browser restores the history state; the dashboard reads the group again.
  render(<App />)
  expect(await screen.findByRole("button", { name: "Group Lab" })).toBeVisible()
  expect(location.pathname).toBe("/workloads/devpods/workspace")
  expect(screen.getByRole("dialog", { name: "workspace" })).toBeVisible()
})

const workflowPath = "/api/v1/workflows/pipeline"
const pipeline = {
  name: "pipeline", status: "Running", nodes: [
    { id: "pipeline", name: "pipeline", display_name: "Pipeline DAG", type: "DAG", phase: "Running" },
    { id: "pipeline-compile", name: "pipeline.compile", display_name: "compile", type: "Pod", phase: "Succeeded", pod_name: "compile-pod" },
    { id: "pipeline-report", name: "pipeline.report", display_name: "report", type: "Pod", phase: "Pending", pod_name: "report-pod" },
  ],
}

test("workflow node logs isolate late responses and refresh the selected node", async () => {
  history.replaceState({}, "", "/workloads/workflows/pipeline")
  const compileLogs = `${workflowPath}/logs?node=pipeline-compile&tail_lines=100`
  const reportLogs = `${workflowPath}/logs?node=pipeline-report&tail_lines=100`
  let finishCompile!: (response: Response) => void
  let compileSignal: AbortSignal | null | undefined
  let reportReads = 0
  let nodes = pipeline.nodes
  const fetch = mockAPI(member, {
    "/api/v1/workflows": [pipeline],
    [workflowPath]: () => Response.json({ ...pipeline, nodes }),
    [compileLogs]: (init: RequestInit) => {
      compileSignal = init.signal
      return new Promise<Response>((resolve) => { finishCompile = resolve })
    },
    [reportLogs]: () => {
      reportReads++
      if (reportReads === 1) return new Response("")
      if (reportReads === 2) return Response.json({ error: { message: "Report pod logs unavailable" } }, { status: 404 })
      return new Response("report output")
    },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  const compile = await drawer.findByRole("button", { name: "compile" })
  const report = drawer.getByRole("button", { name: "report" })
  expect(drawer.getByText("Pipeline DAG")).toBeVisible()
  expect(drawer.getByText("No pod logs")).toBeVisible()
  expect(drawer.getByText("Succeeded")).toBeVisible()
  expect(drawer.getByText("Pending")).toBeVisible()

  fireEvent.click(compile)
  await waitFor(() => expect(fetch).toHaveBeenCalledWith(compileLogs, expect.anything()))
  fireEvent.click(report)
  expect(report).toHaveAttribute("aria-pressed", "true")
  expect(compileSignal?.aborted).toBe(true)
  expect(await drawer.findByText("No log output")).toBeVisible()
  await act(async () => finishCompile(new Response("stale compile output")))
  expect(drawer.queryByText("stale compile output")).toBeNull()

  fireEvent.click(drawer.getByRole("button", { name: "Refresh logs" }))
  expect(await drawer.findByRole("alert")).toHaveTextContent("Report pod logs unavailable")
  fireEvent.click(drawer.getByRole("button", { name: "Refresh logs" }))
  expect(await drawer.findByText("report output")).toBeVisible()
  expect(fetch.mock.calls.map(([path]) => path).filter((path) => String(path).includes("/logs")))
    .toEqual([compileLogs, reportLogs, reportLogs, reportLogs])

  fireEvent.click(compile)
  expect(drawer.queryByText("report output")).toBeNull()
  await waitFor(() => expect(fetch.mock.calls.filter(([path]) => path === compileLogs)).toHaveLength(2))
  await act(async () => finishCompile(new Response("compile output")))
  expect(await drawer.findByText("compile output")).toBeVisible()

  nodes = nodes.map((node) => node.id === "pipeline-compile" ? { ...node, pod_name: undefined } : node)
  act(() => streams[0].dispatchEvent(new MessageEvent("workflow.succeeded", { data: '{"resource_name":"pipeline"}' })))
  await waitFor(() => expect(drawer.queryByRole("button", { name: "compile" })).toBeNull())
  expect(drawer.queryByLabelText("Log tail")).toBeNull()
  expect(drawer.getByRole("button", { name: "Load logs" })).toBeVisible()
})

test.each(["Terminate", "Delete"] as const)("workflow %s confirms, shows API errors and refreshes on success", async (action) => {
  history.replaceState({}, "", "/workloads/workflows/pipeline")
  const terminating = action === "Terminate"
  const operation = terminating ? `${workflowPath}/terminate` : workflowPath
  const method = terminating ? "POST" : "DELETE"
  let attempts = 0
  let changed = false
  const updated = { ...pipeline, status: "Failed", nodes: pipeline.nodes.map((node) => ({ ...node, phase: "Failed" })) }
  const error = `${action} conflict`
  const apply = () => {
    if (++attempts === 1) return Response.json({ error: { message: error } }, { status: 409 })
    changed = true
    return new Response(null, { status: 204 })
  }
  const fetch = mockAPI(member, {
    "/api/v1/workflows": () => Response.json(changed ? (terminating ? [updated] : []) : [pipeline]),
    [workflowPath]: (init: RequestInit) => init.method === "DELETE" ? apply() : Response.json(changed ? updated : pipeline),
    [`${workflowPath}/terminate`]: apply,
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  const trigger = await drawer.findByRole("button", { name: "Workflow actions" })
  const selectAction = async () => {
    fireEvent.keyDown(trigger, { key: "Enter" })
    fireEvent.click(await screen.findByRole("menuitem", { name: action }))
  }
  await selectAction()
  let dialog = within(await screen.findByRole("dialog", { name: `${action} pipeline?` }))
  fireEvent.click(dialog.getByRole("button", { name: "Cancel" }))
  expect(attempts).toBe(0)
  await waitFor(() => expect(trigger).toHaveFocus())

  await selectAction()
  dialog = within(await screen.findByRole("dialog", { name: `${action} pipeline?` }))
  fireEvent.click(dialog.getByRole("button", { name: action }))
  expect(await dialog.findByRole("alert")).toHaveTextContent(error)
  fireEvent.click(dialog.getByRole("button", { name: action }))
  if (terminating) {
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Terminate pipeline?" })).toBeNull())
    fireEvent.keyDown(trigger, { key: "Enter" })
    expect(await screen.findByRole("menuitem", { name: "Terminate" })).toHaveAttribute("aria-disabled", "true")
    expect(screen.getByRole("menuitem", { name: "Delete" })).not.toHaveAttribute("aria-disabled")
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" })
    expect(drawer.getAllByText("Failed")).toHaveLength(4)
    fireEvent.click(drawer.getByRole("button", { name: "Close" }))
    const row = within(await screen.findByRole("row", { name: /^pipeline Failed\b/ }))
    expect(row.getByText("Failed")).toBeVisible()
  } else {
    expect(await screen.findByText("No workflows")).toBeVisible()
    await waitFor(() => {
      expect(location.pathname).toBe("/workloads/workflows")
      expect(screen.queryByRole("dialog")).toBeNull()
    })
  }
  expect(fetch.mock.calls.filter(([path, init]) => path === operation && init?.method === method)).toHaveLength(2)
})

// Terminate converges on its own: the drawer polls the workflow until a terminal phase lands,
// instead of waiting for the event stream.
test("the workflow drawer polls after termination until the phase is terminal", async () => {
  history.replaceState({}, "", "/workloads/workflows/pipeline")
  let terminated = false
  let polls = 0
  const draining = { ...pipeline, status: "Terminating" }
  const drained = { ...pipeline, status: "Failed", nodes: pipeline.nodes.map((node) => ({ ...node, phase: "Failed" })) }
  const fetch = mockAPI(member, {
    [workflowPath]: () => {
      if (!terminated) return Response.json(pipeline)
      polls++
      return Response.json(polls >= 2 ? drained : draining)
    },
    "/api/v1/workflows": () => Response.json(terminated ? [polls >= 2 ? drained : draining] : [pipeline]),
    [`${workflowPath}/terminate`]: () => {
      terminated = true
      return new Response(null, { status: 204 })
    },
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  const trigger = await drawer.findByRole("button", { name: "Workflow actions" })
  fireEvent.keyDown(trigger, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Terminate" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Terminate pipeline?" }))
  fireEvent.click(dialog.getByRole("button", { name: "Terminate" }))

  // The status shows Terminating right away, then the drawer's own polling lands Failed
  // without any further user action and without a reload. Four badges read Failed once the
  // drained state lands (the status and three node phases), so the wait matches all of them.
  await drawer.findByText("Terminating")
  const readsBefore = fetch.mock.calls.filter(([path]) => path === workflowPath).length
  // The drawer polls and the mock answers Failed on the second poll, so the wait needs more
  // than its 1 s default.
  await waitFor(() => expect(drawer.getAllByText("Failed").length).toBeGreaterThan(0), { timeout: 5000 })
  expect(fetch.mock.calls.filter(([path]) => path === workflowPath).length).toBeGreaterThan(readsBefore)
  expect(polls).toBeGreaterThan(0)
}, 15000)

// An empty Workflows tab offers Submit Workflow from the empty state: submitting the first
// workflow from it posts the manifest and lands on the new workflow's drawer.
test("the empty Workflows tab submits the first workflow", async () => {
  history.replaceState({}, "", "/workloads/workflows")
  let posted: string | undefined
  const fetch = mockAPI(member, {
    "/api/v1/workflows": (init: RequestInit) => {
      if (init.method === "POST") {
        posted = String(init.body)
        return Response.json({ name: "first", status: "Pending", nodes: [] }, { status: 201 })
      }
      return posted ? Response.json([{ name: "first", status: "Pending" }]) : Response.json([])
    },
    "GET /api/v1/workflows/first": () => Response.json({ name: "first", status: "Pending", nodes: [] }),
  })
  render(<App />)
  expect(await screen.findByText("No workflows")).toBeVisible()
  // Scope to the empty state's cell: the toolbar's hidden copy of the trigger would satisfy an
  // unscoped lookup even without the empty-state button, which is the defect this test guards.
  const emptyCell = screen.getByText("No workflows").closest("td")!
  fireEvent.click(within(emptyCell).getByRole("button", { name: "Submit Workflow" }))
  fireEvent.change(await screen.findByLabelText("Manifest YAML"), {
    target: { value: "apiVersion: argoproj.io/v1alpha1\nentrypoint: main\n" },
  })
  fireEvent.click(screen.getByRole("button", { name: "Submit workflow" }))
  await waitFor(() => expect(posted).toContain("entrypoint: main"))
  expect(await screen.findByRole("dialog", { name: "first" })).toBeVisible()
})

test("workflow deletion removes the row despite a failed refresh and allows a same-name replacement", async () => {
  history.replaceState({}, "", "/workloads/workflows")
  const survivor = { name: "another-pipeline", status: "Running" }
  let deleted = false
  let replacementReady = false
  let reads = 0
  let staleSignal: AbortSignal | null | undefined
  let finishStale!: (response: Response) => void
  mockAPI(member, {
    "/api/v1/workflows": (init: RequestInit) => {
      reads++
      if (reads === 1) return Response.json([pipeline, survivor])
      if (!deleted) {
        staleSignal = init.signal
        return new Promise<Response>((resolve) => { finishStale = resolve })
      }
      if (replacementReady) return Response.json([{ ...pipeline, status: "Pending" }, survivor])
      return Response.json({ error: { message: "Workflow inventory unavailable" } }, { status: 500 })
    },
    [workflowPath]: (init: RequestInit) => {
      if (init.method === "DELETE") {
        deleted = true
        return new Response(null, { status: 204 })
      }
      return Response.json(pipeline)
    },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "pipeline" }))
  const drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  fireEvent.keyDown(await drawer.findByRole("button", { name: "Workflow actions" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }))
  const confirmation = within(await screen.findByRole("dialog", { name: "Delete pipeline?" }))
  const refreshInventory = () => act(() => streams[0].dispatchEvent(new MessageEvent("workflow.succeeded", {
    data: '{"resource_name":"another-pipeline"}',
  })))
  refreshInventory()
  await waitFor(() => expect(staleSignal).toBeDefined())
  fireEvent.click(confirmation.getByRole("button", { name: "Delete" }))

  expect(await screen.findByRole("alert")).toHaveTextContent("Workflow inventory unavailable")
  expect(staleSignal?.aborted).toBe(true)
  await act(async () => finishStale(Response.json([pipeline, survivor])))
  expect(screen.getByRole("link", { name: survivor.name })).toBeVisible()
  expect(screen.queryByRole("link", { name: "pipeline" })).toBeNull()

  replacementReady = true
  refreshInventory()
  expect(await screen.findByRole("row", { name: /^pipeline Pending\b/ })).toBeVisible()
  expect(screen.queryByRole("alert")).toBeNull()
})

test("workflow deletion clears cached detail and logs before reopening a reused name", async () => {
  history.replaceState({}, "", "/workloads/workflows")
  const logs = `${workflowPath}/logs?node=pipeline-compile&tail_lines=100`
  let deleted = false
  let reopening = false
  let finishDetail!: (response: Response) => void
  let finishLogs!: (response: Response) => void
  mockAPI(member, {
    "/api/v1/workflows": () => Response.json(deleted ? [] : [pipeline]),
    [workflowPath]: (init: RequestInit) => {
      if (init.method === "DELETE") {
        deleted = true
        return new Response(null, { status: 204 })
      }
      if (reopening) return new Promise<Response>((resolve) => { finishDetail = resolve })
      return deleted ? new Response(null, { status: 404 }) : Response.json(pipeline)
    },
    [logs]: () => deleted ? new Promise<Response>((resolve) => { finishLogs = resolve }) : new Response("deleted workflow logs"),
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "pipeline" }))
  let drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  fireEvent.click(await drawer.findByRole("button", { name: "compile" }))
  expect(await drawer.findByText("deleted workflow logs")).toBeVisible()
  fireEvent.keyDown(drawer.getByRole("button", { name: "Workflow actions" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }))
  const confirmation = within(await screen.findByRole("dialog", { name: "Delete pipeline?" }))
  fireEvent.click(confirmation.getByRole("button", { name: "Delete" }))
  expect(await screen.findByText("No workflows")).toBeVisible()
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads/workflows")
    expect(screen.queryByRole("dialog")).toBeNull()
  })

  reopening = true
  history.forward()
  drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  expect(drawer.queryByText("Pipeline DAG")).toBeNull()
  await waitFor(() => expect(finishDetail).toBeDefined())
  await act(async () => finishDetail(Response.json(pipeline)))
  fireEvent.click(await drawer.findByRole("button", { name: "compile" }))
  expect(drawer.queryByText("deleted workflow logs")).toBeNull()
  await waitFor(() => expect(finishLogs).toBeDefined())
  await act(async () => finishLogs(new Response("new workflow logs")))
  expect(await drawer.findByText("new workflow logs")).toBeVisible()
})

test.each(["/workloads/invalid", "/workloads/jobs/invalid%2Fname"])("invalid workload route %s opens the default list", async (path) => {
  history.replaceState({}, "", path)
  const fetch = mockAPI(member)
  render(<App />)
  expect(await screen.findByRole("tabpanel", { name: "Jobs" })).toBeVisible()
  expect(location.pathname).toBe("/workloads")
  expect(screen.queryByRole("dialog")).toBeNull()
  // Only the default list loads; the group reads belong to the dashboard around it.
  const requested = fetch.mock.calls.map(([url]) => String(url)).filter((url) => !/^\/api\/v1\/(groups|billing)/.test(url))
  expect(requested).toEqual(["/api/v1/me", scoped("/api/v1/jobs?history=true&limit=51")])
})

test("workload logs refresh the selected tail and copy cleaned text", async () => {
  history.replaceState({}, "", "/workloads/jobs/training")
  const path = "/api/v1/jobs/training"
  const writeText = vi.fn(async (_text: string) => {})
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  const read500 = vi.fn()
    .mockImplementationOnce(() => new Response("first \u009d0;terminal title\u009c500-line tail\n"))
    .mockImplementationOnce(() => new Response("\x1b[32mready\x1b[0m\n\x1b]8;;https://example.com/(run)\x1b\\report\x1b]8;;\x1b\\\n"))
  const fetch = mockAPI(member, {
    [path]: { name: "training", status: "Running" },
    [`${path}/logs?tail_lines=100`]: new Response("first 100-line tail\n"),
    [`${path}/logs?tail_lines=500`]: read500,
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  expect(await screen.findByText("first 100-line tail")).toBeVisible()
  const lines = screen.getByRole("combobox", { name: "Tail lines" })
  fireEvent.keyDown(lines, { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "500 lines" }))
  expect(await screen.findByText("first 500-line tail")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Refresh logs" }))
  await waitFor(() => expect(screen.getByLabelText("Log tail").textContent).toBe("ready\nreport\n"))
  expect(fetch.mock.calls.map(([url]) => url).filter((url) => String(url).includes("/logs?"))).toEqual([
    `${path}/logs?tail_lines=100`, `${path}/logs?tail_lines=500`, `${path}/logs?tail_lines=500`,
  ])
  fireEvent.click(screen.getByRole("button", { name: "Copy logs" }))
  await expectToast("Logs copied")
  expect(writeText).toHaveBeenCalledExactlyOnceWith("ready\nreport\n")
})

test("workload logs abort requests when the tail selection or detail changes", async () => {
  history.replaceState({}, "", "/workloads/jobs/training")
  const oldPath = "/api/v1/jobs/training"
  const newPath = "/api/v1/jobs/evaluation"
  const requests: { signal: AbortSignal; finish: (response: Response) => void }[] = []
  const pending = (init: RequestInit) => new Promise<Response>((finish) => {
    requests.push({ signal: init.signal!, finish })
  })
  mockAPI(member, {
    [oldPath]: { name: "training", status: "Running" },
    [newPath]: { name: "evaluation", status: "Running" },
    [`${oldPath}/logs?tail_lines=100`]: pending,
    [`${oldPath}/logs?tail_lines=500`]: pending,
    [`${newPath}/logs?tail_lines=100`]: new Response("evaluation output"),
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  expect(within(screen.getByRole("dialog")).getByText("Loading…")).toBeVisible()
  expect(screen.getByRole("button", { name: "Copy logs" })).toBeDisabled()
  await waitFor(() => expect(requests).toHaveLength(1))
  fireEvent.keyDown(screen.getByRole("combobox", { name: "Tail lines" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "500 lines" }))
  await waitFor(() => expect(requests).toHaveLength(2))
  expect(requests[0].signal.aborted).toBe(true)

  history.pushState({}, "", "/workloads/jobs/evaluation")
  window.dispatchEvent(new PopStateEvent("popstate"))
  const drawer = await screen.findByRole("dialog", { name: "evaluation" })
  fireEvent.click(await within(drawer).findByRole("button", { name: "Load logs" }))
  expect(requests[1].signal.aborted).toBe(true)
  requests[0].finish(new Response("stale 100-line tail"))
  requests[1].finish(new Response("stale 500-line tail"))
  expect(await within(drawer).findByText("evaluation output")).toBeVisible()
  expect(within(drawer).queryByText(/stale .* tail/)).toBeNull()
})

test("workload logs retain the workflow node when the tail changes", async () => {
  const endpoint = "/api/v1/workflows/pipeline/logs?node=compile%2Btest%26report"
  const fetch = mockAPI(member, {
    [`${endpoint}&tail_lines=100`]: new Response("default node tail"),
    [`${endpoint}&tail_lines=1000`]: new Response("longer node tail"),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><WorkloadLogs endpoint={endpoint} /></QueryClientProvider>)
  fireEvent.click(screen.getByRole("button", { name: "Load logs" }))
  expect(await screen.findByText("default node tail")).toBeVisible()
  fireEvent.keyDown(screen.getByRole("combobox", { name: "Tail lines" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "1000 lines" }))
  expect(await screen.findByText("longer node tail")).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([`${endpoint}&tail_lines=100`, `${endpoint}&tail_lines=1000`])
})

test.each([
  { boundary: "UTF-8 character", sequence: "\u{1f30d}", keptBytes: 2 },
  { boundary: "CSI parameters", sequence: "\x1b[38;5;196m", keptBytes: 7 },
  { boundary: "C1 CSI parameters", sequence: "\u009b38;5;196m", keptBytes: 7 },
  { boundary: "OSC terminator", sequence: "\x1b]0;title\x1b\\", keptBytes: 10 },
  { boundary: "C1 OSC payload", sequence: "\u009d0;title\u009c", keptBytes: 8 },
])("oversized workload logs drop a partial $boundary before display and copy", async ({ sequence, keptBytes }) => {
  history.replaceState({}, "", "/workloads/jobs/training")
  const limit = 256 * 1024
  const prefix = "a".repeat(limit - keptBytes - 6)
  const expected = prefix + "\u00e9"
  const bytes = new TextEncoder().encode("\x1b[0m" + expected + sequence + "discarded")
  const chunkBoundary = limit - keptBytes - 1
  const writeText = vi.fn(async (_text: string) => {})
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  const cancel = vi.fn()
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(bytes.subarray(0, chunkBoundary))
      controller.enqueue(bytes.subarray(chunkBoundary))
    },
    cancel,
  })
  const logs = "/api/v1/jobs/training/logs?tail_lines=100"
  const logPath = "/workspace/runs/training/123/logs/training-pod.log"
  const fetch = mockAPI(member, {
    "/api/v1/jobs/training": { name: "training", status: "Failed", pods: [{ name: "training-pod", phase: "Failed", log_path: logPath }] },
    [logs]: new Response(stream, { headers: { "X-Heph-Log-Snapshot-Truncated": "true" } }),
  })
  render(<App />)
  const load = await screen.findByRole("button", { name: "Load logs" })
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain(logs)
  fireEvent.click(load)
  expect(await screen.findByText("Log output truncated at 256 KiB.")).toBeVisible()
  expect(screen.getByText("Archived log snapshot truncated at 256 KiB per container.")).toBeVisible()
  const displayed = screen.getByLabelText("Log tail").textContent!
  expect(displayed.slice(prefix.length)).toBe("\u00e9")
  expect(displayed).toBe(expected)
  expect(cancel).toHaveBeenCalledOnce()
  fireEvent.click(screen.getByRole("button", { name: "Copy logs" }))
  await expectToast("Logs copied")
  expect(writeText).toHaveBeenCalledExactlyOnceWith(expected)
  fireEvent.click(screen.getByRole("button", { name: "Copy log path for training-pod" }))
  await expectToast("Path copied")
  expect(writeText).toHaveBeenLastCalledWith(logPath)
})

test.each([
  { me: member, path: "/workloads/jobs/missing" },
  { me: admin, path: "/workloads/jobs/missing" },
  { me: admin, path: "/workloads/jobs/missing/" },
])("$me.role workload links open details directly from $path without fetching logs", async ({ me, path }) => {
  history.replaceState({}, "", path + "?from=bookmark")
  const fetch = mockAPI(me, {
    "/api/v1/jobs/missing": Response.json({ message: "Job not found" }, { status: 404 }),
  })
  render(<App />)
  expect(await screen.findByText("Job not found")).toBeVisible()
  expect(location.pathname + location.search).toBe(path + "?from=bookmark")
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/jobs/missing/logs?tail_lines=100")
})

test("Workloads rejects a replacement job opened from a stale row", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const fetch = mockAPI(member, {
    "/api/v1/jobs": [{ name: "train", uid: "old", status: "Running" }],
    "GET /api/v1/jobs/train?uid=old": { name: "train", uid: "new", status: "Running" },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  expect(await screen.findByText("Job instance changed")).toBeVisible()
  expect(screen.queryByRole("button", { name: "Job actions" })).toBeNull()
  expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/jobs/train?uid=old")
})

test("Workloads closes old job logs and actions when switching groups", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const job = { name: "train", uid: "old", status: "Running", pods: [] }
  const path = "/api/v1/jobs?history=true&limit=51"
  const fetch = mockAPI(member, {
    "/api/v1/groups": [{ id: "lab", display_name: "Lab", role: "member", default: true, status: "active" }, { id: "research", display_name: "Research", role: "member", status: "active" }],
    [scoped(path)]: [job],
    [`${path}&group=research`]: [],
    "/api/v1/jobs/train": job,
    "/api/v1/jobs/train/logs?tail_lines=100": new Response("old group logs"),
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  expect(await screen.findByText("old group logs")).toBeVisible()
  expect(screen.getByRole("button", { name: "Job actions" })).toBeEnabled()
  fireEvent.keyDown(screen.getByRole("button", { name: "Group Lab" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Research research" }))
  // The link now names the group the page acts under, and the old group's drawer is gone.
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?group=research"))
  expect(screen.queryByRole("dialog")).toBeNull()
  expect(screen.queryByText("old group logs")).toBeNull()
  expect(screen.queryByRole("button", { name: "Job actions" })).toBeNull()
  fetch.mockClear()
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  await waitFor(() => expect(fetch.mock.calls.map(([url]) => url)).toContain(`${path}&group=research`))
  expect(fetch.mock.calls.map(([url]) => url)).not.toContain("/api/v1/jobs/train?uid=old")
})

test("Workloads resets the cursor when switching groups", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const path = "/api/v1/jobs?history=true&limit=51"
  const fetch = mockAPI(member, {
    "/api/v1/groups": [{ id: "lab", display_name: "Lab", role: "member", default: true, status: "active" }, { id: "research", display_name: "Research", role: "member", status: "active" }],
    [scoped(path)]: Array.from({ length: 51 }, (_, i) => ({ name: `job-${i}`, uid: `uid-${i}`, cursor: `cursor-${i}`, status: "Succeeded", historical: true })),
    [`${scoped(path)}&after=cursor-49`]: [{ name: "second-page", uid: "second", status: "Succeeded", historical: true }],
    [`${path}&group=research`]: [{ name: "research-job", uid: "research", status: "Succeeded", historical: true }],
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Next" }))
  expect(await screen.findByText("second-page")).toBeVisible()
  fireEvent.keyDown(screen.getByRole("button", { name: "Group Lab" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Research research" }))
  expect(await screen.findByText("research-job")).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => url)).not.toContain(`${path}&group=research&after=cursor-49`)
})

test("Workloads shows cleaned jobs alongside a live job with the same name", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  mockAPI(member, { "/api/v1/jobs?history=true": [
    { name: "train", uid: "new", status: "Running", group: "lab" },
    { name: "train", uid: "old", status: "Succeeded", group: "lab", historical: true, exit_code: 0,
      started_at: "2026-12-01T00:00:00Z", finished_at: "2026-12-01T00:05:00Z", reason: "Complete" },
    { name: "failed", uid: "failed", status: "Failed", group: "lab", historical: true },
    // A job is shown under the display name of its group, and by the ID when the caller has
    // left that group.
    { name: "orphan", uid: "orphan", status: "Failed", group: "former", historical: true },
  ] })
  render(<App />)
  expect(await screen.findAllByRole("link", { name: "train" })).toHaveLength(2)
  const completed = within(screen.getByRole("row", { name: /train.*Succeeded/ }))
  expect(completed.getByRole("cell", { name: /train.*Lab/ })).toBeVisible()
  for (const value of ["0", "5m 0s", "Complete"]) {
    expect(completed.getByRole("cell", { name: value })).toBeVisible()
  }
  expect(within(screen.getByRole("row", { name: /failed.*Failed/i })).queryByRole("cell", { name: "0" })).toBeNull()
  expect(within(screen.getByRole("row", { name: /^orphan/ })).getByRole("cell", { name: /^orphan.*former/ })).toBeVisible()
})

// The record GET /api/v1/job-history/{uid} returns for a job whose object left the cluster.
const archivedTrain = {
  uid: "old", tenantId: "riley", group: "lab", namespace: "u-riley", name: "train", kind: "job", flavor: "gpu-large",
  status: "Failed", terminal: true, reason: "OOMKilled", exitCode: 137, runDirectory: "runs/train/8d2a71", createdAt: "2026-12-01T00:00:00Z",
  startedAt: "2026-12-01T00:00:00Z", finishedAt: "2026-12-01T00:05:00Z",
}
const liveTrain = { name: "train", uid: "new", kind: "job", status: "Running", group: "lab", pods: [] }
const archivedLogs = "/api/v1/jobs/train/logs?uid=old&group=lab&tail_lines=100"
// The mock resolves job reads by their URL without the UID.
const logsRoute = "/api/v1/jobs/train/logs?group=lab&tail_lines=100"
const instanceChanged = () => Response.json({ error: { code: "CONFLICT", message: "Job instance changed" } }, { status: 409 })
const search = () => Object.fromEntries(new URLSearchParams(location.search))

test.each(["imported", "failed"])("a cleaned-up job without a default group retries by UID and polls until %s", async (status) => {
  const bodies: unknown[] = []
  const version = { id: "v2", artifact_id: "a1", name: "weights", owner: "riley", version: 2, import: { status: "importing" } }
  let reads = 0
  const fetch = mockAPI(member, {
    "/api/v1/groups": memberships.map((group) => ({ ...group, default: false })),
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    "POST /api/v1/job-history/old/artifact?group=lab": (init?: RequestInit) => {
      bodies.push(JSON.parse(String(init?.body)))
      return bodies.length === 1 ? Response.json({ error: { message: "Connection interrupted" } }, { status: 503 })
        : Response.json({ version }, { status: 202 })
    },
    "/api/v1/artifacts/a1": () => Response.json({ error: { message: "Group required" } }, { status: 400 }),
    "/api/v1/artifacts/a1?group=lab": () => Response.json({ versions: [reads++ === 0 ? version : {
      ...version, import: { status, ...(status === "failed" && { error: "Workspace copy failed" }) },
    }] }),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Save as artifact" }))
  fireEvent.change(screen.getByLabelText("Artifact name"), { target: { value: "weights" } })
  fireEvent.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("Connection interrupted")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("riley/weights v2 · importing")).toBeVisible()
  expect(await screen.findByText(`riley/weights v2 · ${status}`, {}, { timeout: 4000 })).toBeVisible()
  if (status === "failed") expect(screen.getByText("Workspace copy failed")).toBeVisible()
  expect(reads).toBeGreaterThanOrEqual(2)
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/artifacts/a1")
  expect(bodies).toHaveLength(2)
  expect(bodies[0]).toEqual(expect.objectContaining({ name: "weights", idempotency_key: expect.any(String) }))
  expect(bodies[1]).toEqual(bodies[0])
})

test("saving a job's output as an artifact refreshes the catalog within the freshness window", async () => {
  const version = { id: "v1", artifact_id: "a1", name: "weights", owner: "riley", version: 1, import: { status: "importing" } }
  let saved = false
  const fetch = mockAPI(member, {
    "/api/v1/groups": memberships,
    "/api/v1/artifacts?type=dataset&limit=50&offset=0&group=lab": () =>
      Response.json({ artifacts: saved ? [{
        id: "a1", name: "weights", type: "dataset", owner: "riley", visibility: "private", versions: [version],
      }] : [], total: saved ? 1 : 0 }),
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    "POST /api/v1/job-history/old/artifact?group=lab": () => {
      saved = true
      return Response.json({ version }, { status: 202 })
    },
    "/api/v1/artifacts/a1?group=lab": { id: "a1", name: "weights", type: "dataset", owner: "riley", versions: [version] },
  })
  history.replaceState({}, "", "/artifacts")
  render(<App />)
  expect(await screen.findByText("No datasets")).toBeVisible()
  const initial = fetch.mock.calls.filter(([path]) => String(path).startsWith("/api/v1/artifacts?")).length

  history.pushState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  window.dispatchEvent(new PopStateEvent("popstate"))
  fireEvent.click(await screen.findByRole("button", { name: "Save as artifact" }))
  fireEvent.change(screen.getByLabelText("Artifact name"), { target: { value: "weights" } })
  fireEvent.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("riley/weights v1 · importing")).toBeVisible()

  // Back on the catalog inside the freshness window, the save must have marked it stale.
  history.back()
  expect(await screen.findByText("weights")).toBeVisible()
  const after = fetch.mock.calls.filter(([path]) => String(path).startsWith("/api/v1/artifacts?")).length
  expect(after).toBeGreaterThan(initial)
})

test("saving a version refreshes the artifact detail warmed under another group", async () => {
  const memberships2 = [
    { id: "lab", display_name: "Lab", role: "member", default: true, status: "active" },
    { id: "research", display_name: "Research", role: "member", status: "active" },
  ]
  const versions = [{ id: "v1", version: 1, status: "approved" }, { id: "v2", version: 2, status: "private" }]
  let saved = false
  const fetch = mockAPI(member, {
    "/api/v1/groups": memberships2,
    "/api/v1/artifacts?type=dataset&limit=50&offset=0&group=research": () =>
      Response.json({ artifacts: [{ id: "a1", name: "weights", type: "dataset", owner: "riley", visibility: "public", versions: saved ? [...versions, { id: "v3", version: 3, status: "private" }] : versions }], total: 1 }),
    "/api/v1/artifacts/a1?group=research": () => Response.json({
      id: "a1", name: "weights", type: "dataset", owner: "riley", visibility: "public",
      versions: saved ? [...versions, { id: "v3", version: 3, status: "private" }] : versions,
    }),
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    "POST /api/v1/job-history/old/artifact?group=lab": () => {
      saved = true
      return Response.json({ version: { id: "v3", artifact_id: "a1", name: "weights", owner: "riley", version: 3, import: { status: "importing" } } }, { status: 202 })
    },
  })
  // The viewer starts under research and warms the artifact's detail there.
  localStorage.setItem("heph-group", "research")
  history.replaceState({}, "", "/artifacts?selected=a1")
  render(<App />)
  const sheet = within(await screen.findByRole("dialog", { name: "weights" }))
  expect(await sheet.findByText("v1")).toBeVisible()
  const researchReads = () => fetch.mock.calls.filter(([path]) => path === "/api/v1/artifacts/a1?group=research").length
  expect(researchReads()).toBe(1)

  // The save happens from a Job that runs under lab.
  history.pushState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  window.dispatchEvent(new PopStateEvent("popstate"))
  fireEvent.click(await screen.findByRole("button", { name: "Save as artifact" }))
  fireEvent.change(screen.getByLabelText("Artifact name"), { target: { value: "weights" } })
  fireEvent.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("riley/weights v3 · importing")).toBeVisible()

  // Back under research inside the freshness window: the save marked every detail variant stale.
  fireEvent.click(screen.getAllByRole("button", { name: "Search" })[0])
  fireEvent.click(await screen.findByText("Research"))
  history.pushState({}, "", "/artifacts?selected=a1")
  window.dispatchEvent(new PopStateEvent("popstate"))
  expect(await within(await screen.findByRole("dialog", { name: "weights" })).findByText("v3")).toBeVisible()
  expect(researchReads()).toBe(2)
})

test("a cleaned-up job and a live job with the same name each open their own instance", async () => {
  const fetch = mockAPI(member, {
    "/api/v1/jobs?history=true": [liveTrain, {
      name: "train", uid: "old", status: "Failed", group: "lab", historical: true, exit_code: 137, kind: "job",
      started_at: "2026-12-01T00:00:00Z", finished_at: "2026-12-01T00:05:00Z", reason: "OOMKilled",
    }],
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    "/api/v1/jobs/train": liveTrain,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    [logsRoute]: new Response("archived train logs"),
  })
  history.replaceState({}, "", "/workloads/jobs")
  render(<App />)
  fireEvent.click(within(await screen.findByRole("row", { name: /train.*Failed/ })).getByRole("link", { name: "train" }))
  let drawer = within(await screen.findByRole("dialog", { name: "train" }))
  for (const value of ["Job", "gpu-large", "137", "OOMKilled", "/workspace/runs/train/8d2a71"]) expect(await drawer.findByText(value)).toBeVisible()
  expect(drawer.queryByRole("button", { name: "Job actions" })).toBeNull()
  // The link names the instance and the group whose history keeps it.
  expect(search()).toEqual({ uid: "old", group: "lab" })
  expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/job-history/old?group=lab")
  fireEvent.click(drawer.getByRole("button", { name: "Load logs" }))
  expect(await drawer.findByText("archived train logs")).toBeVisible()
  expect(fetch.mock.calls.map(([path]) => path)).toContain(archivedLogs)
  expect(within(screen.getByRole("row", { name: /train.*Failed/ })).getByRole("link", { name: "train" })).toHaveAttribute("aria-current", "true")

  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  // jsdom-only drain, as in the DevPod command-copy test: the back-step traversal must land
  // before the next row click.
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads/jobs")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
  fireEvent.click(within(await screen.findByRole("row", { name: /train.*Running/ })).getByRole("link", { name: "train" }))
  drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByRole("button", { name: "Job actions" })).toBeEnabled()
  expect(drawer.queryByText("gpu-large")).toBeNull()
  expect(search()).toEqual({ uid: "new", group: "lab" })
  expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/jobs/train?uid=new")
})

test("a job without archived logs says so instead of failing", async () => {
  const fetch = mockAPI(member, {
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    [logsRoute]: () => Response.json({ error: { code: "NOT_FOUND", message: "no matching job pod" } }, { status: 404 }),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old")
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  const drawer = within(screen.getByRole("dialog", { name: "train" }))
  expect(await drawer.findByText("No archived logs")).toBeVisible()
  expect(drawer.queryByRole("alert")).toBeNull()
  expect(drawer.queryByLabelText("Log tail")).toBeNull()
  expect(screen.getByRole("button", { name: "Copy logs" })).toBeDisabled()
  expect(fetch.mock.calls.map(([path]) => path)).toContain(archivedLogs)
})

test("retained Job files preview after cleanup", async () => {
  const writeText = vi.fn(async () => {})
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  const preview = "<b>hello</b>\n  world\n"
  mockAPI(member, {
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    [scoped("/api/v1/job-history/old/files")]: { entries: [{ name: "README.md", size: 12 }] },
    [scoped("/api/v1/job-history/old/files?path=README.md&preview=true")]: { text: preview },
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old")
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Browse output" }))
  fireEvent.click(await screen.findByRole("button", { name: "README.md" }))
  expect(await screen.findByText("<b>hello</b> world")).toHaveProperty("tagName", "PRE")
  fireEvent.click(screen.getByRole("button", { name: "Copy" }))
  expect(writeText).toHaveBeenCalledWith(preview)
  expect(await screen.findByText("Copied")).toBeVisible()
})

test("a live job without Pods or archived logs reports the missing archive", async () => {
  mockAPI(member, {
    "/api/v1/jobs/train": { ...liveTrain, status: "Succeeded" },
    "/api/v1/jobs/train/metrics": { name: "train", pods: [] },
    [logsRoute]: () => Response.json({ error: { code: "NOT_FOUND", message: "no matching job pod" } }, { status: 404 }),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=new")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByText("No pods")).toBeVisible()
  fireEvent.click(drawer.getByRole("button", { name: "Load logs" }))
  expect(await drawer.findByText("No archived logs")).toBeVisible()
  expect(drawer.queryByRole("alert")).toBeNull()
})

// A live terminal job keeps its object in the cluster while its history record already carries the
// run directory, so its output can be saved before cleanup removes the object.
const savedVersion = { id: "v1", artifact_id: "a1", name: "weights", owner: "riley", version: 1 }
const liveDone = { name: "bake", uid: "bake-uid", kind: "job", status: "Succeeded", group: "lab", pods: [] }
const bakeRecord = (overrides: object = {}) => ({
  uid: "bake-uid", group: "lab", name: "bake", kind: "job", status: "Succeeded", terminal: true,
  runDirectory: "runs/bake/8c41f2", exitCode: 0, createdAt: "2026-12-05T00:00:00Z",
  startedAt: "2026-12-05T00:00:00Z", finishedAt: "2026-12-05T00:04:00Z", ...overrides,
})
const bakeRoutes = (live: object, record: unknown) => ({
  "/api/v1/jobs/bake": live,
  "/api/v1/jobs/bake/metrics": { name: "bake", pods: [] },
  [scoped("/api/v1/job-history/bake-uid")]: record,
})

test.each([
  { status: "Succeeded", group: "lab" },
  { status: "Failed", group: "research" },
])("a live $status job offers to save its output under its own group", async ({ status, group }) => {
  const bodies: unknown[] = []
  const fetch = mockAPI(member, {
    "/api/v1/jobs/bake": { ...liveDone, status, group },
    "/api/v1/jobs/bake/metrics": { name: "bake", pods: [] },
    [`/api/v1/job-history/bake-uid?group=${group}`]: bakeRecord({ status, group }),
    [`POST /api/v1/job-history/bake-uid/artifact?group=${group}`]: (init?: RequestInit) => {
      bodies.push(JSON.parse(String(init?.body)))
      return Response.json({ version: { ...savedVersion, import: { status: "importing" } } }, { status: 202 })
    },
    [`/api/v1/artifacts/a1?group=${group}`]: { versions: [{ ...savedVersion, import: { status: "completed" } }] },
  })
  history.replaceState({}, "", "/workloads/jobs/bake?group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }))
  fireEvent.click(await drawer.findByRole("button", { name: "Save as artifact" }))
  fireEvent.change(screen.getByLabelText("Artifact name"), { target: { value: "weights" } })
  fireEvent.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("riley/weights v1 · completed")).toBeVisible()
  // The history read and the save are scoped to the job's own group, not the dashboard's.
  expect(fetch.mock.calls.map(([path]) => path)).toContain(`/api/v1/job-history/bake-uid?group=${group}`)
  expect(fetch.mock.calls.map(([path]) => path)).toContain(`/api/v1/job-history/bake-uid/artifact?group=${group}`)
  expect(bodies).toHaveLength(1)
  expect(bodies[0]).toEqual(expect.objectContaining({ name: "weights", type: "dataset", group_id: "" }))
})

test("a live terminal job retries the history read until the record turns terminal", async () => {
  let reads = 0
  const fetch = mockAPI(member, bakeRoutes(liveDone, () => {
    reads += 1
    // The record exists from submission but lags the terminal transition on the first read.
    return Response.json(reads === 1 ? bakeRecord({ terminal: false, status: "Running" }) : bakeRecord())
  }))
  history.replaceState({}, "", "/workloads/jobs/bake?group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }))
  expect(await drawer.findByRole("button", { name: "Save as artifact" }, { timeout: 4000 })).toBeVisible()
  expect(reads).toBe(2)
  // The record is terminal, so the polling has stopped.
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(2)
  expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/job-history/bake-uid?group=lab")
})

test("a live terminal job stops polling after the history read keeps failing", async () => {
  let reads = 0
  mockAPI(member, bakeRoutes(liveDone, () => {
    reads += 1
    return Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 })
  }))
  history.replaceState({}, "", "/workloads/jobs/bake?group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }))
  expect(await drawer.findByText("No pods")).toBeVisible()
  // The initial read and every poll spend one shared budget of ten attempts.
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(10)
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
}, 30000)

test("a cached record shows no save entry while the group scope is pending", async () => {
  const client = refetchClient()
  // The record is already in the cache when the drawer mounts under an unresolved group scope.
  client.setQueryData(["api", "/api/v1/job-history/bake-uid?group=lab"], bakeRecord())
  const { rerenderPending } = renderWorkloads(client, {
    "/api/v1/jobs?history=true": [liveDone],
    ...bakeRoutes(liveDone, bakeRecord()),
  }, "/workloads/jobs/bake", true)
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
  // Once the group scope resolves, the cached record renders its save entry.
  rerenderPending(false)
  expect(await drawer.findByRole("button", { name: "Save as artifact" }, { timeout: 4000 })).toBeVisible()
}, 30000)

test("a spent discovery budget does not fetch again when the drawer reopens", async () => {
  let reads = 0
  mockAPI(member, {
    ...bakeRoutes(liveDone, () => {
      reads += 1
      return Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 })
    }),
    "/api/v1/jobs?history=true": [liveDone],
  })
  history.replaceState({}, "", "/workloads/jobs/bake?group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  // Reopening the drawer with the failed read cached must not spend an eleventh request.
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  fireEvent.click(within(await screen.findByRole("row", { name: /bake/ }, { timeout: 4000 })).getByRole("link", { name: "bake" }))
  expect(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 })).toBeVisible()
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(10)
}, 30000)

test("gone reads do not spend the live discovery budget", async () => {
  let liveUp = false
  let goneReads = 0
  let liveReads = 0
  mockAPI(member, {
    "/api/v1/jobs?history=true": [{ name: "train", uid: "old", status: "Succeeded", group: "lab", historical: true }],
    "GET /api/v1/jobs/train?uid=old": () => liveUp ? Response.json({ ...liveTrain, uid: "old", status: "Succeeded" }) : instanceChanged(),
    "/api/v1/jobs/train/metrics": { name: "train", pods: [] },
    [scoped("/api/v1/job-history/old")]: () => {
      if (liveUp) {
        liveReads += 1
        return Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 })
      }
      goneReads += 1
      return goneReads === 1
        ? Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 })
        : Response.json({ ...archivedTrain, terminal: false, status: "Running" })
    },
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  render(<App />)
  // The gone branch reads once and shows the failure.
  await waitFor(() => expect(goneReads).toBe(1), { timeout: 4000 })
  expect(await screen.findByText("job not found", {}, { timeout: 4000 })).toBeVisible()
  // A refresh rereads the record once and caches a non-terminal result.
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  await waitFor(() => expect(goneReads).toBe(2), { timeout: 4000 })
  // The live discovery for the same UID and group still owns a full budget.
  liveUp = true
  fireEvent.click(screen.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  fireEvent.click(within(await screen.findByRole("row", { name: /train.*Succeeded/ }, { timeout: 4000 })).getByRole("link", { name: "train" }))
  const drawer = within(await screen.findByRole("dialog", { name: "train" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(liveReads).toBe(10), { timeout: 5000 })
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(liveReads).toBe(10)
  expect(goneReads).toBe(2)
}, 30000)

test("a spent discovery budget stays spent after the group scope resolves", async () => {
  let reads = 0
  const client = refetchClient()
  const { rerenderPending } = renderWorkloads(client, {
    "/api/v1/jobs?history=true": [liveDone],
    ...bakeRoutes(liveDone, () => {
      reads += 1
      return notFound()
    }),
  })
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  // A refresh marks every query stale, and the group scope flipping between unresolved and
  // resolved re-enables the query: a spent budget issues no request through either.
  client.invalidateQueries({ predicate: (query) => query.queryKey[0] === "api" })
  rerenderPending(true)
  rerenderPending(false)
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(10)
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
}, 30000)

// These tests hold the query client in hand, so they can drive the fetch paths no control
// reaches: a direct fetch of the history query, garbage collection, and cleanup under a refused
// read.
const renderWorkloads = (client: QueryClient, routes: Record<string, unknown>, initial = "/workloads/jobs/bake", scopePending = false) => {
  mockAPI(member, routes)
  const ui = (pending: boolean) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]}>
        <Routes>
          <Route path="/workloads/:kind?/:name?" element={<Workloads group="lab" scope={{
            group: "lab", memberships: memberships as GroupMembership[], pending, select: () => {},
            setDefault: async () => {}, name: () => "Lab",
          }} me={member as MeResponse} refresh={() => {}} />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>)
  const view = render(ui(scopePending))
  return { rerenderPending: (pending: boolean) => view.rerender(ui(pending)) }
}
const notFound = () => Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 })
const refetchClient = (gcTime?: number) => new QueryClient({ defaultOptions: {
  queries: { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false, ...(gcTime !== undefined && { gcTime }) } } })
const historyQuery = (client: QueryClient) =>
  client.getQueryCache().findAll({ queryKey: ["api", "/api/v1/job-history/bake-uid?group=lab"] })[0]

test("a spent budget issues no request even when the query itself is refetched", async () => {
  let reads = 0
  const client = refetchClient()
  renderWorkloads(client, {
    "/api/v1/jobs?history=true": [liveDone],
    ...bakeRoutes(liveDone, () => {
      reads += 1
      return notFound()
    }),
  })
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  // A direct fetch of the history query bypasses `enabled`; the spent budget must still hold.
  // Wait for the query to be idle first, so in-flight deduplication cannot mask a regression.
  const query = historyQuery(client)
  await waitFor(() => expect(query.state.fetchStatus).toBe("idle"), { timeout: 4000 })
  query.fetch().catch(() => {})
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(10)
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
}, 30000)

test("a spent budget survives garbage collection when the drawer reopens", async () => {
  let reads = 0
  // A short gcTime stands in for the default five idle minutes after the drawer closes.
  const client = refetchClient(50)
  renderWorkloads(client, {
    "/api/v1/jobs?history=true": [liveDone],
    ...bakeRoutes(liveDone, () => {
      reads += 1
      return notFound()
    }),
  })
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  // The garbage collector removes the history entry itself.
  await waitFor(() => expect(historyQuery(client)).toBeUndefined(), { timeout: 4000 })
  // Remove what is left the way the collector would: closed drawer, so every entry is unobserved
  // and idle. Whatever the budget lives in must survive this.
  client.removeQueries({ predicate: (query) => query.queryKey[0] === "api" })
  fireEvent.click(within(await screen.findByRole("row", { name: /bake/ }, { timeout: 4000 })).getByRole("link", { name: "bake" }))
  const reopened = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await reopened.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(10)
  expect(reopened.queryByRole("button", { name: "Save as artifact" })).toBeNull()
}, 30000)

test("a refused read never becomes data under the history key", async () => {
  let reads = 0
  const client = refetchClient()
  renderWorkloads(client, {
    "/api/v1/jobs?history=true": [liveDone],
    ...bakeRoutes(liveDone, () => {
      reads += 1
      return notFound()
    }),
  })
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  const query = historyQuery(client)
  await waitFor(() => expect(query.state.fetchStatus).toBe("idle"), { timeout: 4000 })
  query.fetch().catch(() => {})
  await waitFor(() => expect(query.state.fetchStatus).toBe("idle"), { timeout: 4000 })
  // The refusal is not data: the cache stays empty under the history key and no record renders.
  expect(client.getQueryState(["api", "/api/v1/job-history/bake-uid?group=lab"])?.data).toBeUndefined()
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
  expect(drawer.getByText("No pods")).toBeVisible()
}, 30000)

test("a refused read never blocks or stands in for the gone read", async () => {
  let reads = 0
  let liveUp = true
  let releaseGone!: (response: Response) => void
  const heldGone = new Promise<Response>((resolve) => { releaseGone = resolve })
  const goneBake = bakeRecord({
    status: "Failed", reason: "OOMKilled", exitCode: 137, clone_config: { image: "pytorch", command: ["train"] },
  })
  const client = refetchClient()
  renderWorkloads(client, {
    "/api/v1/jobs?history=true": [liveDone],
    "GET /api/v1/jobs/bake?uid=bake-uid": () => liveUp ? Response.json(liveDone) : notFound(),
    "/api/v1/jobs/bake/metrics": { name: "bake", pods: [] },
    [scoped("/api/v1/job-history/bake-uid")]: () => {
      reads += 1
      if (!liveUp) return reads === 11 ? heldGone : Response.json(goneBake)
      return notFound()
    },
  }, "/workloads/jobs/bake?uid=bake-uid")
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }, { timeout: 4000 }))
  expect(await drawer.findByText("No pods", {}, { timeout: 4000 })).toBeVisible()
  await waitFor(() => expect(reads).toBe(10), { timeout: 5000 })
  // An explicit refetch is refused; cleanup turns the pinned job gone in the same breath, before
  // the refusal has been replaced by anything.
  const query = historyQuery(client)
  await waitFor(() => expect(query.state.fetchStatus).toBe("idle"), { timeout: 4000 })
  query.fetch().catch(() => {})
  liveUp = false
  client.invalidateQueries({ predicate: (q) => q.queryKey[0] === "api" && String(q.queryKey[1]).startsWith("/api/v1/jobs/") })
  // Exactly one gone read, uncounted by the budget, and no stand-in record while it runs.
  await waitFor(() => expect(reads).toBe(11), { timeout: 4000 })
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
  expect(drawer.queryByText("Clone unavailable: no saved configuration")).toBeNull()
  // The drawer loads until the real record arrives, then renders it with its run directory.
  releaseGone(Response.json(goneBake))
  expect(await drawer.findByText("OOMKilled", {}, { timeout: 4000 })).toBeVisible()
  expect(await drawer.findByText("/workspace/runs/bake/8c41f2")).toBeVisible()
  expect(drawer.getByRole("button", { name: "Clone" })).toBeVisible()
}, 30000)

test("a live terminal job without a retained run directory offers no save and stops polling", async () => {
  let reads = 0
  mockAPI(member, bakeRoutes(liveDone, () => {
    reads += 1
    return Response.json(bakeRecord({ runDirectory: undefined }))
  }))
  history.replaceState({}, "", "/workloads/jobs/bake?group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "bake" }))
  expect(await drawer.findByText("No pods")).toBeVisible()
  await new Promise((resolve) => setTimeout(resolve, 100))
  expect(reads).toBe(1)
  expect(drawer.queryByRole("button", { name: "Save as artifact" })).toBeNull()
})

test("a live job under the pinned name offers no save for the changed instance", async () => {
  const fetch = mockAPI(member, {
    "GET /api/v1/jobs/train?uid=old": { ...liveTrain, status: "Succeeded" },
    "/api/v1/jobs/train/metrics": { name: "train", pods: [] },
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  render(<App />)
  expect(await screen.findByText("Job instance changed")).toBeVisible()
  expect(screen.queryByRole("button", { name: "Save as artifact" })).toBeNull()
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.startsWith("/api/v1/job-history/"))).toEqual([])
})

test("a live running job reads no history for its record", async () => {
  const fetch = mockAPI(member, {
    "GET /api/v1/jobs/train?uid=new": liveTrain,
    "/api/v1/jobs/train/metrics": { name: "train", pods: [] },
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=new&group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByRole("button", { name: "Job actions" })).toBeEnabled()
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.startsWith("/api/v1/job-history/"))).toEqual([])
})

test("a pinned job whose object left the cluster opens from history", async () => {
  const fetch = mockAPI(member, {
    "GET /api/v1/jobs/train?uid=old": () => new Response(null, { status: 404 }),
    // A zero exit code is a value, not a missing one.
    [scoped("/api/v1/job-history/old")]: { ...archivedTrain, status: "Succeeded", reason: "Completed", exitCode: 0 },
    [logsRoute]: new Response("archived train logs"),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "train" }))
  for (const value of ["Completed", "0"]) expect(await drawer.findByText(value)).toBeVisible()
  expect(drawer.getByText("Clone unavailable: no saved configuration")).toBeVisible()
  expect(drawer.queryByRole("button", { name: "Clone" })).toBeNull()
  fireEvent.click(drawer.getByRole("button", { name: "Load logs" }))
  expect(await drawer.findByText("archived train logs")).toBeVisible()
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/jobs/train/metrics?uid=old")
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs"))
})

test.each([{
  view: "a member", memberships: [{ id: "legacy-0f1e2d3c", display_name: "Legacy Lab", role: "member", default: true }],
  ownerOption: "Legacy Lab", groupField: "Legacy Lab",
}, {
  view: "an outsider", memberships: [{ id: "lab", display_name: "Lab", role: "member", default: true }],
  ownerOption: "legacy-0f1e2d3c", groupField: "legacy-0f1e2d3c",
}])("an archived job of a renamed legacy group names it for $view by display name or ID", async ({ memberships, ownerOption, groupField }) => {
  const version = { id: "v1", artifact_id: "a1", name: "weights", owner: "riley", version: 1, import: { status: "importing" } }
  const bodies: unknown[] = []
  const archivedLegacy = { ...archivedTrain, group: "legacy-0f1e2d3c" }
  mockAPI(member, {
    "/api/v1/groups": memberships,
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    "/api/v1/job-history/old?group=legacy-0f1e2d3c": archivedLegacy,
    "/api/v1/job-history/old?group=lab": archivedLegacy,
    "POST /api/v1/job-history/old/artifact?group=legacy-0f1e2d3c": (init?: RequestInit) => {
      bodies.push(JSON.parse(String(init?.body)))
      return Response.json({ version }, { status: 202 })
    },
    "/api/v1/artifacts/a1?group=legacy-0f1e2d3c": { versions: [version] },
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=legacy-0f1e2d3c")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByText(groupField)).toBeVisible()
  if (ownerOption === "Legacy Lab") expect(drawer.queryByText("legacy-0f1e2d3c")).not.toBeInTheDocument()

  // The artifact owner names the group the same way, while the save still addresses it by ID.
  fireEvent.click(drawer.getByRole("button", { name: "Save as artifact" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Save as artifact" }))
  const owner = dialog.getByRole("combobox", { name: "Owner" })
  fireEvent.click(owner)
  fireEvent.click(await screen.findByRole("option", { name: ownerOption }))
  await waitFor(() => expect(owner).toHaveAttribute("aria-expanded", "false"))
  fireEvent.change(dialog.getByLabelText("Artifact name"), { target: { value: "weights" } })
  fireEvent.click(dialog.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("riley/weights v1 · importing")).toBeVisible()
  expect(bodies).toHaveLength(1)
  expect(bodies[0]).toEqual({ name: "weights", type: "dataset", group_id: "legacy-0f1e2d3c", idempotency_key: expect.any(String) })
})

test.each([false, true])("Create Job restores focus to its opener and still opens the created detail (empty: %s)", async (empty) => {
  history.replaceState({}, "", "/workloads/jobs")
  const created = { ...liveTrain, name: "new-job", uid: "new-job" }
  const fetch = mockAPI(member, {
    "/api/v1/jobs": empty ? [] : [liveTrain],
    "/api/v1/images": [{ name: "pytorch", image: "heph/pytorch:latest" }],
    "/api/v1/flavors": [{ name: "cpu-small", supported_kinds: ["job"] }],
    "POST /api/v1/jobs": () => Response.json(created, { status: 201 }),
    "/api/v1/jobs/new-job": created,
  })
  render(<App />)
  const table = await screen.findByRole("table")
  const opener = screen.getByRole("button", { name: "Create Job" })
  expect(table.contains(opener)).toBe(empty)
  fireEvent.click(opener)
  const dialog = await screen.findByRole("dialog", { name: "Create Job" })
  fireEvent.keyDown(within(dialog).getByLabelText("Name"), { key: "Escape" })
  await waitFor(() => expect(opener).toHaveFocus())
  fireEvent.click(opener)
  let form = within(await screen.findByRole("dialog", { name: "Create Job" }))
  // The replica count is kept as typed and the name limit follows it.
  fireEvent.change(form.getByLabelText("Replicas"), { target: { value: "2" } })
  expect(form.getByLabelText("Name")).toHaveAttribute("maxLength", "46")
  fireEvent.change(form.getByLabelText("Replicas"), { target: { value: "" } })
  fireEvent.change(form.getByLabelText("Replicas"), { target: { value: "12" } })
  expect(form.getByLabelText("Name")).toHaveAttribute("maxLength", "45")
  // Closing and reopening resets the count instead of leaking the earlier one.
  fireEvent.keyDown(form.getByLabelText("Name"), { key: "Escape" })
  await waitFor(() => expect(opener).toHaveFocus())
  fireEvent.click(opener)
  form = within(await screen.findByRole("dialog", { name: "Create Job" }))
  expect(form.getByLabelText("Replicas")).toHaveValue(1)
  expect(form.getByLabelText("Name")).toHaveAttribute("maxLength", "46")
  fireEvent.change(form.getByLabelText("Replicas"), { target: { value: "2" } })
  await chooseCombobox("Image", /pytorch/)
  await chooseCombobox("Flavor", /cpu-small/)
  fireEvent.click(form.getByRole("checkbox", { name: "Mount workspace" }))
  fireEvent.change(form.getByLabelText(/Command arguments/), { target: { value: "train" } })
  // A digit-leading name fails the pattern check and never reaches the API.
  fireEvent.change(form.getByLabelText("Name"), { target: { value: "1train" } })
  fireEvent.click(form.getByRole("button", { name: "Create Job" }))
  expect(form.getByLabelText("Name")).toBeInvalid()
  expect(fetch.mock.calls.some(([url, init]) => String(url) === "/api/v1/jobs" && init?.method === "POST")).toBe(false)
  fireEvent.change(form.getByLabelText("Name"), { target: { value: "new-job" } })
  fireEvent.click(form.getByRole("button", { name: "Create Job" }))
  await screen.findByRole("dialog", { name: "new-job" })
  expect(location.pathname).toBe("/workloads/jobs/new-job")
  const post = fetch.mock.calls.find(([url]) => String(url) === "/api/v1/jobs")!
  const posted = JSON.parse(String((post[1] as RequestInit).body))
  expect(posted).not.toHaveProperty("kind")
  expect(posted.replicas).toBe(2)
  expect(posted.mount_workspace).toBe(false)
})

test.each(["active", "archived", "missing image", "missing flavor", "missing artifact"])(
  "Job Clone submits only current selections and reusable fields (%s)", async (scenario) => {
    const archived = scenario === "archived"
    const uid = archived ? "old" : "new"
    const bindings = [{ type: "artifact", source: "group/lab/weights@v2", mount_path: "/weights", mode: "ro" }]
    const clone_config = {
      image: "pytorch", command: ["python", "", "  train.py  ", "line 1\nline 2"], bindings,
      name: "train", group: "other", env: { TOKEN: "runtime-value" },
      env_secrets: ["runtime-secret"], git: { token: "runtime-token" },
    }
    const flavor = "cpu-small"
    const fetch = mockAPI(member, {
      "/api/v1/jobs/train": { ...liveTrain, kind: "job", flavor, clone_config },
      ...(archived && { "GET /api/v1/jobs/train?uid=old": () => new Response(null, { status: 404 }) }),
      [scoped("/api/v1/job-history/old")]: { ...archivedTrain, kind: "job", flavor, clone_config },
      "/api/v1/images": scenario === "missing image" ? [] : [{ name: "pytorch", image: "heph/pytorch:latest" }],
      "/api/v1/flavors": scenario === "missing flavor" ? [] : [{ name: flavor, supported_kinds: ["job"] }],
      [scoped("/api/v1/artifacts?limit=100")]: { total: 101, artifacts: Array.from({ length: 100 }, (_, index) => ({
        owner: "group/lab", name: `dataset-${index}`, versions: [{ version: 1, status: "approved" }],
      })) },
      [scoped("/api/v1/artifacts?limit=100&offset=100")]: { total: 101, artifacts: scenario === "missing artifact" ? [
        { owner: "group/lab", name: "weights", versions: [{ version: 1, status: "approved" }] },
      ] : [
        { owner: "group/lab", name: "weights", versions: [{ version: 2, status: "approved" }] },
      ] },
      "POST /api/v1/jobs": () => Response.json({ ...liveTrain, name: "train-copy", uid: "copy" }, { status: 201 }),
    })
    history.replaceState({}, "", `/workloads/jobs/train?uid=${uid}&group=lab`)
    render(<App />)
    const drawer = within(await screen.findByRole("dialog", { name: "train" }))
    fireEvent.click(await drawer.findByRole("button", { name: "Clone" }))
    const form = within(await screen.findByRole("dialog", { name: "Create Job" }))
    expect(form.getByLabelText("Name")).toHaveValue("")
    expect(form.getByLabelText("Command arguments (one per line)")).toHaveValue(clone_config.command.join("\n"))
    expect(form.getByLabelText("Mount path")).toHaveValue("/weights")
    const posts = () => fetch.mock.calls.filter(([path, init]) => path === "/api/v1/jobs" && init?.method === "POST")
    if (scenario.startsWith("missing")) {
      await waitFor(() => expect(fetch.mock.calls.some(([path]) => path === scoped("/api/v1/artifacts?limit=100&offset=100"))).toBe(true))
      fireEvent.click(form.getByRole("button", { name: "Create Job" }))
      expect(await form.findByRole("alert")).toHaveTextContent(scenario === "missing artifact" ? "Select an artifact or dataset" : "Select an image and flavor")
      expect(posts()).toHaveLength(0)
      return
    }
    await waitFor(() => expect(form.getByRole("combobox", { name: "Artifact or dataset" })).toHaveTextContent("group/lab/weights@v2"))
    fireEvent.change(form.getByLabelText("Name"), { target: { value: "train-copy" } })
    fireEvent.click(form.getByRole("button", { name: "Create Job" }))
    await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs/train-copy?uid=copy&group=lab"))
    const posted = posts().map(([, init]) => JSON.parse(String(init?.body)))
    expect(posted).toEqual([{
      group: "lab", name: "train-copy", image: "pytorch", flavor,
      command: clone_config.command, bindings,
    }])
    expect(posted[0]).not.toHaveProperty("kind")
  },
)

test("a job that is in neither the cluster nor history is reported missing", async () => {
  mockAPI(member, {
    "GET /api/v1/jobs/train?uid=old": () => new Response(null, { status: 404 }),
    [scoped("/api/v1/job-history/old")]: () => Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 }),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old")
  render(<App />)
  expect(await screen.findByText("job not found")).toBeVisible()
  expect(screen.queryByRole("button", { name: "Load logs" })).toBeNull()
})

const bothGroups = [{ id: "lab", display_name: "Lab", role: "member", default: true }, { id: "research", display_name: "Research", role: "member" }]
const jobList = "/api/v1/jobs?history=true&limit=51"

test("a shared job link opens under the group it names for a viewer working in another group", async () => {
  localStorage.setItem("heph-group", "research")
  const fetch = mockAPI(member, {
    "/api/v1/groups": bothGroups,
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    [logsRoute]: new Response("archived train logs"),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByText("OOMKilled")).toBeVisible()
  fireEvent.click(drawer.getByRole("button", { name: "Load logs" }))
  expect(await drawer.findByText("archived train logs")).toBeVisible()
  // The switcher, the list behind the drawer and the stored selection all follow the link.
  expect(await screen.findByRole("button", { name: "Group Lab" })).toBeVisible()
  expect(localStorage.getItem("heph-group")).toBe("lab")
  expect(fetch.mock.calls.map(([url]) => url)).toEqual(expect.arrayContaining([
    "/api/v1/job-history/old?group=lab", archivedLogs, scoped(jobList), "/api/v1/billing/summary?group=lab",
  ]))
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("group=research"))).toEqual([])

  // Choosing another group rewrites the link and closes the drawer that belongs to the old group.
  fireEvent.keyDown(screen.getByRole("button", { name: "Group Lab" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Research research" }))
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?group=research"))
  expect(screen.queryByRole("dialog")).toBeNull()
  await waitFor(() => expect(fetch.mock.calls.map(([url]) => url)).toContain(`${jobList}&group=research`))
})

test("browser navigation follows the group each workload URL names", async () => {
  const fetch = mockAPI(member, {
    "/api/v1/groups": bothGroups,
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    "GET /api/v1/jobs/study?uid=other": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
    "/api/v1/job-history/other?group=research": { ...archivedTrain, uid: "other", name: "study", group: "research", reason: "Completed" },
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=lab")
  render(<App />)
  expect(await within(await screen.findByRole("dialog", { name: "train" })).findByText("OOMKilled")).toBeVisible()
  expect(await screen.findByRole("button", { name: "Group Lab" })).toBeVisible()

  history.pushState({}, "", "/workloads/jobs/study?uid=other&group=research")
  window.dispatchEvent(new PopStateEvent("popstate"))
  expect(await within(await screen.findByRole("dialog", { name: "study" })).findByText("Completed")).toBeVisible()
  expect(await screen.findByRole("button", { name: "Group Research" })).toBeVisible()

  history.back()
  expect(await within(await screen.findByRole("dialog", { name: "train" })).findByText("OOMKilled")).toBeVisible()
  expect(await screen.findByRole("button", { name: "Group Lab" })).toBeVisible()
  // The return to the first URL is served from the query cache: a group-scoped record read
  // again within the freshness window does not refetch.
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.startsWith("/api/v1/job-history"))).toEqual([
    "/api/v1/job-history/old?group=lab", "/api/v1/job-history/other?group=research",
  ])
})

test("a shared job link for a group the viewer is outside stays unreadable", async () => {
  localStorage.setItem("heph-group", "research")
  const fetch = mockAPI(member, {
    "/api/v1/groups": bothGroups,
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    "/api/v1/job-history/old?group=research": () => Response.json({ error: { code: "NOT_FOUND", message: "job not found" } }, { status: 404 }),
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=other")
  render(<App />)
  expect(await screen.findByText("job not found")).toBeVisible()
  // A group the viewer does not belong to is neither adopted nor requested.
  expect(screen.getByRole("button", { name: "Group Research" })).toBeVisible()
  expect(localStorage.getItem("heph-group")).toBe("research")
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("group=other"))).toEqual([])
  expect(fetch.mock.calls.map(([url]) => url)).toContain("/api/v1/job-history/old?group=research")
})

test("a navigation to another group's page keeps that page's own cursor", async () => {
  const fetch = mockAPI(member, { "/api/v1/groups": bothGroups })
  history.replaceState({}, "", "/workloads/jobs?group=lab&after=cursor-lab")
  render(<App />)
  await screen.findByRole("tabpanel", { name: "Jobs" })
  history.pushState({}, "", "/workloads/jobs?group=research&after=cursor-research")
  window.dispatchEvent(new PopStateEvent("popstate"))
  await waitFor(() => expect(fetch.mock.calls.map(([url]) => url)).toContain(`${jobList}&group=research&after=cursor-research`))
  expect(location.search).toBe("?group=research&after=cursor-research")
})

test("an unscoped link with a cursor never applies it under the active group", async () => {
  // The viewer's selection moved to another group since the link was written.
  localStorage.setItem("heph-group", "research")
  const fetch = mockAPI(member, { "/api/v1/groups": bothGroups })
  history.replaceState({}, "", "/workloads/jobs?status=Failed&after=cursor-49")
  render(<App />)
  expect(await screen.findByText("No jobs")).toBeVisible()
  // The filter stays and the page starts over; the link stops carrying the cursor.
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?status=Failed"))
  expect(screen.queryByRole("button", { name: "Previous" })).toBeNull()
  expect(fetch.mock.calls.map(([url]) => url)).toContain(`${jobList}&group=research&status=Failed`)
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("after="))).toEqual([])
})

test("a cursor of a group the viewer is outside is not applied either", async () => {
  localStorage.setItem("heph-group", "research")
  const fetch = mockAPI(member, { "/api/v1/groups": bothGroups })
  history.replaceState({}, "", "/workloads/jobs?group=other&after=cursor-49")
  render(<App />)
  expect(await screen.findByText("No jobs")).toBeVisible()
  await waitFor(() => expect(location.search).toBe("?group=other"))
  expect(fetch.mock.calls.map(([url]) => url)).toContain(`${jobList}&group=research`)
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("after="))).toEqual([])
})

test("a link that names its group keeps its cursor", async () => {
  localStorage.setItem("heph-group", "research")
  const fetch = mockAPI(member, { "/api/v1/groups": bothGroups })
  history.replaceState({}, "", "/workloads/jobs?group=lab&after=cursor-49")
  render(<App />)
  expect(await screen.findByText("No jobs")).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => url)).toContain(`${jobList}&group=lab&after=cursor-49`)
  expect(location.search).toBe("?group=lab&after=cursor-49")
  // Previous returns to the first page of that group and keeps naming it.
  fireEvent.click(screen.getByRole("button", { name: "Previous" }))
  expect(location.search).toBe("?group=lab")
})

test("a drawer opened from a later page closes back onto that page", async () => {
  const fetch = mockAPI(member, {
    [`${jobList}&group=lab&after=cursor-49`]: [{ name: "second", uid: "second", status: "Failed", group: "lab", kind: "job", historical: true }],
    "GET /api/v1/jobs/second?uid=second": instanceChanged,
    "/api/v1/job-history/second?group=lab": { ...archivedTrain, uid: "second", name: "second" },
  })
  history.replaceState({}, "", "/workloads/jobs?group=lab&after=cursor-49")
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "second" }))
  const drawer = within(await screen.findByRole("dialog", { name: "second" }))
  expect(await drawer.findByText("OOMKilled")).toBeVisible()
  expect(location.pathname + location.search).toBe("/workloads/jobs/second?group=lab&after=cursor-49&uid=second")
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?group=lab&after=cursor-49"))
  expect(await screen.findByRole("link", { name: "second" })).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => url)).toContain("/api/v1/job-history/second?group=lab")
})

test("a group the viewer loses is left like a group chosen in the switcher", async () => {
  let groups = bothGroups
  const fetch = mockAPI(member, {
    "/api/v1/groups": () => Response.json(groups),
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
  })
  history.replaceState({}, "", "/workloads/jobs/train?uid=old&group=lab&after=cursor-49")
  render(<App />)
  expect(await within(await screen.findByRole("dialog", { name: "train" })).findByText("OOMKilled")).toBeVisible()
  groups = [{ id: "research", display_name: "Research", role: "member", default: true }]
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  // The drawer and the cursor belonged to the group that just left, and no navigation announced it.
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(location.pathname).toBe("/workloads/jobs")
  await waitFor(() => expect(fetch.mock.calls.map(([url]) => url)).toContain(`${jobList}&group=research`))
  expect(fetch.mock.calls.map(([url]) => url)).not.toContain(`${jobList}&group=research&after=cursor-49`)
})

test("a pinned job is read from history only once the viewer's group is known", async () => {
  let finishGroups!: (response: Response) => void
  const groups = new Promise<Response>((resolve) => { finishGroups = resolve })
  const read = mockAPI(member, {
    "GET /api/v1/jobs/train?uid=old": instanceChanged,
    [scoped("/api/v1/job-history/old")]: archivedTrain,
  }).getMockImplementation()!
  const fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
    String(input) === "/api/v1/groups" ? groups : read(input, init))
  vi.stubGlobal("fetch", fetch)
  history.replaceState({}, "", "/workloads/jobs/train?uid=old")
  render(<App />)
  await waitFor(() => expect(fetch.mock.calls.map(([url]) => url)).toContain("/api/v1/jobs/train?uid=old"))
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.startsWith("/api/v1/job-history"))).toEqual([])
  expect(within(await screen.findByRole("dialog", { name: "train" })).getByText("Loading…")).toBeVisible()
  finishGroups(Response.json([{ id: "lab", display_name: "Lab", role: "member", default: true }]))
  expect(await within(screen.getByRole("dialog", { name: "train" })).findByText("OOMKilled")).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => String(url)).filter((url) => url.startsWith("/api/v1/job-history"))).toEqual(["/api/v1/job-history/old?group=lab"])
})

test("job filters and pages live in the URL", async () => {
  const path = "/api/v1/jobs?history=true&limit=51"
  const first = Array.from({ length: 51 }, (_, i) => ({ name: `job-${i}`, uid: `uid-${i}`, cursor: `cursor-${i}`, status: "Failed", kind: "job", historical: true }))
  const fetch = mockAPI(member, {
    [`${scoped(path)}&status=Failed`]: first,
    [`${scoped(path)}&status=Failed&after=cursor-49`]: [{ name: "second-page", uid: "second", status: "Failed", kind: "job", historical: true }],
  })
  history.replaceState({}, "", "/workloads/jobs")
  const loaded = render(<App />)
  await choose(await screen.findByLabelText("Job status"), "Failed")
  expect(await screen.findByText("job-0")).toBeVisible()
  expect(search()).toEqual({ status: "Failed" })
  fireEvent.click(screen.getByRole("button", { name: "Next" }))
  expect(await screen.findByText("second-page")).toBeVisible()
  // A page is only reachable through a link that names the group the cursor came from.
  expect(search()).toEqual({ status: "Failed", group: "lab", after: "cursor-49" })
  // A reload of the shared URL restores the filters and the page.
  loaded.unmount()
  render(<App />)
  expect(await screen.findByText("second-page")).toBeVisible()
  expect(screen.getByLabelText("Job status")).toHaveTextContent("Failed")
  expect(fetch.mock.calls.map(([url]) => url)).toContain(`${scoped(path)}&status=Failed&after=cursor-49`)
  fireEvent.click(screen.getByRole("button", { name: "Previous" }))
  expect(await screen.findByText("job-0")).toBeVisible()
  expect(search()).toEqual({ status: "Failed", group: "lab" })
  expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled()
  // A new filter starts again at the first page.
  fireEvent.click(screen.getByRole("button", { name: "Next" }))
  await screen.findByText("second-page")
  await choose(screen.getByLabelText("Job status"), "All statuses")
  expect(search()).toEqual({ group: "lab" })
})

test("an unknown filter in a shared link is ignored", async () => {
  const fetch = mockAPI(member)
  history.replaceState({}, "", "/workloads/jobs?status=Bogus&type=job")
  render(<App />)
  expect(await screen.findByText("No jobs")).toBeVisible()
  expect(screen.getByLabelText("Job status")).toHaveTextContent("All statuses")
  expect(fetch.mock.calls.map(([url]) => url)).toContain("/api/v1/jobs?history=true&limit=51&group=lab")
})

test("a job row opens its own instance in the URL and closing returns to the filtered list", async () => {
  const path = "/api/v1/jobs?history=true&limit=51"
  const fetch = mockAPI(member, { [`${scoped(path)}&status=Running`]: [liveTrain], "/api/v1/jobs/train": liveTrain })
  history.replaceState({}, "", "/workloads/jobs?status=Running")
  const opened = render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  let drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByRole("button", { name: "Job actions" })).toBeEnabled()
  expect(location.pathname + location.search).toBe("/workloads/jobs/train?status=Running&uid=new&group=lab")
  expect(fetch.mock.calls.map(([url]) => url)).toContain("/api/v1/jobs/train?uid=new")
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?status=Running"))
  // The same link opened elsewhere pins the instance and still closes onto the filtered list.
  opened.unmount()
  history.replaceState({}, "", "/workloads/jobs/train?status=Running&uid=new&group=lab")
  render(<App />)
  drawer = within(await screen.findByRole("dialog", { name: "train" }))
  expect(await drawer.findByRole("button", { name: "Job actions" })).toBeEnabled()
  expect(fetch.mock.calls.map(([url]) => url)).toContain("/api/v1/jobs/train?uid=new")
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?status=Running&group=lab"))
  expect(await screen.findByLabelText("Job status")).toHaveTextContent("Running")
})

test.each([member, admin])("$role can navigate to personal workloads from the default page", async (me) => {
  mockAPI(me, { "/api/v1/jobs": [{ name: "my-training", status: "Running" }] })
  render(<App />)
  const link = await screen.findByRole("link", { name: "Workloads" })
  expect(location.pathname).toBe(me.role === "admin" ? "/admin/cluster" : "/overview")
  expect(link).toHaveAttribute("href", "/workloads")
  fireEvent.click(link)
  expect(await screen.findByRole("link", { name: "my-training" })).toBeVisible()
  expect(location.pathname).toBe("/workloads")
  expect(link).toHaveAttribute("aria-current", "page")
})

test.each([
  { me: member, narrow: false }, { me: member, narrow: true },
  { me: admin, narrow: false }, { me: admin, narrow: true },
])("$me.role has one sidebar account menu (narrow: $narrow)", async ({ me, narrow }) => {
  vi.stubGlobal("matchMedia", () => ({
    matches: narrow,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }))
  const fetch = mockAPI(me)
  render(<App />)
  const label = "Account menu for riley"
  if (narrow) {
    const toggle = await screen.findByRole("button", { name: "Open navigation" })
    expect(screen.queryByRole("button", { name: label })).toBeNull()
    fireEvent.click(toggle)
    expect(within(await screen.findByRole("dialog", { name: "Navigation" })).getByRole("button", { name: label })).toBeVisible()
  }
  const [trigger] = await screen.findAllByRole("button", { name: label })
  expect(screen.getAllByRole("button", { name: label })).toHaveLength(1)
  fireEvent.keyDown(trigger, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Sign out" }))
  expect(await screen.findByRole("heading", { name: "Sign in to Hephaestus" })).toBeVisible()
  expect(fetch).toHaveBeenCalledWith("/auth/logout", expect.objectContaining({ method: "POST" }))
  expect(streams).toHaveLength(1)
  await waitFor(() => expect(streams[0].close).toHaveBeenCalledOnce())
})

test("Artifacts tabs switch from datasets to models", async () => {
  history.replaceState({}, "", "/artifacts")
  const training = [{ id: "1", name: "training", owner: "riley", versions: [{ id: "v1", version: 1, status: "private" }, { id: "v2", version: 2, status: "approved" }] }]
  mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: training, total: 1 },
    [artifactPage("dataset", "group")]: { artifacts: [], total: 0 },
    [artifactPage("model")]: { artifacts: [{ id: "2", name: "weights", owner: "riley", versions: [{ id: "v2", version: 1, status: "approved" }] }], total: 1 },
  })
  render(<App />)
  expect(await screen.findByText("training")).toBeVisible()
  expect(screen.getAllByRole("row")).toHaveLength(2)
  await choose(screen.getByRole("combobox", { name: "Artifact visibility" }), "Group")
  expect(await screen.findByText("No matching artifacts")).toBeVisible()
  await choose(screen.getByRole("combobox", { name: "Artifact visibility" }), "All")
  fireEvent.mouseDown(screen.getByRole("tab", { name: "Model" }), { button: 0, ctrlKey: false })
  expect(screen.getByRole("tabpanel", { name: "Model" })).toBeVisible()
  expect(await screen.findByText("weights")).toBeVisible()
  expect(screen.queryByText("training")).toBeNull()
})

test("Artifacts preserve workspace import failure without offering archive retry", async () => {
  history.replaceState({}, "", "/artifacts?selected=training")
  mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: [], total: 0 },
    [scoped("/api/v1/artifacts/training")]: {
      id: "training", name: "training", owner: "riley", owned: true, creator: true,
      versions: [{
        id: "v1", version: 1, status: "private",
        import: { status: "failed", error: "Workspace import failed" },
      }],
    },
  })
  render(<App />)
  expect(await screen.findByText("Workspace import failed")).toBeVisible()
  expect(screen.getByText(/^failed$/i)).toBeVisible()
  expect(screen.queryByRole("button", { name: /upload archive|retry archive import|^import$/i })).toBeNull()
})

test.each(["zip", "tar.gz"])("Artifacts upload %s with transfer and confirmation retries", async (format) => {
  history.replaceState({}, "", "/artifacts")
  const base = "/api/v1/artifacts/training/uploads"
  const objectURL = "https://s3.example.test/archive"
  let importStatus: string | undefined
  const confirm = vi.fn()
    .mockImplementationOnce(() => Response.json({ message: "Confirm again" }, { status: 503 }))
    .mockImplementationOnce(() => Response.json({ message: "Upload expired" }, { status: 410 }))
  const start = vi.fn()
    .mockImplementationOnce(() => Response.json({ id: "upload", url: objectURL, headers: { "If-None-Match": ["*"], "Content-Length": ["4"] }, expires_at: "2099-01-01T00:00:00Z" }))
    .mockImplementationOnce(() => Response.json({ id: "new", url: objectURL, headers: {}, expires_at: "2099-01-01T00:00:00Z" }))
  const open = vi.fn()
  const header = vi.fn()
  const send = vi.fn()
  let finishUpload: () => void = () => { throw new Error("Upload did not start") }
  let failUpload: () => void = () => { throw new Error("Upload did not start") }
  vi.stubGlobal("XMLHttpRequest", class {
    open = open
    setRequestHeader = header
    status = 200
    upload: { onprogress?: (event: { loaded: number }) => void } = {}
    onload?: () => void
    onerror?: () => void
    send(file: File) {
      send(file)
      this.upload.onprogress?.({ loaded: 2 })
      finishUpload = () => this.onload?.()
      failUpload = () => this.onerror?.()
    }
  })
  mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: [{ id: "training", name: "training", owner: "riley", owned: true, creator: true, versions: [{ id: "v1", version: 1, status: "private" }] }], total: 1 },
    [scoped("/api/v1/artifacts/training")]: () => Response.json({
      id: "training", name: "training", owner: "riley", owned: true, creator: true,
      versions: [{ id: "v1", version: 1, status: "private", import: importStatus && {
        status: importStatus, error: importStatus === "failed" ? "Invalid archive contents" : undefined,
        can_retry_archive: importStatus === "failed",
      } }],
    }),
    [scoped("/api/v1/artifact-versions/v1/files")]: { entries: [{ name: "model.json", size: 2 }] },
    [`POST ${base}`]: start,
    [`POST ${base}/upload`]: confirm,
    [`POST ${base}/new`]: () => {
      importStatus = "importing"
      return Response.json({ job: "import-new" }, { status: 202 })
    },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "training" }))
  fireEvent.click(await versionAction("Upload archive"))
  const file = new File(["data"], `model.${format}`)
  fireEvent.change(screen.getByLabelText("Archive"), { target: { files: [file] } })
  fireEvent.click(screen.getByRole("button", { name: "Upload and import" }))
  expect(await screen.findByRole("progressbar")).toHaveAttribute("aria-valuenow", "50")
  expect(open).toHaveBeenCalledWith("PUT", objectURL)
  expect(header.mock.calls).toEqual([["If-None-Match", "*"]])
  failUpload()
  expect(await screen.findByText("Archive upload failed.")).toBeVisible()
  expect(screen.getByLabelText("Archive")).toBeDisabled()
  fireEvent.click(screen.getByRole("button", { name: "Retry upload" }))
  expect(send.mock.calls).toEqual([[file], [file]])
  expect(start).toHaveBeenCalledTimes(1)
  expect(confirm).not.toHaveBeenCalled()
  finishUpload()
  expect(await screen.findByText("Confirm again")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Confirm import" }))
  expect(await screen.findByText("Upload expired")).toBeVisible()
  expect(confirm).toHaveBeenCalledTimes(2)
  expect(send).toHaveBeenCalledTimes(2)
  fireEvent.click(screen.getByRole("button", { name: "Upload and import" }))
  await waitFor(() => expect(send).toHaveBeenCalledTimes(3))
  finishUpload()
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Upload archive" })).toBeNull())
  expect(start).toHaveBeenCalledTimes(2)
  expect(await screen.findByText(/^importing$/i)).toBeVisible()
  expect(screen.queryByRole("button", { name: "Browse" })).toBeNull()
  if (format === "tar.gz") {
    importStatus = "failed"
    expect(await screen.findByText("Invalid archive contents", {}, { timeout: 5000 })).toBeVisible()
    expect(await versionAction("Retry archive import")).not.toHaveAttribute("aria-disabled")
    expect(screen.queryByRole("button", { name: "Browse" })).toBeNull()
    return
  }
  importStatus = "imported"
  fireEvent.click(await screen.findByRole("button", { name: "Browse" }, { timeout: 5000 }))
  expect(await screen.findByText("model.json")).toBeVisible()
})

test("Artifacts listing pages on the server and sends its visibility filter", async () => {
  history.replaceState({}, "", "/artifacts")
  const row = (id: string) => ({ id, name: id, owner: "riley", versions: [{ id: `${id}-v1`, version: 1, status: "private" }] })
  mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: [row("first")], total: 51 },
    [scoped("/api/v1/artifacts?type=dataset&limit=50&offset=50")]: { artifacts: [row("second")], total: 51 },
    [artifactPage("dataset", "public")]: { artifacts: [row("released")], total: 1 },
  })
  render(<App />)
  expect(await screen.findByText("first")).toBeVisible()
  expect(screen.getByText("1–50 / 51")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(await screen.findByText("second")).toBeVisible()
  expect(screen.queryByText("first")).toBeNull()
  // A filter starts again at the first page of the artifacts the server selects.
  await choose(screen.getByRole("combobox", { name: "Artifact visibility" }), "Public")
  expect(await screen.findByText("released")).toBeVisible()
  expect(screen.queryByText("second")).toBeNull()
  expect(screen.getByText("1–1 / 1")).toBeVisible()
})

test("Artifacts starts on the first page when switching groups", async () => {
  history.replaceState({}, "", "/artifacts")
  const path = "/api/v1/artifacts?type=dataset&limit=50"
  const row = (name: string) => ({ id: name, name, owner: "riley", versions: [] })
  const fetch = mockAPI(member, {
    "/api/v1/groups": [...memberships, { id: "research", display_name: "Research", role: "member" }],
    [scoped(path + "&offset=0")]: { artifacts: [row("Lab first")], total: 51 },
    [scoped(path + "&offset=50")]: { artifacts: [row("Lab second")], total: 51 },
    [path + "&offset=0&group=research"]: { artifacts: [row("Research only")], total: 1 },
    [path + "&offset=50&group=research"]: { artifacts: [], total: 1 },
  })
  render(<App />)
  await screen.findByText("Lab first")
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(await screen.findByText("51–51 / 51")).toBeVisible()
  fireEvent.keyDown(screen.getByRole("button", { name: "Group Lab" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Research research" }))
  expect(await screen.findByText("Research only")).toBeVisible()
  expect(screen.getByText("1–1 / 1")).toBeVisible()
  expect(fetch.mock.calls.map(([url]) => url)).not.toContain(path + "&offset=50&group=research")
})

test("Artifacts dialogs support cancellation, retries, and list refresh", async () => {
  history.replaceState({}, "", "/artifacts")
  const base = "/api/v1/artifacts"
  const training = { id: "training-id", name: "training", owner: "riley", owned: true, creator: true, versions: [{ id: "v1", version: 1, status: "private" }] }
  const copying = { ...training, id: "copying-id", name: "copying-data", versions: [{ id: "copy-v1", version: 1, status: "copying" }] }
  const items = [training, copying]
  const fetch = mockAPI(member, {
    [artifactPage("dataset")]: () => Response.json({ artifacts: items, total: items.length }),
    [scoped(`${base}/training-id`)]: () => Response.json(training),
    [scoped(`${base}/copying-id`)]: copying,
  })
  const read = fetch.getMockImplementation()!
  let failImport = true
  let failVersion = true
  fetch.mockImplementation(async (input, init) => {
    const path = String(input)
    if (path === base && init?.method === "POST") {
      items.push({ ...training, id: "new-id", name: "new-data", versions: [{ id: "new-v1", version: 1, status: "private" }] })
    } else if (path === `${base}/training-id/import` && init?.method === "POST" && failImport) {
      failImport = false
      return Response.json({ message: "Source unavailable" }, { status: 409 })
    } else if (path === `${base}/training-id/publish` && init?.method === "POST") {
      training.versions[0].status = "pending_approval"
    } else if (path === `${base}/training-id/versions` && init?.method === "POST") {
      if (failVersion) {
        failVersion = false
        return Response.json({ message: "Version unavailable" }, { status: 409 })
      }
      training.versions.push({ id: "v2", version: 2, status: "private" })
    } else if (path === `${base}/training-id` && init?.method === "DELETE") {
      items.splice(items.indexOf(training), 1)
    }
    return read(input, init)
  })
  render(<App />)

  const row = () => within(screen.getByRole("row", { name: /^v1 / }))
  const dialog = () => within(screen.getByRole("dialog"))
  const details = dialog

  fireEvent.click(await screen.findByRole("button", { name: "Create dataset" }))
  // The owning group is offered under its display name.
  expect(dialog().getByRole("combobox", { name: "Owner" })).toHaveTextContent("Private")
  fireEvent.change(dialog().getByLabelText("Artifact name"), { target: { value: "new-data" } })
  fireEvent.click(dialog().getByRole("button", { name: "Create dataset" }))
  expect(await screen.findByText("new-data")).toBeVisible()
  expect(screen.queryByText("Version unavailable")).toBeNull()
  expect(fetch).toHaveBeenCalledWith(base, expect.objectContaining({ method: "POST", body: JSON.stringify({ name: "new-data", type: "dataset" }) }))

  fireEvent.click(await screen.findByRole("button", { name: "copying-data" }))
  expect(await details().findByRole("button", { name: "Delete" })).toBeDisabled()
  fireEvent.click(details().getByRole("button", { name: "Close" }))
  fireEvent.click(await screen.findByRole("button", { name: "training" }))
  fireEvent.click(await details().findByRole("button", { name: "New version" }))
  expect(await screen.findByText("Version unavailable")).toBeVisible()

  fireEvent.click(await versionAction("Import"))
  const source = dialog().getByLabelText("Import source")
  fireEvent.change(source, { target: { value: "workspace:training" } })
  fireEvent.click(dialog().getByRole("button", { name: "Cancel" }))
  expect(screen.queryByRole("dialog", { name: "Import artifact" })).toBeNull()
  await waitFor(() => expect(row().getByRole("button", { name: "Version v1 actions" })).toHaveFocus())
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain(`${base}/training-id/import`)

  fireEvent.click(await versionAction("Import"))
  const retrySource = dialog().getByLabelText("Import source")
  expect(retrySource).toHaveValue("")
  fireEvent.change(retrySource, { target: { value: "workspace:training" } })
  fireEvent.click(dialog().getByRole("button", { name: "Start import" }))
  expect(await dialog().findByText("Source unavailable")).toBeVisible()
  expect(retrySource).toHaveValue("workspace:training")
  fireEvent.click(dialog().getByRole("button", { name: "Start import" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Import artifact" })).toBeNull())
  expect(fetch).toHaveBeenCalledWith(`${base}/training-id/import`, expect.objectContaining({ method: "POST", body: JSON.stringify({ version: 1, source: "workspace:training", group: "lab" }) }))

  fireEvent.click(await versionAction("Publish"))
  expect(await row().findByText("Pending approval")).toBeVisible()
  expect(fetch).toHaveBeenCalledWith(`${base}/training-id/publish`, expect.objectContaining({ method: "POST", body: JSON.stringify({ version: 1 }) }))
  fireEvent.click(details().getByRole("button", { name: "New version" }))
  await screen.findByRole("row", { name: /^v2 / })
  const latest = details()
  fireEvent.click(latest.getByRole("button", { name: "Delete" }))
  fireEvent.click(dialog().getByRole("button", { name: "Cancel" }))
  await waitFor(() => expect(latest.getByRole("button", { name: "Delete" })).toHaveFocus())
  expect(fetch.mock.calls.some(([path, init]) => path === `${base}/training-id` && init?.method === "DELETE")).toBe(false)
  fireEvent.click(latest.getByRole("button", { name: "Delete" }))
  fireEvent.click(dialog().getByRole("button", { name: "Delete" }))
  await waitFor(() => expect(screen.queryByText("training")).toBeNull())
  await waitFor(() => expect(screen.getByRole("button", { name: "Create dataset" })).toHaveFocus())

  items.splice(0)
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  expect(await screen.findByText("No datasets")).toBeVisible()
})

test("Artifacts import retains its original group when the selected group changes", async () => {
  history.replaceState({}, "", "/artifacts")
  const path = "/api/v1/artifacts?type=dataset&limit=50&offset=0"
  const fetch = mockAPI(member, {
    "/api/v1/groups": [{ id: "lab", display_name: "Lab", role: "member", default: true, status: "active" }, { id: "research", display_name: "Research", role: "member", status: "active" }],
    [scoped(path)]: { artifacts: [{ id: "a", name: "Lab data", owner: "group/lab", owned: true, creator: true, versions: [{ id: "v1", version: 1, status: "private" }] }], total: 1 },
    [path + "&group=research"]: { artifacts: [{ id: "b", name: "Research data", owner: "group/research", owned: true, creator: true, versions: [{ id: "v2", version: 1, status: "private" }] }], total: 1 },
    [scoped("/api/v1/artifacts/a")]: { id: "a", name: "Lab data", owner: "group/lab", owned: true, creator: true, versions: [{ id: "v1", version: 1, status: "private" }] },
    "/api/v1/artifacts/a?group=research": () => Response.json({ message: "Artifact unavailable" }, { status: 404 }),
    "/api/v1/artifacts/a/import": {},
  })
  const client = new QueryClient()
  function View({ group }: { group: string }) {
    const scope = useGroupScope(false)
    return <Artifacts me={{ ...member, role: "member" }} refresh={() => {}} group={group} scope={scope} />
  }
  const view = (group: string) => <QueryClientProvider client={client}><MemoryRouter><View group={group} /></MemoryRouter></QueryClientProvider>
  const { rerender } = render(view("lab"))
  fireEvent.click(await screen.findByRole("button", { name: "Lab data" }))
  fireEvent.click(await versionAction("Import"))
  rerender(view("research"))
  expect(await screen.findByText("Research data")).toBeInTheDocument()
  expect(screen.getByText("Lab data v1")).toBeVisible()
  fireEvent.change(screen.getByLabelText("Import source"), { target: { value: "workspace:data" } })
  fireEvent.click(screen.getByRole("button", { name: "Start import" }))
  await waitFor(() => {
    const request = fetch.mock.calls.find(([url, init]) => url === "/api/v1/artifacts/a/import" && init?.method === "POST")
    expect(JSON.parse(String(request?.[1]?.body))).toEqual({ version: 1, source: "workspace:data", group: "lab" })
  })
})

test("an artifact the caller manages without filling shows management only", async () => {
  history.replaceState({}, "", "/artifacts?selected=shared")
  mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: [{ id: "shared", name: "shared", owner: "group/lab", owned: true, versions: [{ id: "v1", version: 1, status: "private" }] }], total: 1 },
    [scoped("/api/v1/artifacts/shared")]: { id: "shared", name: "shared", owner: "group/lab", owned: true, versions: [{ id: "v1", version: 1, status: "private" }] },
  })
  render(<App />)
  const sheet = within(await screen.findByRole("dialog", { name: "shared" }))
  // A group administrator manages the artifact but its versions are filled by their creator.
  expect(sheet.getByRole("button", { name: "Delete" })).toBeVisible()
  expect(sheet.queryByRole("button", { name: "New version" })).toBeNull()
})

test("Artifact files navigate folders and paginate", async () => {
  history.replaceState({}, "", "/artifacts?selected=weights")
  const files = "/api/v1/artifact-versions/v3/files"
  mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: [], total: 0 },
    [scoped("/api/v1/artifacts/weights")]: { id: "weights", name: "weights", owner: "group/lab",
      versions: [{ id: "v3", version: 3, status: "approved" }] },
    [scoped(files)]: { entries: [{ name: "data", directory: true }, { name: "empty", directory: true },
      { name: "restricted", directory: true }] },
    [scoped(files + "?path=empty")]: { entries: [] },
    [scoped(files + "?path=restricted")]: () => Response.json({ message: "Access denied" }, { status: 403 }),
    [scoped(files + "?path=data")]: { entries: [{ name: "large.json", size: 32769 }], next: 50 },
    [scoped(files + "?path=data&offset=50")]: { entries: [
      { name: "small.json", size: 2 }, { name: "empty.txt", size: 0 }, { name: "missing.txt", size: 10 },
    ] },
    [scoped(files + "?path=data%2Fsmall.json&preview=true")]: { text: "{}" },
    [scoped(files + "?path=data%2Fempty.txt&preview=true")]: { text: "" },
    [scoped(files + "?path=data%2Fmissing.txt&preview=true")]: () => Response.json({ message: "File unavailable" }, { status: 404 }),
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Browse" }))
  expect(await screen.findByRole("dialog", { name: "weights v3 files" })).toBeVisible()
  const fileList = screen.getByRole("region", { name: "File list" })
  async function activate(name: string) {
    const button = await within(screen.getByRole("dialog", { name: "weights v3 files" })).findByRole("button", { name })
    button.focus()
    fileList.scrollTop = 40
    // Native keyboard activation dispatches a click with detail 0.
    fireEvent.click(button, { detail: 0 })
    expect(fileList).toHaveFocus()
    expect(fileList.scrollTop).toBe(0)
  }
  await activate("empty")
  expect(await screen.findByText("No files")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Root" }))
  fireEvent.click(await screen.findByRole("button", { name: "restricted" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("Access denied")
  fireEvent.click(screen.getByRole("button", { name: "Root" }))
  fireEvent.click(await screen.findByRole("button", { name: "data" }))
  expect(await screen.findByText("32 KiB")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "large.json" }))
  expect(screen.getByRole("alert")).toHaveTextContent("32 KiB")
  await activate("Next page")
  fireEvent.click(await screen.findByRole("button", { name: "small.json" }))
  expect(await screen.findByText("{}")).toBeVisible()
  expect(screen.getByRole("button", { name: "Copy" })).toBeEnabled()
  fireEvent.click(screen.getByRole("button", { name: "empty.txt" }))
  expect(await screen.findByText("Empty file")).toBeVisible()
  expect(screen.getByRole("button", { name: "Copy" })).toBeDisabled()
  fireEvent.click(screen.getByRole("button", { name: "missing.txt" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("File unavailable")
  expect(screen.getByRole("button", { name: "Copy" })).toBeDisabled()
  await activate("Previous page")
  expect(await screen.findByRole("button", { name: "large.json" })).toBeVisible()
})

test.each([["devpods", "Create DevPod"], ["jobs", "Create Job"]])(
  "Artifacts version opens %s creation and restores the binding on refresh", async (kind, action) => {
    history.replaceState({}, "", "/artifacts?selected=weights")
    const artifact = { id: "weights", name: "weights", owner: "group/lab", description: "Model weights",
      versions: [{ id: "v3", version: 3, status: "approved" }] }
    let available = true
    const fetch = mockAPI(member, {
      ...devPodCatalog,
      [artifactPage("dataset")]: { artifacts: [], total: 0 },
      [scoped("/api/v1/artifacts/weights")]: artifact,
      [scoped("/api/v1/artifacts?limit=100")]: () => Response.json({ artifacts: available ? [artifact] : [], total: Number(available) }),
    })
    const view = render(<App />)
    expect(await screen.findByText("Model weights")).toBeVisible()
    expect(screen.queryByRole("button", { name: "New version" })).toBeNull()
    fireEvent.click(await versionAction(action))
    expect(location.pathname).toBe(`/workloads/${kind}`)
    expect(await within(await screen.findByRole("dialog", { name: action })).findByText("group/lab/weights@v3")).toBeVisible()
    view.unmount()
    render(<App />)
    const dialog = within(await screen.findByRole("dialog", { name: action }))
    expect(await dialog.findByText("group/lab/weights@v3")).toBeVisible()
    await chooseCombobox("Image", /^pytorch/, "torch")
    await chooseCombobox("Flavor", /^gpu-large$/)
    fireEvent.change(dialog.getByLabelText("Mount path"), { target: { value: "/weights" } })
    if (kind === "jobs") fireEvent.change(dialog.getByLabelText(/Command arguments/), { target: { value: "train" } })
    available = false
    fireEvent.click(dialog.getByRole("button", { name: action }))
    expect(await dialog.findByText("This artifact version is unavailable in the selected group.")).toBeVisible()
    expect(fetch.mock.calls.some(([path, init]) => path === `/api/v1/${kind}` && init?.method === "POST")).toBe(false)
    fireEvent.click(dialog.getByRole("button", { name: "Cancel" }))
    expect(location.search).toBe("?group=lab")
  },
)

test("Artifact approvals sort before paginating the pending queue", async () => {
  history.replaceState({}, "", "/admin/artifacts")
  mockAPI(admin, {
    "/api/v1/admin/artifacts/pending": Array.from({ length: 51 }, (_, version) => ({
      id: `v${version + 1}`, name: "training", owner: "riley", version: version + 1, type: "dataset",
    })),
  })
  render(<App />)
  expect(await screen.findByRole("button", { name: "Approve training v1" })).toBeVisible()
  expect(screen.queryByRole("button", { name: "Approve training v51" })).toBeNull()
  const sort = screen.getByRole("button", { name: "Version" })
  fireEvent.click(sort)
  if (sort.closest("th")?.getAttribute("aria-sort") === "ascending") fireEvent.click(sort)
  expect(await screen.findByRole("button", { name: "Approve training v51" })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(await screen.findByRole("button", { name: "Approve training v1" })).toBeVisible()
  expect(screen.queryByRole("button", { name: "Approve training v51" })).toBeNull()
})

test("Artifacts approvals refresh decisions and report policy failures", async () => {
  history.replaceState({}, "", "/admin/artifacts")
  const pending = [
    { id: "v1", name: "training", owner: "riley", version: 1, type: "dataset" },
    { id: "v2", name: "weights", owner: "riley", version: 2, type: "model" },
  ]
  const settings = { require_public_approval: true }
  const settingsPath = "/api/v1/admin/storage/settings"
  const fetch = mockAPI(admin, { "/api/v1/admin/artifacts/pending": pending, [settingsPath]: settings })
  const read = fetch.getMockImplementation()!
  let failPolicy = true
  fetch.mockImplementation(async (input, init) => {
    const path = String(input)
    if (init?.method === "POST" && (path === "/api/v1/admin/artifacts/v1/approve" || path === "/api/v1/admin/artifacts/v2/reject")) pending.shift()
    if (path === settingsPath && init?.method === "PATCH") {
      if (failPolicy) {
        failPolicy = false
        return Response.json({ message: "Policy update failed" }, { status: 409 })
      }
      settings.require_public_approval = JSON.parse(String(init.body)).require_public_approval
    }
    return read(input, init)
  })
  render(<App />)
  const artifactSort = await screen.findByRole("button", { name: "Artifact" })
  fireEvent.click(artifactSort)
  expect(artifactSort.closest("th")).toHaveAttribute("aria-sort", "ascending")
  fireEvent.click(await screen.findByRole("button", { name: "Approve training v1" }))
  await waitFor(() => expect(screen.queryByRole("button", { name: "Approve training v1" })).toBeNull())
  fireEvent.keyDown(screen.getByRole("button", { name: "Actions for weights v2" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Reject" }))
  const reject = within(await screen.findByRole("dialog", { name: "Reject weights v2?" }))
  expect(fetch.mock.calls.some(([path]) => path === "/api/v1/admin/artifacts/v2/reject")).toBe(false)
  fireEvent.click(reject.getByRole("button", { name: "Reject" }))
  expect(await screen.findByText("No pending requests")).toBeVisible()
  const toggle = await screen.findByRole("switch", { name: "Require approval for public publishing" })
  await waitFor(() => expect(toggle).toBeEnabled())
  fireEvent.click(toggle)
  expect(await screen.findByText("Policy update failed")).toBeVisible()
  expect(toggle).toBeChecked()
  fireEvent.click(toggle)
  await waitFor(() => expect(toggle).not.toBeChecked())
  expect(screen.queryByText("Policy update failed")).toBeNull()
})

test("admins can edit a catalog image", async () => {
  history.replaceState({}, "", "/admin/catalog")
  const fetch = mockAPI(admin, {
    "/api/v1/admin/catalog": { images: [{ name: "studio", image: "alpine:3" }], flavors: [] },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit studio" }))
  fireEvent.change(screen.getByRole("textbox", { name: "Container image" }), { target: { value: "alpine:edge" } })
  const ports = screen.getByRole("textbox", { name: /Default ports/ })
  fireEvent.change(ports, { target: { value: "abc" } })
  fireEvent.click(screen.getByRole("button", { name: "Save image" }))
  expect(await screen.findByText(/unique integers between 1024 and 65535/)).toBeVisible()
  expect(fetch.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false)
  fireEvent.change(ports, { target: { value: "8080" } })
  const command = screen.getByRole("textbox", { name: /DevPod command/ })
  fireEvent.change(command, { target: { value: "[" } })
  fireEvent.click(screen.getByRole("button", { name: "Save image" }))
  expect(await screen.findByText("Enter a JSON array of strings.")).toBeVisible()
  expect(command).toHaveAccessibleDescription("Enter a JSON array of strings.")
  fireEvent.change(command, { target: { value: '["sleep", "60"]' } })
  fireEvent.click(screen.getByRole("button", { name: "Save image" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/images/studio", expect.objectContaining({
    method: "PUT", body: expect.stringContaining("alpine:edge"),
  })))
})

test("refresh keeps data on server errors and hides it on client errors", async () => {
  function Result() {
    const query = useQuery<string>("/result")
    return <>
      <button onClick={() => void query.refetch()}>Refresh result</button>
      <QueryState query={query}><p>{query.data}</p></QueryState>
    </>
  }
  vi.stubGlobal("fetch", vi.fn()
    .mockResolvedValueOnce(Response.json("Earlier result"))
    .mockResolvedValueOnce(new Response(null, { status: 503 }))
    .mockResolvedValueOnce(new Response(null, { status: 403 }))
    .mockResolvedValueOnce(Response.json("Recovered result")))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Result /></QueryClientProvider>)
  expect(await screen.findByText("Earlier result")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Refresh result" }))
  expect(await screen.findByText("Request failed (503).")).toBeVisible()
  expect(screen.getByText("Earlier result")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Refresh result" }))
  expect(await screen.findByText("Request failed (403).")).toBeVisible()
  expect(screen.queryByText("Earlier result")).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "Refresh result" }))
  expect(await screen.findByText("Recovered result")).toBeVisible()
  expect(screen.queryByText("Request failed (403).")).toBeNull()
})

test("Overview links to active workloads and keeps connection commands behind Connect", async () => {
  const writeText = vi.fn(async (_text: string) => {})
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  const fetch = mockAPI(member, {
    [scoped("/api/v1/usage")]: { active_jobs: 1, active_devpods: 1, active_workflows: 1 },
  })
  render(<App />)
  const active = await screen.findByRole("link", { name: "Active Workloads" })
  expect(active).toHaveAttribute("href", "/workloads")
  expect(await within(active).findByText("3")).toBeVisible()
  expect(screen.getByRole("link", { name: "Credit Balance" })).toHaveAttribute("href", "/billing")
  expect(screen.getByRole("link", { name: "Monthly Spend" })).toHaveAttribute("href", "/billing")
  const connect = screen.getByRole("button", { name: "Connect" })
  expect(connect).toHaveAttribute("aria-expanded", "false")
  expect(screen.queryByText("heph skills install")).not.toBeInTheDocument()
  fireEvent.click(connect)
  expect(connect).toHaveAttribute("aria-expanded", "true")
  for (const [label, value] of [["CLI login", `heph login ${location.origin}`], ["Agent skills", "heph skills install"], ["heph.yaml", "profiles:\n  train:\n    setup: pip install numpy\n    run: python train.py"], ["Remote MCP", `${location.origin}/mcp`]]) {
    const snippet = screen.getByText(value, { normalizer: (text) => text })
    expect(snippet).toBeVisible()
    expect(snippet).toHaveClass("whitespace-pre-wrap")
    fireEvent.click(screen.getByRole("button", { name: `Copy ${label}` }))
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith(value))
  }
  fireEvent.click(active)
  expect(await screen.findByRole("heading", { level: 1, name: "Workloads" })).toBeVisible()
})

test("Overview lists running and blocked workloads first and drops the Namespace card", async () => {
  const sweep = { name: "sweep", uid: "sweep-uid", kind: "job", status: "Queued", group: "lab", pods: [], admission: { admitted: false, reason: "Pending", message: "Waiting for quota" } }
  const fetch = mockAPI(member, {
    "/api/v1/jobs": [
      { name: "train", uid: "train-uid", kind: "job", status: "Running", group: "lab", pods: [] },
      sweep,
      { name: "boot", uid: "boot-uid", kind: "job", status: "Pending", group: "lab", pods: [] },
      { name: "done", uid: "done-uid", kind: "job", status: "Succeeded", group: "lab", pods: [] },
      { name: "other", uid: "other-uid", kind: "job", status: "Running", group: "research", pods: [] },
    ],
    "/api/v1/jobs/sweep": sweep,
    "/api/v1/devpods": [
      { name: "studio", uid: "studio", status: "Running", group: "lab" },
      { name: "hold", uid: "hold", status: "Stopped", stop_reason: "billing_hold", group: "lab" },
      { name: "crash", uid: "crash", status: "Failed", group: "lab" },
      { name: "nap", uid: "nap", status: "Stopped", stop_reason: "idle", group: "lab" },
      { name: "off", uid: "off", status: "Stopped", stop_reason: "manual", group: "lab" },
      { name: "away", uid: "away", status: "Running", group: "research" },
    ],
    "/api/v1/workflows": [
      { name: "pipeline", status: "Running", group: "lab" },
      { name: "wait", status: "Pending", group: "lab" },
      { name: "lost", status: "Failed", group: "lab" },
      { name: "away", status: "Running", group: "research" },
    ],
  })
  render(<App />)
  const running = within(await screen.findByRole("region", { name: "Running" }))
  const blocked = within(screen.getByRole("region", { name: "Blocked" }))
  expect(await running.findAllByRole("link")).toHaveLength(3)
  expect(running.getAllByRole("row").slice(1).map((row) => within(row).getAllByRole("cell").map((cell) => cell.textContent))).toEqual([
    ["train", "Job", "Running"],
    ["studio", "DevPod", "Running"],
    ["pipeline", "Workflow", "Running"],
  ])
  expect(blocked.getAllByRole("row").slice(1).map((row) => within(row).getAllByRole("cell").map((cell) => cell.textContent))).toEqual([
    ["sweep", "Job", "Queued", "Waiting for quota"],
    ["boot", "Job", "Pending", "—"],
    ["hold", "DevPod", "StoppedBilling hold", "—"],
    ["crash", "DevPod", "Failed", "—"],
    ["wait", "Workflow", "Pending", "—"],
  ])
  expect(screen.getByRole("link", { name: "train" })).toHaveAttribute("href", "/workloads/jobs/train?uid=train-uid&group=lab")
  expect(screen.getByRole("link", { name: "hold" })).toHaveAttribute("href", "/workloads/devpods/hold")
  expect(screen.queryByText("Namespace")).toBeNull()
  expect(screen.getAllByRole("heading", { level: 2 }).slice(0, 2).map((heading) => heading.textContent)).toEqual(["Running", "Blocked"])
  expect(fetch.mock.calls.map(([path]) => path)).toEqual(expect.arrayContaining(["/api/v1/jobs", "/api/v1/devpods", "/api/v1/workflows"]))

  fireEvent.click(screen.getByRole("link", { name: "sweep" }))
  const drawer = within(await screen.findByRole("dialog", { name: "sweep" }))
  expect(await drawer.findByText(/Waiting for quota/)).toBeVisible()
  expect(location.pathname + location.search).toBe("/workloads/jobs/sweep?uid=sweep-uid&group=lab")
  fireEvent.click(drawer.getByRole("button", { name: "Close" }))
  await waitFor(() => expect(location.pathname).toBe("/overview"))
  expect(screen.getByRole("region", { name: "Running" })).toBeVisible()
})

test("Overview reports workloads it cannot read", async () => {
  mockAPI(member, { "/api/v1/jobs": () => Response.json({ error: { message: "Jobs unavailable" } }, { status: 500 }) })
  render(<App />)
  expect(await screen.findByText("Jobs unavailable")).toBeVisible()
  expect(screen.queryByRole("region", { name: "Running" })).toBeNull()
  expect(screen.queryByRole("region", { name: "Blocked" })).toBeNull()
})

test("Overview without active workloads says so in both lists", async () => {
  mockAPI(member)
  render(<App />)
  const running = within(await screen.findByRole("region", { name: "Running" }))
  expect(await running.findByText("No running workloads")).toBeVisible()
  expect(within(screen.getByRole("region", { name: "Blocked" })).getByText("No blocked workloads")).toBeVisible()
})

test("admins land on Cluster & GPUs and navigate the sidebar", async () => {
  mockAPI(admin, {
    "/api/v1/admin/cluster": {
      nodes: [{ name: "worker", ready: true, gpu_allocatable: "4" }],
      queues: [{ name: "default", pending_workloads: 2, reserving_workloads: 8, admitted_workloads: 5,
        nominal_quota: { standard: { cpu: "4000m" } }, usage: { standard: { cpu: "500m" } } }],
      hami: { enabled: true, gpus: [{ node: "worker", device_uuid: "GPU-1", memory_allocated_bytes: 2 ** 30, memory_total_bytes: 8 * 2 ** 30 }] },
    },
    "/api/v1/admin/tenants": { tenants },
  })
  render(<App />)
  expect(await screen.findByRole("heading", { level: 1, name: "Cluster & GPUs" })).toBeVisible()
  expect(location.pathname).toBe("/admin/cluster")
  expect(within(await screen.findByRole("group", { name: "Active Tenants" })).getByText("1")).toBeVisible()
  expect(within(screen.getByRole("group", { name: "Queue Workloads" })).getByText("10")).toBeVisible()
  const nodes = await screen.findByRole("list", { name: "Nodes" })
  expect(within(nodes).getByRole("img", { name: /^GPU 0 GPU-1: 13% reserved/ })).toBeVisible()
  expect(within(await screen.findByRole("group", { name: "Free GPUs" })).getByText("0 / 4")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "default" }))
  const quota = within(await screen.findByRole("dialog", { name: "default" }))
  expect(quota.getByText("0.5 cores / 4 cores")).toBeVisible()
  fireEvent.click(quota.getByRole("button", { name: "Close" }))
  expect(screen.getByRole("navigation", { name: "Admin" })).toBeVisible()
  const navigation = screen.getByRole("navigation", { name: "Workspace" })
  fireEvent.click(within(navigation).getByRole("link", { name: "Overview" }))
  expect(location.pathname).toBe("/overview")
  expect(await screen.findByRole("heading", { level: 1, name: "Overview" })).toBeVisible()
  cleanup()
  render(<App />)
  expect(await screen.findByRole("navigation", { name: "Workspace" })).toBeVisible()
})

test("tenant search and the account status filter list matching users", async () => {
  history.replaceState({}, "", "/admin/tenants")
  mockAPI(admin, {
    "/api/v1/admin/tenants": { tenants: [...tenants,
      { ...tenants[0], id: "mail", username: "morgan", email: "morgan@lee.example", namespace: "morgan-labs" },
    ] },
  })
  render(<App />)
  const table = within(await screen.findByRole("table"))
  // A user carries neither a queue binding nor a balance: both belong to groups.
  expect(table.getAllByRole("columnheader").map((header) => header.textContent)).toEqual(["User", "Source", "Role", "Status", "Actions"])
  const search = screen.getByRole("searchbox", { name: "Search users" })
  // The search reads the username, email and namespace.
  fireEvent.change(search, { target: { value: "LEE.example" } })
  expect(await screen.findByRole("row", { name: /^morgan / })).toBeVisible()
  fireEvent.change(search, { target: { value: "morgan-labs" } })
  expect(screen.getByRole("row", { name: /^morgan / })).toBeVisible()
  fireEvent.change(search, { target: { value: "LEE" } })
  expect(screen.queryByRole("row", { name: /riley/ })).toBeNull()
  expect(screen.getByRole("row", { name: /^lee / })).toBeVisible()
  const status = screen.getByRole("combobox", { name: "Account status" })
  fireEvent.keyDown(status, { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "Suspended" }))
  // Nothing matches both: the empty state offers the way back instead of a primary action.
  expect(screen.getByText("No matching filters")).toBeVisible()
  expect(screen.getByRole("button", { name: "Clear filters" })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }))
  expect(screen.getByRole("row", { name: /^riley / })).toBeVisible()
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull()
  expect(search).toHaveValue("")
  expect(status).toHaveTextContent("All")
})

test("a failed tenant list reports its error instead of an empty table", async () => {
  history.replaceState({}, "", "/admin/tenants")
  mockAPI(admin, { "/api/v1/admin/tenants": Response.json({ error: { message: "Directory unavailable" } }, { status: 500 }) })
  render(<App />)
  expect(await screen.findByText("Directory unavailable")).toBeVisible()
  expect(screen.queryByRole("table")).toBeNull()
})

test("tenant table sorts from its headers and pages long directories", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const extra = Array.from({ length: 48 }, (_, index) => ({ id: `user-${index}`, username: `user-${index}`, auth_source: "local", status: "active", role: "member" }))
  mockAPI(admin, { "/api/v1/admin/tenants": { tenants: [...tenants, ...extra] } })
  render(<App />)
  const table = () => within(screen.getByRole("table"))
  const usernames = () => table().getAllByRole("row").slice(1).map((row) => within(row).getAllByRole("cell")[0].textContent)
  await screen.findByRole("row", { name: /^riley / })
  expect(screen.getByText("1–50 / 51")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(screen.getByText("51–51 / 51")).toBeVisible()
  expect(usernames()).toEqual(["user-47"])

  const user = table().getByRole("columnheader", { name: "User" })
  // Each sortable header is a button, so the keyboard reaches it.
  expect(user).not.toHaveAttribute("aria-sort")
  fireEvent.click(within(user).getByRole("button", { name: "User" }))
  // Sorting starts again from the first page.
  expect(await screen.findByText("1–50 / 51")).toBeVisible()
  expect(user).toHaveAttribute("aria-sort", "ascending")
  expect(usernames().slice(0, 4)).toEqual(["avery", "lee", "riley", "user-0"])
  fireEvent.click(within(user).getByRole("button", { name: "User" }))
  expect(user).toHaveAttribute("aria-sort", "descending")
  expect(usernames().slice(0, 3)).toEqual(["user-47", "user-46", "user-45"])
  // The status filter narrows the rows and the count with it.
  fireEvent.keyDown(screen.getByRole("combobox", { name: "Account status" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "Pending" }))
  // The filter keeps the chosen order.
  expect(usernames()).toEqual(["lee", "avery"])
  expect(screen.queryByRole("button", { name: "Previous page" })).toBeNull()
})

test("catalog shows hourly and monthly prices and defaults to supported workload kinds", async () => {
  history.replaceState({}, "", "/admin/catalog")
  mockAPI(admin, {
    "/api/v1/admin/catalog": { flavors: [
      { name: "fixed", cpu: "2", memory: "1Gi", hourly_rate_micros: 250_000 },
      { name: "unit", cpu: "2", memory: "1Gi" },
    ] },
    "/api/v1/admin/billing/summary": { currency: "USD", rate_card: { cpu_core_hour_micros: 100_000, memory_gib_hour_micros: 50_000, gpu_hour_micros: 0 } },
  })
  render(<App />)
  for (const name of ["fixed", "unit"]) {
    await waitFor(() => {
      const row = within(screen.getByRole("row", { name: new RegExp(name) }))
      expect(row.getByText("$0.25")).toBeVisible()
      expect(row.getByText("$182.50")).toBeVisible()
    })
  }
  fireEvent.click(screen.getByRole("button", { name: "Add flavor" }))
  expect(screen.getByRole("textbox", { name: "Supported kinds" })).toHaveValue("job, devpod, workflow")
  // A flavor no longer selects a queue: every flavor of a group shares its ClusterQueue.
  expect(screen.queryByLabelText("Local queue")).toBeNull()
  // Resources are a number and a unit, and the rate an amount per hour in the rate card's currency.
  const dialog = within(screen.getByRole("dialog", { name: "Add flavor" }))
  expect(dialog.getByLabelText("CPU")).toHaveValue("")
  expect(dialog.getByRole("combobox", { name: "CPU unit" })).toHaveTextContent("Cores")
  expect(dialog.getByLabelText("Memory")).toHaveValue("")
  expect(dialog.getByRole("combobox", { name: "Memory unit" })).toHaveTextContent("GiB")
  expect(dialog.getByLabelText("Hourly rate (USD/h)")).toHaveAttribute("placeholder", "Use unit rates")
  expect(dialog.queryByLabelText(/JSON/)).toBeNull()
})

// Radix keeps a closing sheet mounted while its exit animation runs; jsdom computes no
// animations, so lend detail sheets one that switches with data-state (Radix unmounts at
// once when the closing animation equals the one it saw at mount) and end it by hand.
function stubSheetAnimation() {
  const realStyle = window.getComputedStyle.bind(window)
  return vi.spyOn(window, "getComputedStyle").mockImplementation((element, pseudo) => {
    const declaration = realStyle(element, pseudo)
    if (element instanceof Element && element.hasAttribute("data-detail")) {
      Object.defineProperty(declaration, "animationName", {
        configurable: true,
        get: () => element.getAttribute("data-state") === "closed" ? "slide-out-to-right" : "slide-in-from-right",
      })
    }
    return declaration
  })
}

test("a flavor's detail sheet survives its row menu and slides out on Escape", async () => {
  history.replaceState({}, "", "/admin/catalog")
  mockAPI(admin, {
    "/api/v1/admin/catalog": { flavors: [gpuFlavor] },
    "/api/v1/admin/billing/summary": { currency: "USD" },
  })
  const styles = stubSheetAnimation()
  render(<App />)
  const row = within(await screen.findByRole("row", { name: /vgpu-8g-25c/ }))
  const actions = row.getByRole("button", { name: `Actions for ${gpuFlavor.name}` })
  fireEvent.keyDown(actions, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "View details" }))
  const sheet = await screen.findByRole("dialog", { name: gpuFlavor.name })
  expect(new URLSearchParams(location.search).get("selected")).toBe(`flavor:${gpuFlavor.name}`)
  // The row menu's focus-return to its trigger must not dismiss the sheet it just opened.
  await waitFor(() => expect(document.activeElement).toBe(actions))
  expect(sheet).toBeVisible()
  // Closing keeps the details on screen for the slide-out and only then removes them.
  fireEvent.keyDown(sheet, { key: "Escape" })
  expect(new URLSearchParams(location.search).get("selected")).toBeNull()
  expect(screen.getByRole("dialog", { name: gpuFlavor.name })).toBeVisible()
  screen.getByRole("dialog", { name: gpuFlavor.name })
    .dispatchEvent(Object.assign(new Event("animationend"), { animationName: "slide-out-to-right" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: gpuFlavor.name })).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(actions))
  styles.mockRestore()
})

const gpuFlavor = {
  name: "vgpu-8g-25c", description: "HAMi vGPU slice", cpu: "4", memory: "16384Mi", gpu: 1, gpu_cores: 25, gpu_mem_mib: 8192, card_memory_mib: 24576,
  hourly_rate_micros: 600_000, max_shm_size: "1Gi", max_scratch_size: "100Gi", isolation_profile: "shared-vgpu", supported_kinds: ["job"],
  node_selector: { "nvidia.com/gpu.pool": "shared" },
  tolerations: [
    { key: "nvidia.com/gpu.pool", operator: "Equal", value: "shared", effect: "NoSchedule" },
    { key: "", operator: "Exists", effect: "NoExecute", toleration_seconds: 300 },
  ],
}

test("a flavor comes back as it was saved and is sent back with a number and a unit, an amount and scheduling rows", async () => {
  history.replaceState({}, "", "/admin/catalog")
  const puts: object[] = []
  mockAPI(admin, {
    "/api/v1/admin/catalog": { flavors: [gpuFlavor, { ...gpuFlavor, name: "legacy", isolation_profile: "passthrough", node_selector: {}, tolerations: [] }] },
    "/api/v1/admin/billing/summary": { currency: "USD" },
    [`/api/v1/admin/flavors/${gpuFlavor.name}`]: (init: RequestInit) => {
      if (init.method === "PUT") puts.push(JSON.parse(String(init.body)))
      return new Response(null, { status: 204 })
    },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit vgpu-8g-25c" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Edit vgpu-8g-25c" }))
  fireEvent.click(dialog.getByRole("button", { name: "GPU, scheduling, and storage" }))
  // Every field shows the saved value: quantities with the unit they were saved in, the rate as
  // an amount, and the node selector and tolerations as rows instead of JSON.
  expect(dialog.getByLabelText("CPU")).toHaveValue("4")
  expect(dialog.getByRole("combobox", { name: "CPU unit" })).toHaveTextContent("Cores")
  expect(dialog.getByLabelText("Memory")).toHaveValue("16384")
  expect(dialog.getByRole("combobox", { name: "Memory unit" })).toHaveTextContent("MiB")
  expect(dialog.getByLabelText("Maximum shared memory")).toHaveValue("1")
  expect(dialog.getByLabelText("Hourly rate (USD/h)")).toHaveValue("0.6")
  expect(dialog.getByRole("combobox", { name: "Isolation profile" })).toHaveTextContent("shared-vgpu")
  expect(dialog.getByLabelText("Label key")).toHaveValue("nvidia.com/gpu.pool")
  expect(dialog.getByLabelText("Label value")).toHaveValue("shared")
  const keys = () => dialog.queryAllByLabelText("Toleration key").map((input) => (input as HTMLInputElement).value)
  const texts = (name: string) => dialog.queryAllByRole("combobox", { name }).map((combobox) => combobox.textContent)
  expect(keys()).toEqual(["nvidia.com/gpu.pool", ""])
  expect(texts("Operator")).toEqual(["Equal", "Exists"])
  expect(texts("Effect")).toEqual(["NoSchedule", "NoExecute"])
  expect(dialog.getByLabelText("Toleration value")).toHaveValue("shared")
  expect(dialog.getByLabelText("Toleration seconds")).toHaveValue(300)
  // Saving without a change sends the flavor back as it was saved.
  fireEvent.click(dialog.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts).toHaveLength(1))
  expect(puts[0]).toEqual({
    name: "vgpu-8g-25c", description: "HAMi vGPU slice", cpu: "4", memory: "16384Mi", gpu: 1, gpu_cores: 25, gpu_mem_mib: 8192, card_memory_mib: 24576,
    hourly_rate_micros: 600_000, supported_kinds: ["job"], isolation_profile: "shared-vgpu", mig_resource: "", runtime_class: "",
    max_shm_size: "1Gi", max_scratch_size: "100Gi", node_selector: { "nvidia.com/gpu.pool": "shared" },
    tolerations: [
      { key: "nvidia.com/gpu.pool", operator: "Equal", value: "shared", effect: "NoSchedule" },
      { key: "", operator: "Exists", effect: "NoExecute", toleration_seconds: 300 },
    ],
  })

  const edit = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "Edit vgpu-8g-25c" }))
    const opened = within(await screen.findByRole("dialog", { name: "Edit vgpu-8g-25c" }))
    fireEvent.click(opened.getByRole("button", { name: "GPU, scheduling, and storage" }))
    return opened
  }
  const changed = await edit()
  fireEvent.change(changed.getByLabelText("Memory"), { target: { value: "16" } })
  await choose(changed.getByRole("combobox", { name: "Memory unit" }), "GiB")
  fireEvent.change(changed.getByLabelText("CPU"), { target: { value: "4000" } })
  await choose(changed.getByRole("combobox", { name: "CPU unit" }), "Millicores")
  await choose(changed.getByRole("combobox", { name: "Isolation profile" }), "mig")
  // A rate is exact to the micro unit and no finer.
  fireEvent.change(changed.getByLabelText("Hourly rate (USD/h)"), { target: { value: "0.0000001" } })
  fireEvent.click(changed.getByRole("button", { name: "Save flavor" }))
  expect(await changed.findByText("Enter a rate of at most six decimal places.")).toBeVisible()
  expect(changed.getByLabelText("Hourly rate (USD/h)")).toHaveAccessibleDescription("Enter a rate of at most six decimal places.")
  fireEvent.change(changed.getByLabelText("Hourly rate (USD/h)"), { target: { value: "0.000001" } })
  fireEvent.click(changed.getByRole("button", { name: "Add label" }))
  fireEvent.change(changed.getAllByLabelText("Label key")[1], { target: { value: "nvidia.com/gpu.count" } })
  fireEvent.change(changed.getAllByLabelText("Label value")[1], { target: { value: "2" } })
  // A toleration without a key only matches every taint under the Exists operator.
  fireEvent.click(changed.getByRole("button", { name: "Add toleration" }))
  await choose(changed.getAllByRole("combobox", { name: "Effect" })[2], "NoExecute")
  fireEvent.change(changed.getAllByLabelText("Toleration seconds")[1], { target: { value: "60" } })
  fireEvent.click(changed.getByRole("button", { name: "Save flavor" }))
  expect(await changed.findByText("Enter a key, or use the Exists operator.")).toBeVisible()
  await choose(changed.getAllByRole("combobox", { name: "Operator" })[2], "Exists")
  fireEvent.click(changed.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts).toHaveLength(2))
  expect(puts[1]).toMatchObject({
    cpu: "4000m", memory: "16Gi", hourly_rate_micros: 1, isolation_profile: "mig",
    node_selector: { "nvidia.com/gpu.pool": "shared", "nvidia.com/gpu.count": "2" },
    tolerations: [
      { key: "nvidia.com/gpu.pool", operator: "Equal", value: "shared", effect: "NoSchedule" },
      { key: "", operator: "Exists", effect: "NoExecute", toleration_seconds: 300 },
      { key: "", operator: "Exists", effect: "NoExecute", toleration_seconds: 60 },
    ],
  })

  // A profile the server no longer offers stays selectable and is marked once its list arrived.
  fireEvent.click(await screen.findByRole("button", { name: "Edit legacy" }))
  const legacy = within(await screen.findByRole("dialog", { name: "Edit legacy" }))
  fireEvent.click(legacy.getByRole("button", { name: "GPU, scheduling, and storage" }))
  const profile = legacy.getByRole("combobox", { name: "Isolation profile" })
  await waitFor(() => expect(profile).toHaveTextContent("passthrough (unknown)"))
  fireEvent.keyDown(profile, { key: "Enter" })
  expect((await screen.findAllByRole("option")).map((option) => option.textContent))
    .toEqual(["Default", "shared-vgpu", "exclusive-gpu", "mig", "passthrough (unknown)"])
})

// savedFlavors answers the catalog from flavors that each save updates, as the server does, and
// records what was saved for each one.
function savedFlavors(flavors: ({ name: string } & Record<string, unknown>)[], puts: Record<string, object[]>) {
  return {
    "/api/v1/admin/catalog": () => Response.json({ flavors }),
    ...Object.fromEntries(flavors.map((flavor) => [`/api/v1/admin/flavors/${flavor.name}`, (init: RequestInit) => {
      if (init.method === "PUT") {
        const body = JSON.parse(String(init.body))
        puts[flavor.name] ??= []
        puts[flavor.name].push(body)
        Object.assign(flavor, body)
      }
      return new Response(null, { status: 204 })
    }])),
  }
}

test("removing a scheduling row drops that row alone, and a label may have an empty value", async () => {
  history.replaceState({}, "", "/admin/catalog")
  const puts: Record<string, object[]> = {}
  mockAPI(admin, {
    ...savedFlavors([
      { ...gpuFlavor, name: "pools", node_selector: { "nvidia.com/gpu.pool": "shared", "nvidia.com/gpu.model": "a100" }, tolerations: [
        { key: "nvidia.com/gpu.pool", operator: "Equal", value: "shared", effect: "NoSchedule" },
        { key: "dedicated", operator: "Equal", value: "training", effect: "NoExecute", toleration_seconds: 600 },
      ] },
      { ...gpuFlavor, name: "pooled", node_selector: { ["__proto__"]: "" }, tolerations: [] },
    ], puts),
    "/api/v1/admin/billing/summary": { currency: "USD" },
  })
  render(<App />)
  const edit = async (name: string) => {
    fireEvent.click(await screen.findByRole("button", { name: `Edit ${name}` }))
    const dialog = within(await screen.findByRole("dialog", { name: `Edit ${name}` }))
    fireEvent.click(dialog.getByRole("button", { name: "GPU, scheduling, and storage" }))
    return dialog
  }
  // Each row keeps its own inputs: removing the first label and the first toleration leaves
  // the second of each exactly as it was.
  const dialog = await edit("pools")
  fireEvent.click(dialog.getAllByRole("button", { name: "Remove label" })[0])
  fireEvent.click(dialog.getAllByRole("button", { name: "Remove toleration" })[0])
  fireEvent.click(dialog.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.pools).toHaveLength(1))
  expect(puts.pools[0]).toMatchObject({
    node_selector: { "nvidia.com/gpu.model": "a100" },
    tolerations: [{ key: "dedicated", operator: "Equal", value: "training", effect: "NoExecute", toleration_seconds: 600 }],
  })

  // A label may be saved with an empty value, which Kubernetes accepts. A row without a key
  // was left alone and is left out.
  const labels = await edit("pools")
  expect(labels.getAllByLabelText("Label key")).toHaveLength(1)
  fireEvent.click(labels.getByRole("button", { name: "Add label" }))
  fireEvent.change(labels.getAllByLabelText("Label key")[1], { target: { value: "dedicated" } })
  fireEvent.click(labels.getByRole("button", { name: "Add label" }))
  fireEvent.change(labels.getAllByLabelText("Label value")[2], { target: { value: "without a key" } })
  fireEvent.click(labels.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.pools).toHaveLength(2))
  expect(puts.pools[1]).toMatchObject({ node_selector: { "nvidia.com/gpu.model": "a100", dedicated: "" } })

  // A saved empty value does not keep another field from being saved.
  const pooled = await edit("pooled")
  expect(pooled.getByLabelText("Label key")).toHaveValue("__proto__")
  expect(pooled.getByLabelText("Label value")).toHaveValue("")
  fireEvent.change(pooled.getByLabelText("Description"), { target: { value: "No pool" } })
  fireEvent.click(pooled.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.pooled).toHaveLength(1))
  expect(puts.pooled[0]).toMatchObject({ description: "No pool" })
  expect(Object.entries((puts.pooled[0] as { node_selector: object }).node_selector)).toEqual([["__proto__", ""]])
})

test("a saved quantity is sent as it was saved until it is edited, however it was spelled", async () => {
  history.replaceState({}, "", "/admin/catalog")
  const puts: Record<string, object[]> = {}
  mockAPI(admin, {
    ...savedFlavors([
      // Quantities Kubernetes accepts that the form does not spell with one of its units.
      { ...gpuFlavor, name: "tiny", cpu: "1e-6", memory: "1", max_shm_size: "1Ki", max_scratch_size: "4G", hourly_rate_micros: undefined },
      { ...gpuFlavor, name: "plain", cpu: "500m", memory: "512Mi" },
    ], puts),
    "/api/v1/admin/billing/summary": { currency: "USD" },
  })
  render(<App />)
  const edit = async (name: string) => {
    fireEvent.click(await screen.findByRole("button", { name: `Edit ${name}` }))
    const dialog = within(await screen.findByRole("dialog", { name: `Edit ${name}` }))
    fireEvent.click(dialog.getByRole("button", { name: "GPU, scheduling, and storage" }))
    return dialog
  }
  // Each is shown as a plain number with a unit that holds it exactly.
  const tiny = await edit("tiny")
  expect(tiny.getByLabelText("CPU")).toHaveValue("0.000001")
  expect(tiny.getByRole("combobox", { name: "CPU unit" })).toHaveTextContent("Cores")
  expect(tiny.getByLabelText("Memory")).toHaveValue("1")
  expect(tiny.getByRole("combobox", { name: "Memory unit" })).toHaveTextContent("Bytes")
  expect(tiny.getByLabelText("Maximum shared memory")).toHaveValue("1024")
  expect(tiny.getByLabelText("Maximum scratch space")).toHaveValue("4000000000")
  // Another field can be saved without these turning into something else on the way.
  fireEvent.change(tiny.getByLabelText("Description"), { target: { value: "Very small" } })
  fireEvent.click(tiny.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.tiny).toHaveLength(1))
  expect(puts.tiny[0]).toMatchObject({ description: "Very small", cpu: "1e-6", memory: "1", max_shm_size: "1Ki", max_scratch_size: "4G" })

  // Editing one quantity leaves the others as they were saved.
  const edited = await edit("tiny")
  fireEvent.change(edited.getByLabelText("Memory"), { target: { value: "2" } })
  await choose(edited.getByRole("combobox", { name: "Memory unit" }), "GiB")
  fireEvent.click(edited.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.tiny).toHaveLength(2))
  expect(puts.tiny[1]).toMatchObject({ cpu: "1e-6", memory: "2Gi", max_shm_size: "1Ki" })

  // A typed number is a plain decimal, so that what is sent can always be read as a quantity.
  const exponent = await edit("tiny")
  expect(exponent.getByLabelText("Memory")).toHaveValue("2")
  fireEvent.change(exponent.getByLabelText("CPU"), { target: { value: "1e5" } })
  fireEvent.click(exponent.getByRole("button", { name: "Save flavor" }))
  expect(exponent.getByLabelText("CPU")).toBeInvalid()
  await new Promise<void>((resolve) => setTimeout(resolve, 50))
  expect(puts.tiny).toHaveLength(2)
  fireEvent.change(exponent.getByLabelText("CPU"), { target: { value: "0.000002" } })
  fireEvent.click(exponent.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.tiny).toHaveLength(3))
  expect(puts.tiny[2]).toMatchObject({ cpu: "0.000002", memory: "2Gi" })

  // A quantity spelled the way the form spells it keeps its digits.
  const plain = await edit("plain")
  expect(plain.getByLabelText("CPU")).toHaveValue("500")
  expect(plain.getByRole("combobox", { name: "CPU unit" })).toHaveTextContent("Millicores")
  fireEvent.change(plain.getByLabelText("Description"), { target: { value: "Half a core" } })
  fireEvent.click(plain.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts.plain).toHaveLength(1))
  expect(puts.plain[0]).toMatchObject({ cpu: "500m", memory: "512Mi" })
})
test("a flavor keeps a saved rate the browser cannot hold exactly until that rate is entered again", async () => {
  history.replaceState({}, "", "/admin/catalog")
  const puts: object[] = []
  mockAPI(admin, {
    "/api/v1/admin/catalog": { flavors: [{ ...gpuFlavor, hourly_rate_micros: 9007199254740992 }] },
    "/api/v1/admin/billing/summary": { currency: "USD" },
    [`/api/v1/admin/flavors/${gpuFlavor.name}`]: (init: RequestInit) => {
      if (init.method === "PUT") puts.push(JSON.parse(String(init.body)))
      return new Response(null, { status: 204 })
    },
  })
  render(<App />)
  // 2^53 micros is what the browser keeps of anything saved above the largest exact integer.
  fireEvent.click(await screen.findByRole("button", { name: "Edit vgpu-8g-25c" }))
  const dialog = within(screen.getByRole("dialog", { name: "Edit vgpu-8g-25c" }))
  expect(dialog.getByLabelText("Hourly rate (USD/h)")).toHaveValue("9007199254.740992")
  fireEvent.change(dialog.getByLabelText("Description"), { target: { value: "Changed" } })
  fireEvent.click(dialog.getByRole("button", { name: "Save flavor" }))
  expect(await dialog.findByText("The saved rate is larger than the console keeps exact. Enter it again to save.")).toBeVisible()
  expect(puts).toEqual([])
  fireEvent.change(dialog.getByLabelText("Hourly rate (USD/h)"), { target: { value: "0.6" } })
  fireEvent.click(dialog.getByRole("button", { name: "Save flavor" }))
  await waitFor(() => expect(puts).toHaveLength(1))
  expect(puts[0]).toMatchObject({ description: "Changed", hourly_rate_micros: 600_000 })
})

test("audit search resets pagination and displays matches from the server", async () => {
  history.replaceState({}, "", "/admin/audit")
  mockAPI(admin, {
    "/api/v1/admin/audit?limit=50&offset=0": {
      total: 101,
      entries: [{ actor: "lee", action: "login", target: "account" }],
    },
    "/api/v1/admin/audit?limit=50&offset=50": {
      total: 101,
      entries: [{ actor: "sam", action: "logout", target: "account" }],
    },
    "/api/v1/admin/audit?limit=50&offset=0&q=research": {
      total: 51,
      entries: [{ actor: "riley", action: "grant", target: "lee", detail_json: { note: "Research" } }],
    },
    "/api/v1/admin/audit?limit=50&offset=50&q=research": {
      total: 51,
      entries: [{ actor: "riley", action: "refund", target: "sam", detail_json: { note: "Research" } }],
    },
  })
  render(<App />)
  expect(await screen.findByRole("row", { name: /lee login/ })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(await screen.findByRole("row", { name: /sam logout/ })).toBeVisible()
  fireEvent.change(screen.getByRole("searchbox", { name: "Search audit entries" }), { target: { value: "research" } })
  expect(await screen.findByRole("row", { name: /riley grant/ })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "View details" }))
  const details = within(await screen.findByRole("dialog", { name: "Audit details" }))
  expect(details.getByText(/"note": "Research"/)).toBeVisible()
  fireEvent.click(details.getByRole("button", { name: "Close" }))
  expect(screen.queryByRole("row", { name: /sam logout/ })).toBeNull()
  expect(screen.getByRole("button", { name: "Previous page" })).toBeDisabled()
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(await screen.findByRole("row", { name: /riley refund sam/ })).toBeVisible()
  expect(screen.getByRole("button", { name: "Next page" })).toBeDisabled()
})

test("an audit search with no hit says so instead of reporting an empty log", async () => {
  history.replaceState({}, "", "/admin/audit")
  mockAPI(admin, { "/api/v1/admin/audit?limit=50&offset=0&q=nomatch": { total: 0, entries: [] } })
  render(<App />)
  expect(await screen.findByText("No audit entries")).toBeVisible()
  fireEvent.change(screen.getByRole("searchbox", { name: "Search audit entries" }), { target: { value: "nomatch" } })
  expect(await screen.findByText("No matching entries")).toBeVisible()
  expect(screen.queryByText("No audit entries")).toBeNull()
})

test("pending accounts get a status message without loading workspace tables", async () => {
  const fetch = mockAPI({ ...member, status: "pending_approval" })
  render(<App />)
  expect(await screen.findByRole("alert")).toHaveTextContent("Pending approval")
  expect(fetch).toHaveBeenCalledTimes(1)
})

test("tenant action menus preserve account status changes, governance editing, and local deletion", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const fetch = mockAPI(admin, { "/api/v1/admin/tenants": { tenants, directory_enabled: true } })
  render(<App />)
  const local = await screen.findByRole("button", { name: "Actions for riley" })
  const external = screen.getByRole("button", { name: "Actions for lee" })
  const directoryOnly = within(screen.getByRole("row", { name: /avery.*External SSO/ }))
  expect(directoryOnly.getByText("First sign-in required")).toBeVisible()
  expect(directoryOnly.getByRole("button", { name: "Actions for avery" })).toBeDisabled()
  fireEvent.keyDown(external, { key: "Enter" })
  expect(screen.queryByRole("menuitem", { name: "Delete user" })).toBeNull()
  fireEvent.click(screen.getByRole("menuitem", { name: "Approve" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/tenants/external", expect.objectContaining({
    method: "PATCH", credentials: "include", body: JSON.stringify({ status: "active" }),
  })))
  fireEvent.keyDown(local, { key: "Enter" })
  fireEvent.click(screen.getByRole("menuitem", { name: "Suspend" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/tenants/local", expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ status: "suspended" }),
  })))
  fireEvent.keyDown(local, { key: "Enter" })
  fireEvent.click(screen.getByRole("menuitem", { name: "Edit" }))
  const governance = within(await screen.findByRole("dialog", { name: "Edit Governance" }))
  await choose(governance.getByRole("combobox", { name: "Isolation profile" }), "shared-vgpu")
  fireEvent.click(governance.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith("/api/v1/admin/tenants/local", expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ isolation_profile: "shared-vgpu" }),
  }))
  fireEvent.keyDown(local, { key: "Enter" })
  fireEvent.click(screen.getByRole("menuitem", { name: "Delete user" }))
  const deletion = within(await screen.findByRole("dialog", { name: "Delete user" }))
  fireEvent.click(deletion.getByRole("button", { name: "Delete user" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith("/api/v1/admin/users/riley", expect.objectContaining({ method: "DELETE" }))
})

test("a local directory user can be deleted before first sign-in", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const fetch = mockAPI(admin, { "/api/v1/admin/tenants": {
    tenants: [{ id: "", username: "casey", auth_source: "local", status: "pending_approval", role: "member" }],
    directory_enabled: true,
  } })
  render(<App />)
  const actions = await screen.findByRole("button", { name: "Actions for casey" })
  expect(actions).toBeEnabled()
  fireEvent.keyDown(actions, { key: "Enter" })
  expect(screen.getByRole("menuitem", { name: "Approve" })).toHaveAttribute("aria-disabled", "true")
  expect(screen.getByRole("menuitem", { name: "Edit" })).toHaveAttribute("aria-disabled", "true")
  fireEvent.click(screen.getByRole("menuitem", { name: "Delete user" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Delete user" }))
  fireEvent.click(dialog.getByRole("button", { name: "Delete user" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/users/casey", expect.objectContaining({ method: "DELETE" })))
})

const currentRates = {
  version: 2, currency: "USD", created_at: "2026-07-18T12:00:00Z",
  cpu_core_hour_micros: 25_000, memory_gib_hour_micros: 12_500, gpu_hour_micros: 2_000_000, storage_gib_day_micros: 0,
  created_by: "riley", flavor_rates: {},
}

test("admin rate history shows each version's date and rates in its own currency", async () => {
  history.replaceState({}, "", "/admin/billing")
  const previous = {
    ...currentRates, version: 1, created_at: "2026-06-15T12:00:00Z", currency: "EUR", gpu_hour_micros: 1_750_000,
    flavor_rates: { a100: 3_250_000, free: 0, standard: null },
  }
  mockAPI(admin, { "/api/v1/admin/billing/rates": { current: currentRates, history: [currentRates, previous] } })
  render(<App />)
  const latest = within(await screen.findByRole("row", { name: /^2 Jul 1[89],/ }))
  expect(latest.getAllByRole("cell").slice(2, 6).map((cell) => cell.textContent)).toEqual(["$0.025", "$0.0125", "$2.00", "$0.00"])
  const older = within(screen.getByRole("row", { name: /^1 Jun 1[56],/ }))
  expect(older.getByRole("cell", { name: "€1.75" })).toBeVisible()
  expect(older.getByRole("cell", { name: "a100 €3.25 free €0.00" })).toBeVisible()
  expect(screen.getByRole("button", { name: "Edit rates" })).toBeEnabled()
})

test("admin rate history shows an empty state alongside default rates", async () => {
  history.replaceState({}, "", "/admin/billing")
  mockAPI(admin, { "/api/v1/admin/billing/rates": { current: { ...currentRates, version: 0 }, history: null } })
  render(<App />)
  expect(await screen.findByText("No rate history")).toBeVisible()
  expect(screen.getByRole("row", { name: "GPU-hour $2.00" })).toBeVisible()
})

test("admin rate history reports an API failure", async () => {
  history.replaceState({}, "", "/admin/billing")
  mockAPI(admin, { "/api/v1/admin/billing/rates": Response.json({ error: { message: "Rates unavailable" } }, { status: 500 }) })
  render(<App />)
  expect(await screen.findByText("Rates unavailable")).toBeVisible()
  expect(screen.queryByText("No rate history")).toBeNull()
})

test("rate editing echoes each rate as an amount and sends integer micros", async () => {
  history.replaceState({}, "", "/admin/billing")
  const fetch = mockAPI(admin, { "/api/v1/admin/billing/rates": { current: currentRates, history: null } })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit rates" }))
  const dialog = within(screen.getByRole("dialog", { name: "Update rate card" }))
  // The saved rates come back as they were typed, down to the micro unit.
  expect(dialog.getByLabelText("CPU core-hour (USD/h)")).toHaveValue("0.025")
  expect(dialog.getByLabelText("Memory GiB-hour (USD/h)")).toHaveValue("0.0125")
  expect(dialog.getByLabelText("GPU-hour (USD/h)")).toHaveValue("2")
  expect(dialog.getByLabelText("Storage GiB-day (USD/day)")).toHaveValue("0")
  fireEvent.change(dialog.getByLabelText("GPU-hour (USD/h)"), { target: { value: "0.0000001" } })
  fireEvent.change(dialog.getByLabelText("Storage GiB-day (USD/day)"), { target: { value: "-1" } })
  fireEvent.click(dialog.getByRole("button", { name: "Publish rates" }))
  expect(await dialog.findByRole("alert")).toHaveTextContent("Enter each rate as a non-negative amount with at most six decimal places.")
  expect(fetch.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false)
  fireEvent.change(dialog.getByLabelText("GPU-hour (USD/h)"), { target: { value: "1.750001" } })
  fireEvent.change(dialog.getByLabelText("Storage GiB-day (USD/day)"), { target: { value: "0.000001" } })
  fireEvent.click(dialog.getByRole("button", { name: "Publish rates" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/billing/rates", expect.objectContaining({
    method: "PUT",
    body: JSON.stringify({ cpu_core_hour_micros: 25_000, memory_gib_hour_micros: 12_500, gpu_hour_micros: 1_750_001, storage_gib_day_micros: 1, currency: "USD" }),
  })))
})

test("a saved rate the browser cannot hold exactly is not published as it is shown", async () => {
  history.replaceState({}, "", "/admin/billing")
  // 2^53 micros is what the browser keeps of anything saved above the largest integer it holds
  // exactly. Publishing it as shown would round the rate for good.
  const fetch = mockAPI(admin, { "/api/v1/admin/billing/rates": { current: { ...currentRates, gpu_hour_micros: 9007199254740992 }, history: null } })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit rates" }))
  const dialog = within(screen.getByRole("dialog", { name: "Update rate card" }))
  expect(dialog.getByLabelText("GPU-hour (USD/h)")).toHaveValue("9007199254.740992")
  fireEvent.click(dialog.getByRole("button", { name: "Publish rates" }))
  expect(await dialog.findByRole("alert")).toHaveTextContent("A saved rate is larger than 9007199254.740991, the largest the console keeps exact. Enter it again to publish.")
  expect(fetch.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false)
  fireEvent.change(dialog.getByLabelText("GPU-hour (USD/h)"), { target: { value: "2" } })
  fireEvent.click(dialog.getByRole("button", { name: "Publish rates" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/billing/rates", expect.objectContaining({
    method: "PUT",
    body: JSON.stringify({ cpu_core_hour_micros: 25_000, memory_gib_hour_micros: 12_500, gpu_hour_micros: 2_000_000, storage_gib_day_micros: 0, currency: "USD" }),
  })))
})

test("members cannot access tenant governance", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const fetch = mockAPI(member)
  render(<App />)
  await screen.findByRole("heading", { level: 1, name: "Overview" })
  expect(screen.queryByRole("link", { name: "Users & Tenants" })).toBeNull()
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/admin/tenants")
})

test("tenant public approval exemption persists on reload and rolls back on failure", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const list = "/api/v1/admin/tenants"
  const settings = "/api/v1/admin/storage/settings/tenants/external"
  const governance = `${list}/external`
  let exempt = true
  let rejectUpdate = false
  let holdList = false
  let listSignal: AbortSignal | null | undefined
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (path === settings && init?.method === "PATCH") {
      if (rejectUpdate) return Response.json({ error: { message: "Could not update exemption" } }, { status: 500 })
      exempt = JSON.parse(String(init.body)).public_approval_exempt
      return new Response(null, { status: 204 })
    }
    if (path === governance && init?.method === "PATCH") {
      return Response.json({ error: { message: "Invalid isolation profile" } }, { status: 400 })
    }
    if (path === list) {
      if (holdList) {
        listSignal = init?.signal
        return new Promise<Response>((_, reject) => listSignal?.addEventListener("abort", () => reject(listSignal?.reason)))
      }
      return Response.json({ tenants: [{ ...tenants[1], public_approval_exempt: exempt }] })
    }
    return Response.json(path === "/api/v1/me" ? admin : path === "/api/v1/admin/options" ? adminOptions : [])
  })
  vi.stubGlobal("fetch", fetch)

  async function openEditor() {
    fireEvent.keyDown(await screen.findByRole("button", { name: "Actions for lee" }), { key: "Enter" })
    fireEvent.click(await screen.findByRole("menuitem", { name: "Edit" }))
    const dialog = await screen.findByRole("dialog", { name: "Edit Governance" })
    return within(dialog).getByRole("switch", { name: "Exempt from public artifact approval" })
  }

  const app = render(<App />)
  await screen.findByRole("button", { name: "Actions for lee" })
  holdList = true
  fireEvent.click(screen.getAllByRole("button", { name: "Refresh" })[0])
  await waitFor(() => expect(listSignal?.aborted).toBe(false))
  const enabled = await openEditor()
  expect(enabled).toBeChecked()
  fireEvent.click(enabled)
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith(settings, expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ public_approval_exempt: false }),
  }))
  expect(listSignal?.aborted).toBe(true)
  app.unmount()

  holdList = false
  render(<App />)
  const disabled = await openEditor()
  expect(disabled).not.toBeChecked()
  rejectUpdate = true
  fireEvent.click(disabled)
  expect(disabled).toBeChecked()
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not update exemption")
  expect(disabled).not.toBeChecked()

  rejectUpdate = false
  fireEvent.click(disabled)
  // A profile is picked from what the server lists; the server still gets the last word.
  await choose(screen.getByRole("combobox", { name: "Isolation profile" }), "mig")
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("Public approval exemption saved. Invalid isolation profile")
  expect(disabled).toBeChecked()
  await choose(screen.getByRole("combobox", { name: "Isolation profile" }), "Any")
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(await openEditor()).toBeChecked()
  expect(fetch.mock.calls.filter(([, init]) => init?.method === "PATCH").map(([path]) => path))
    .toEqual([settings, settings, settings, governance])
})

test("tenant governance offers the server's isolation profiles and keeps a saved unknown one selectable", async () => {
  history.replaceState({}, "", "/admin/tenants")
  let list = false
  const patches: object[] = []
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (path === "/api/v1/admin/options") {
      return list ? Response.json(adminOptions) : Response.json({ error: { message: "ClusterQueues are unavailable" } }, { status: 503 })
    }
    if (init?.method === "PATCH") {
      patches.push(JSON.parse(String(init.body)))
      return new Response(null, { status: 204 })
    }
    return Response.json(path === "/api/v1/me" ? admin
      : path === "/api/v1/admin/tenants" ? { tenants: [tenants[0], { ...tenants[1], isolation_profile: "legacy-vgpu" }], directory_enabled: true } : [])
  })
  vi.stubGlobal("fetch", fetch)
  render(<App />)
  const openEditor = async () => {
    fireEvent.keyDown(await screen.findByRole("button", { name: "Actions for lee" }), { key: "Enter" })
    fireEvent.click(await screen.findByRole("menuitem", { name: "Edit" }))
    return within(await screen.findByRole("dialog", { name: "Edit Governance" }))
  }
  const profile = (dialog: ReturnType<typeof within>) => dialog.getByRole("combobox", { name: "Isolation profile" })

  // Without the list, the saved profile is shown as saved and nothing is called unknown.
  let dialog = await openEditor()
  expect(await dialog.findByRole("alert")).toHaveTextContent("ClusterQueues are unavailable")
  expect(profile(dialog)).toHaveTextContent("legacy-vgpu")
  fireEvent.click(dialog.getByRole("button", { name: "Cancel" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())

  list = true
  dialog = await openEditor()
  await waitFor(() => expect(profile(dialog)).toHaveTextContent("legacy-vgpu (unknown)"))
  fireEvent.keyDown(profile(dialog), { key: "Enter" })
  expect((await screen.findAllByRole("option")).map((option) => option.textContent))
    .toEqual(["Any", "shared-vgpu", "exclusive-gpu", "mig", "legacy-vgpu (unknown)"])
  fireEvent.keyDown(document.activeElement!, { key: "Escape" })
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull())
  // Saving with the saved profile left in place sends nothing for it.
  fireEvent.click(dialog.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(patches).toEqual([])

  dialog = await openEditor()
  await choose(profile(dialog), "exclusive-gpu")
  fireEvent.click(dialog.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(patches).toEqual([{ isolation_profile: "exclusive-gpu" }])
  expect(fetch).toHaveBeenCalledWith("/api/v1/admin/tenants/external", expect.objectContaining({ method: "PATCH", body: JSON.stringify({ isolation_profile: "exclusive-gpu" }) }))
})

test("amounts round-trip between integer micros and the text of an input", () => {
  expect([0, 1, 9, 999_999, 1_000_000, 2_030_001, 12_500, -250_000, Number.MAX_SAFE_INTEGER].map(amountInput))
    .toEqual(["0", "0.000001", "0.000009", "0.999999", "1", "2.030001", "0.0125", "-0.25", "9007199254.740991"])
  for (const micros of [0, 1, 999_999, 1_000_000, 2_030_001, 123_456_789_012_345, Number.MAX_SAFE_INTEGER]) {
    expect(parseAmount(amountInput(micros))).toBe(micros)
  }
  // Six decimal places are read exactly, where a floating-point product would fall short.
  expect(parseAmount("1.750001")).toBe(1_750_001)
  expect(parseAmount(" 12.5 ")).toBe(12_500_000)
  // Beyond the precision, the range or the fixed-point form, nothing is read.
  for (const text of ["0.0000001", "9007199254.740992", "-1", "1e6", "1,000", ".5", "1.", "+1", "", "1 000"]) {
    expect(parseAmount(text)).toBeNull()
  }
})

test("micro-credit formatting preserves fractional amounts", () => {
  expect(formatCredits(1_234_567, "USD")).toBe("$1.234567")
  expect(formatCredits(1, "credits")).toBe("0.000001 credits")
})

test("granting credits sends the selected group and integer micro-credit amount", async () => {
  history.replaceState({}, "", "/admin/billing")
  const fetch = mockAPI(admin, {
    "/api/v1/admin/billing/summary": { currency: "credits", groups: [{ group_id: "lab", display_name: "Lab" }] },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Grant credits to Lab (lab)" }))
  const dialog = within(screen.getByRole("dialog", { name: "Grant / Top Up Credits" }))
  fireEvent.change(dialog.getByLabelText("Amount (credits)"), { target: { value: "2.030001" } })
  fireEvent.change(dialog.getByLabelText("Note"), { target: { value: "Research allocation" } })
  fireEvent.click(dialog.getByRole("button", { name: "Apply credits" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/billing/credits", expect.objectContaining({
    method: "POST", credentials: "include",
    body: JSON.stringify({ group_id: "lab", entry_type: "grant", amount_micros: 2_030_001, note: "Research allocation" }),
  })))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("admin billing summarizes balance, top-ups and spend per group", async () => {
  history.replaceState({}, "", "/admin/billing")
  mockAPI(admin, {
    "/api/v1/admin/billing/summary": { currency: "USD", groups: [
      { group_id: "lab", display_name: "Vision Lab", billing_state: "warning", balance_micros: 1_250_000, topup_micros: 5_000_000, month_spend_micros: 3_750_000, total_spend_micros: 20_000_000 },
      { group_id: "lab-2", display_name: "Vision Lab", billing_state: "normal", balance_micros: 0, topup_micros: 0, month_spend_micros: 0, total_spend_micros: 0 },
    ] },
  })
  render(<App />)
  // Groups of one name are told apart by the IDs under their names.
  const lab = within(await screen.findByRole("row", { name: /^Vision Lab lab Warning/ }))
  expect(lab.getAllByRole("cell").map((cell) => cell.textContent)).toEqual(["Vision Lab lab", "Warning", "$1.25", "$5.00", "$3.75", "$20.00", "Grant credits"])
  expect(within(screen.getByRole("row", { name: /^Vision Lab lab-2 Normal/ })).getAllByRole("cell").map((cell) => cell.textContent))
    .toEqual(["Vision Lab lab-2", "Normal", "$0.00", "$0.00", "$0.00", "$0.00", "Grant credits"])
  fireEvent.click(within(screen.getByRole("row", { name: /^Vision Lab lab-2 Normal/ })).getByRole("button", { name: "Grant credits to Vision Lab (lab-2)" }))
  // The credit form names each option by display name and ID, so one group of a shared name
  // is never credited for another.
  const dialog = within(await screen.findByRole("dialog", { name: "Grant / Top Up Credits" }))
  expect(dialog.getByRole("combobox", { name: "Group" })).toHaveTextContent("Vision Lab (lab-2)")
  fireEvent.keyDown(dialog.getByRole("combobox", { name: "Group" }), { key: "Enter" })
  expect(await screen.findByRole("option", { name: "Vision Lab (lab)" })).toBeVisible()
  expect(screen.getByRole("option", { name: "Vision Lab (lab-2)" })).toBeVisible()
})

test("internal legacy group IDs stay out of the credit form and grant buttons", async () => {
  history.replaceState({}, "", "/admin/billing")
  const fetch = mockAPI(admin, {
    "/api/v1/admin/billing/summary": { currency: "USD", groups: [
      { group_id: "lab", display_name: "Vision Lab", billing_state: "normal", balance_micros: 0, topup_micros: 0, month_spend_micros: 0, total_spend_micros: 0 },
      { group_id: "legacy-0f1e2d3c", display_name: "Legacy Lab", billing_state: "normal", balance_micros: 0, topup_micros: 0, month_spend_micros: 0, total_spend_micros: 0 },
    ] },
  })
  render(<App />)
  // A renamed legacy group is offered and granted under its display name alone, while an
  // ordinary group keeps the ID that tells groups of one name apart.
  fireEvent.click(await screen.findByRole("button", { name: "Grant credits to Legacy Lab" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Grant / Top Up Credits" }))
  const groupTrigger = dialog.getByRole("combobox", { name: "Group" })
  fireEvent.click(groupTrigger)
  expect(await screen.findByRole("option", { name: "Legacy Lab" })).toBeVisible()
  expect(screen.getByRole("option", { name: "Vision Lab (lab)" })).toBeVisible()
  expect(screen.queryByRole("option", { name: "Legacy Lab (legacy-0f1e2d3c)" })).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole("option", { name: "Legacy Lab" }))
  await waitFor(() => expect(groupTrigger).toHaveAttribute("aria-expanded", "false"))
  expect(screen.queryByText("legacy-0f1e2d3c")).not.toBeInTheDocument()
  // The grant still addresses the group by its internal ID.
  fireEvent.change(dialog.getByLabelText("Amount (USD)"), { target: { value: "1" } })
  fireEvent.click(dialog.getByRole("button", { name: "Apply credits" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/billing/credits", expect.objectContaining({
    method: "POST", body: JSON.stringify({ group_id: "legacy-0f1e2d3c", entry_type: "grant", amount_micros: 1_000_000, note: "" }),
  })))
})

test("creating a local user sends only account fields", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const fetch = mockAPI(admin, { "/api/v1/admin/tenants": { tenants, directory_enabled: true } })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Create Local User" }))
  const dialog = within(screen.getByRole("dialog", { name: "Create Local User" }))
  fireEvent.change(dialog.getByLabelText("Username"), { target: { value: "casey" } })
  fireEvent.change(dialog.getByLabelText("Email"), { target: { value: "casey@example.com" } })
  fireEvent.change(dialog.getByLabelText("Password"), { target: { value: "secret-fixture" } })
  fireEvent.click(dialog.getByRole("button", { name: "Create user" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/users", expect.objectContaining({
    method: "POST",
    body: JSON.stringify({ username: "casey", email: "casey@example.com", password: "secret-fixture", role: "member" }),
  })))
})

test("Billing names its group and the member behind each ledger entry", async () => {
  history.replaceState({}, "", "/billing")
  mockAPI(member, {
    [scoped("/api/v1/billing/summary")]: { group_id: "lab", display_name: "Lab", currency: "USD", balance_micros: 11_750_000 },
    [scoped("/api/v1/billing/ledger?limit=50&offset=0")]: { total: 2, entries: [
      { id: "2", tenant_id: "opaque-id", username: "lee", entry_type: "charge", amount_micros: -250_000, balance_after_micros: 11_750_000, created_at: "2026-12-03T00:00:00Z" },
      { id: "1", entry_type: "grant", amount_micros: 12_000_000, balance_after_micros: 12_000_000, note: "Research allocation", created_at: "2026-12-01T00:00:00Z" },
    ] },
  })
  render(<App />)
  const charge = within(await screen.findByRole("row", { name: /Charge lee/ }))
  expect(charge.getByText("-$0.25")).toBeVisible()
  expect(charge.getByText("$11.75")).toBeVisible()
  // An entry that no member caused names none.
  const grant = within(screen.getByRole("row", { name: /^Dec 1.*Grant —/ }))
  expect(grant.getByText("$12.00", { selector: "td:nth-child(4)" })).toBeVisible()
  expect(grant.getByText("$12.00", { selector: "td:nth-child(5)" })).toBeVisible()
  for (const label of ["Group Balance", "Monthly Spend", "GPU Hours", "Billing Mode"]) {
    expect(screen.getByText(label)).toBeVisible()
  }
  expect(screen.queryByText("opaque-id")).toBeNull()
})

test("the group switcher scopes every group page and remembers the selection", async () => {
  history.replaceState({}, "", "/billing")
  const read = mockAPI(member, {
    "/api/v1/groups": [{ id: "lab", display_name: "Lab", role: "member", default: true }, { id: "research", display_name: "Research", role: "admin", default: false }],
    [scoped("/api/v1/billing/summary")]: { group_id: "lab", display_name: "Lab", currency: "USD", balance_micros: 91_250_000 },
    [scoped("/api/v1/billing/ledger?limit=50&offset=0")]: { total: 51, entries: [] },
    [scoped("/api/v1/billing/ledger?limit=50&offset=50")]: { total: 51, entries: [{ entry_type: "grant", note: "Lab second page", amount_micros: 1, created_at: "2026-12-01T00:00:00Z" }] },
    "/api/v1/billing/ledger?limit=50&offset=0&group=research": { total: 1, entries: [{ entry_type: "grant", note: "Research first page", amount_micros: 2, created_at: "2026-12-01T00:00:00Z" }] },
  }).getMockImplementation()!
  let finishResearch!: (response: Response) => void
  const research = new Promise<Response>((resolve) => { finishResearch = resolve })
  const fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
    String(input) === "/api/v1/billing/summary?group=research" ? research : read(input, init))
  vi.stubGlobal("fetch", fetch)
  render(<App />)
  const switcher = await screen.findByRole("button", { name: "Group Lab" })
  expect((await screen.findAllByText("$91.25")).length).toBeGreaterThan(0)
  fireEvent.click(await screen.findByRole("button", { name: "Next page" }))
  expect(await screen.findByText("Lab second page")).toBeVisible()
  expect(screen.getByText("51–51 / 51")).toBeVisible()
  await waitFor(() => expect(fetch.mock.calls.map(([path]) => path)).toContain(scoped("/api/v1/billing/summary")))
  fireEvent.keyDown(switcher, { key: "Enter" })
  // Each group is named by its display name, above the ID that addresses it.
  expect(await screen.findByRole("menuitem", { name: "Lab lab default" })).toBeVisible()
  fireEvent.click(screen.getByRole("menuitem", { name: "Research research" }))
  expect(await screen.findByRole("button", { name: "Group Research" })).toBeVisible()
  await waitFor(() => expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/billing/summary?group=research"))
  expect(screen.queryAllByText("$91.25")).toHaveLength(0)
  expect(screen.queryByText("Lab second page")).toBeNull()
  expect(screen.queryByText("51–51 / 51")).toBeNull()
  expect(await screen.findByText("Research first page")).toBeVisible()
  expect(screen.queryByRole("button", { name: "Next page" })).toBeNull()
  expect(fetch.mock.calls.map(([path]) => path)).not.toContain("/api/v1/billing/ledger?limit=50&offset=50&group=research")
  finishResearch(Response.json({ group_id: "research", display_name: "Research", currency: "USD", balance_micros: 42_500_000 }))
  expect((await screen.findAllByText("$42.50")).length).toBeGreaterThan(0)
  expect(localStorage.getItem("heph-group")).toBe("research")
  // The selection outlives navigation.
  fireEvent.click(within(screen.getByRole("navigation", { name: "Workspace" })).getByRole("link", { name: "Overview" }))
  await waitFor(() => expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/quota?group=research"))
})

test("Overview lists the caller's groups and selects the default on the server", async () => {
  history.replaceState({}, "", "/overview")
  let memberships = [
    { id: "lab", display_name: "Lab", role: "member", default: false },
    { id: "research", display_name: "Research", role: "admin", default: false },
  ]
  let fail = true
  const read = mockAPI(member).getMockImplementation()!
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (path === "/api/v1/groups/research/default" && init?.method === "PUT") {
      if (fail) {
        fail = false
        return Response.json({ error: { message: "Could not select the group" } }, { status: 500 })
      }
      memberships = memberships.map((membership) => ({ ...membership, default: membership.id === "research" }))
      return new Response(null, { status: 204 })
    }
    return path === "/api/v1/groups" ? Response.json(memberships) : read(input, init)
  })
  vi.stubGlobal("fetch", fetch)
  render(<App />)
  // Without a default and without a selection, a group page asks for a group instead of reading one.
  expect(await screen.findByText("Select a group")).toBeVisible()
  // Each group is named by its display name, above the ID that addresses it.
  const research = within(await screen.findByRole("row", { name: /^Research research Admin/ }))
  fireEvent.click(research.getByRole("button", { name: "Set default" }))
  expect(await screen.findByText("Could not select the group")).toBeVisible()
  expect(screen.getByText("Select a group")).toBeVisible()
  fireEvent.click(research.getByRole("button", { name: "Set default" }))
  await waitFor(() => expect(research.getByText("Default")).toBeVisible())
  await waitFor(() => expect(screen.queryByText("Select a group")).toBeNull())
  await waitFor(() => expect(fetch.mock.calls.map(([path]) => path)).toContain("/api/v1/usage?group=research"))
  expect(research.getByRole("button", { name: "Set default" })).toBeDisabled()
  expect(within(screen.getByRole("row", { name: /^Lab lab Member/ })).getByText("—")).toBeVisible()
})

test("an account outside every group is told so instead of reading a default group", async () => {
  history.replaceState({}, "", "/billing")
  const fetch = mockAPI(member, { "/api/v1/groups": [] })
  render(<App />)
  expect(await screen.findByRole("alert")).toHaveTextContent("No group")
  expect(screen.getByRole("button", { name: "No group" })).toBeDisabled()
  expect(fetch.mock.calls.map(([path]) => String(path)).some((path) => /^\/api\/v1\/(billing|quota|usage)/.test(path))).toBe(false)
})

test("Overview without group access omits billing links and quota requests", async () => {
  history.replaceState({}, "", "/overview")
  const fetch = mockAPI(member, { "/api/v1/groups": [] })
  render(<App />)
  expect(await screen.findByText("No groups")).toBeVisible()
  expect(screen.queryByRole("link", { name: "Credit Balance" })).not.toBeInTheDocument()
  expect(screen.queryByRole("link", { name: "Monthly Spend" })).not.toBeInTheDocument()
  expect(fetch.mock.calls.some(([path]) => /^\/api\/v1\/(billing|quota|usage)/.test(String(path)))).toBe(false)
})

const adminGroups = "/api/v1/admin/groups"
const groupFixtures = [
  {
    id: "lab", display_name: "Lab", description: "", cluster_queue: "", cohort: "", allowed_datasets: [] as string[], datasets_overridden: false, billing_state: "normal", balance_micros: 1_250_000,
    members: [{ tenant_id: "local", username: "riley", role: "admin" }, { tenant_id: "external", username: "lee", role: "member" }],
  },
  {
    id: "research", display_name: "Research Group", description: "Projects on the shared GPU pool", cluster_queue: "research-cq", cohort: "pool", allowed_datasets: ["open"], datasets_overridden: true, billing_state: "warning", balance_micros: -250_000,
    members: [],
  },
]

// mockGroups answers the admin group routes from a copy of the fixtures that the test can inspect.
function mockGroups(routes: Record<string, unknown> = {}) {
  const groups = structuredClone(groupFixtures)
  const read = mockAPI(admin, {
    "/api/v1/admin/tenants": { tenants },
    "/api/v1/admin/datasets": [{ name: "open", mount_path: "/data/open" }, { name: "closed", mount_path: "/data/closed" }],
    ...routes,
  }).getMockImplementation()!
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (path === adminGroups && init?.method !== "POST") return Response.json(groups)
    const group = groups.find((item) => path.startsWith(`${adminGroups}/${item.id}`))
    if (path === adminGroups && init?.method === "POST") {
      // The server spells the ID from the name and numbers it while the ID is taken.
      const { display_name, description } = JSON.parse(String(init.body))
      const slug = display_name.toLowerCase().replaceAll(/[^a-z0-9]+/g, "-")
      let id = slug
      for (let n = 2; groups.some((item) => item.id === id); n++) id = `${slug}-${n}`
      const created = { ...groupFixtures[0], id, display_name, description, balance_micros: 0, members: [] }
      groups.push(created)
      return Response.json(created, { status: 201 })
    }
    if (group && init?.method === "PATCH") {
      const patch = JSON.parse(String(init.body))
      if (patch.display_name !== undefined) group.display_name = patch.display_name
      if (patch.description !== undefined) group.description = patch.description
      if (patch.reset_allowed_datasets) Object.assign(group, { allowed_datasets: [], datasets_overridden: false })
      if (patch.allowed_datasets) Object.assign(group, { allowed_datasets: patch.allowed_datasets, datasets_overridden: true })
      if (patch.cluster_queue !== undefined) group.cluster_queue = patch.cluster_queue
      if (patch.cohort !== undefined) group.cohort = patch.cohort
      return new Response(null, { status: 204 })
    }
    const membership = path.match(/^\/api\/v1\/groups\/([^/]+)\/members\/([^/]+)$/)
    if (membership) {
      const group = groups.find((item) => item.id === membership[1])!
      const tenant = membership[2]
      if (init?.method === "DELETE") {
        group.members = group.members.filter((member) => member.tenant_id !== tenant)
      } else {
        const { role } = JSON.parse(String(init?.body))
        const member = group.members.find((item) => item.tenant_id === tenant)
        if (member) member.role = role
        else group.members.push({ tenant_id: tenant, username: tenants.find((item) => item.id === tenant)!.username, role })
      }
      return new Response(null, { status: 204 })
    }
    return read(input, init)
  })
  vi.stubGlobal("fetch", fetch)
  return { groups, fetch }
}

// openGroupAction opens an action of the group shown under a display name.
async function openGroupAction(name: string, action: "Edit" | "Members" | "Delete group") {
  if (action === "Members") {
    fireEvent.click(await screen.findByRole("button", { name: `Members of ${name}` }))
  } else {
    fireEvent.keyDown(await screen.findByRole("button", { name: `Actions for ${name}` }), { key: "Enter" })
    fireEvent.click(await screen.findByRole("menuitem", { name: action }))
  }
  return within(await screen.findByRole("dialog", { name: action === "Edit" ? "Edit group" : action === "Members" ? `Members of ${name}` : action }))
}

test("admins can delete empty groups and see why other groups are kept", async () => {
  history.replaceState({}, "", "/admin/groups")
  const { groups, fetch } = mockGroups()
  const read = fetch.getMockImplementation()!
  fetch.mockImplementation(async (input, init) => {
    if (init?.method !== "DELETE") return read(input, init)
    if (String(input) === `${adminGroups}/lab`) {
      return Response.json({ error: { message: "Group still has members" } }, { status: 409 })
    }
    expect(input).toBe(`${adminGroups}/research`)
    groups.splice(1, 1)
    return new Response(null, { status: 204 })
  })
  render(<App />)
  const blocked = await openGroupAction("Lab", "Delete group")
  fireEvent.click(blocked.getByRole("button", { name: "Delete group" }))
  expect(await blocked.findByRole("alert")).toHaveTextContent("Group still has members")
  fireEvent.click(blocked.getByRole("button", { name: "Cancel" }))
  expect(await screen.findByRole("row", { name: /^Lab / })).toBeVisible()
  const empty = await openGroupAction("Research Group", "Delete group")
  fireEvent.click(empty.getByRole("button", { name: "Delete group" }))
  await waitFor(() => expect(screen.queryByRole("row", { name: /^Research Group / })).toBeNull())
  expect(screen.getByRole("row", { name: /^Lab / })).toBeVisible()
})

test("admins create groups by name, rename them and bind each one to a queue, a cohort and a dataset allowlist", async () => {
  history.replaceState({}, "", "/admin/groups")
  const { groups, fetch } = mockGroups()
  render(<App />)
  const lab = within(await screen.findByRole("row", { name: /^Lab / }))
  expect(lab.queryByText("lab")).not.toBeInTheDocument()
  expect(lab.getByText("default")).toBeVisible()
  expect(lab.getByText("Configured")).toBeVisible()
  expect(lab.getByRole("cell", { name: "2" })).toBeVisible()
  const research = within(await screen.findByRole("row", { name: /^Research Group / }))
  expect(research.getByText("Projects on the shared GPU pool")).toBeVisible()
  expect(research.getByText("research-cq")).toBeVisible()
  expect(research.getByText("pool")).toBeVisible()
  expect(research.getByText("open")).toBeVisible()

  // A new group needs a name only. The server returns the ID it derived.
  const create = async (fields: Record<string, string>) => {
    fireEvent.click(screen.getByRole("button", { name: "Create group" }))
    const dialog = within(await screen.findByRole("dialog", { name: "Create group" }))
    for (const [label, value] of Object.entries(fields)) fireEvent.change(dialog.getByLabelText(label), { target: { value } })
    fireEvent.click(dialog.getByRole("button", { name: "Create group" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  }
  await create({ Name: " Vision Lab ", Description: "Legged robots" })
  expect(fetch).toHaveBeenCalledWith(adminGroups, expect.objectContaining({ method: "POST", body: JSON.stringify({ display_name: "Vision Lab", description: "Legged robots" }) }))
  const created = within(await screen.findByRole("row", { name: /^Vision Lab Legged robots/ }))
  expect(created.getByText("Legged robots")).toBeVisible()
  // A second group of the same name is listed without exposing either ID.
  await create({ Name: "Vision Lab" })
  expect(await screen.findAllByRole("row", { name: /^Vision Lab / })).toHaveLength(2)

  // Renaming sends the new name to the same ID. An unchanged field is left out.
  const edit = await openGroupAction("Research Group", "Edit")
  expect(edit.getByText("research")).toBeVisible()
  // The saved binding is shown as saved, with each queue naming its cohort.
  await waitFor(() => expect(edit.getByRole("combobox", { name: "Cluster queue" })).toHaveTextContent("research-cq (pool)"))
  expect(edit.getByRole("combobox", { name: "Cohort" })).toHaveTextContent("pool")
  fireEvent.change(edit.getByLabelText("Name"), { target: { value: "Robotics Lab" } })
  // A queue carries its cohort, so a confined group follows the next queue into its cohort.
  await chooseCombobox("Cluster queue", /^vision-cq \(vision-pool\)$/, "vision-pool")
  expect(edit.getByRole("combobox", { name: "Cohort" })).toHaveTextContent("vision-pool")
  fireEvent.click(await edit.findByLabelText("closed"))
  fireEvent.click(edit.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith(`${adminGroups}/research`, expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ display_name: "Robotics Lab", cluster_queue: "vision-cq", cohort: "vision-pool", allowed_datasets: ["open", "closed"] }),
  }))
  const rebound = within(await screen.findByRole("row", { name: /^Robotics Lab / }))
  expect(rebound.getByText("vision-cq")).toBeVisible()
  expect(rebound.getByText("vision-pool")).toBeVisible()
  expect(rebound.getByText("open, closed")).toBeVisible()

  // Returning to the configured datasets sends a reset, never an empty allowlist.
  const reset = await openGroupAction("Robotics Lab", "Edit")
  fireEvent.click(reset.getByLabelText("Override allowed datasets"))
  fireEvent.click(reset.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith(`${adminGroups}/research`, expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ reset_allowed_datasets: true }),
  }))
  expect(groups.find((group) => group.id === "research")).toMatchObject({ display_name: "Robotics Lab", cluster_queue: "vision-cq", cohort: "vision-pool", datasets_overridden: false })
})

test("a saved queue the cluster no longer has stays visible and is replaced from the server's list", async () => {
  history.replaceState({}, "", "/admin/groups")
  const { groups, fetch } = mockGroups()
  Object.assign(groups[1], { display_name: "Legacy Team", cluster_queue: "old-cq", cohort: "old-pool" })
  // The server refuses a queue that left the cluster after its list was read.
  const read = fetch.getMockImplementation()!
  fetch.mockImplementation(async (input, init) => {
    const body = init?.method === "PATCH" ? JSON.parse(String(init.body)) : undefined
    if (body?.cluster_queue === "vision-cq") return Response.json({ error: { message: 'ClusterQueue "vision-cq" is not in the cluster' } }, { status: 400 })
    return read(input, init)
  })
  render(<App />)
  const edit = await openGroupAction("Legacy Team", "Edit")
  await waitFor(() => expect(edit.getByRole("combobox", { name: "Cluster queue" })).toHaveTextContent("old-cq (not in cluster)"))
  expect(edit.getByRole("combobox", { name: "Cohort" })).toHaveTextContent("old-pool (not the cohort of old-cq)")
  fireEvent.click(edit.getByRole("combobox", { name: "Cluster queue" }))
  expect((await screen.findAllByRole("option")).map((option) => option.textContent)).toEqual([
    "Default (default-cq)", "cpu-cq", "research-cq (pool)", "vision-cq (vision-pool)", "old-cq (not in cluster)",
  ])
  fireEvent.keyDown(document.activeElement!, { key: "Escape" })
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull())
  // A rename leaves the saved binding as it is.
  fireEvent.change(edit.getByLabelText("Name"), { target: { value: "Platform Team" } })
  fireEvent.click(edit.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith(`${adminGroups}/research`, expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ display_name: "Platform Team" }),
  }))

  // A binding the server refuses is reported, and what was picked stays picked.
  const rebind = await openGroupAction("Platform Team", "Edit")
  await chooseCombobox("Cluster queue", /^vision-cq \(vision-pool\)$/)
  fireEvent.click(rebind.getByRole("button", { name: "Save changes" }))
  expect(await rebind.findByRole("alert")).toHaveTextContent('ClusterQueue "vision-cq" is not in the cluster')
  expect(rebind.getByRole("combobox", { name: "Cluster queue" })).toHaveTextContent("vision-cq (vision-pool)")

  // Returning to the default queue leaves no cohort to confine the group to.
  await chooseCombobox("Cluster queue", /^Default \(default-cq\)$/)
  expect(rebind.getByRole("combobox", { name: "Cohort" })).toHaveTextContent("None")
  fireEvent.click(rebind.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith(`${adminGroups}/research`, expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ cluster_queue: "", cohort: "" }),
  }))
  const row = within(await screen.findByRole("row", { name: /^Platform Team / }))
  const [queueCell, cohortCell] = row.getAllByRole("cell").slice(1, 3)
  expect(queueCell).toHaveTextContent("default")
  expect(cohortCell).toHaveTextContent("—")
})

test("a group edit reports an unavailable queue list and still saves what it can", async () => {
  history.replaceState({}, "", "/admin/groups")
  const { fetch } = mockGroups({ "/api/v1/admin/options": Response.json({ error: { message: "ClusterQueues are unavailable" } }, { status: 503 }) })
  render(<App />)
  const edit = await openGroupAction("Research Group", "Edit")
  expect(await edit.findByRole("alert")).toHaveTextContent("ClusterQueues are unavailable")
  // Without the list, the saved binding is shown unmarked: nothing is known to be missing.
  expect(edit.getByRole("combobox", { name: "Cluster queue" })).toHaveTextContent("research-cq")
  expect(edit.getByRole("combobox", { name: "Cohort" })).toHaveTextContent("pool")
  fireEvent.change(edit.getByLabelText("Name"), { target: { value: "Robotics Lab" } })
  fireEvent.click(edit.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(fetch).toHaveBeenCalledWith(`${adminGroups}/research`, expect.objectContaining({
    method: "PATCH", body: JSON.stringify({ display_name: "Robotics Lab" }),
  }))
})

test("admins add, promote and remove the members of a group", async () => {
  history.replaceState({}, "", "/admin/groups")
  const { groups, fetch } = mockGroups()
  render(<App />)
  const dialog = await openGroupAction("Lab", "Members")
  expect(within(dialog.getByRole("row", { name: /^riley/ })).getByText("Admin")).toBeVisible()
  expect(location.search).toBe("?selected=lab")
  fireEvent.click(within(dialog.getByRole("row", { name: /^riley/ })).getByRole("button", { name: "Make member" }))
  await waitFor(() => expect(within(dialog.getByRole("row", { name: /^riley/ })).getByText("Member")).toBeVisible())
  expect(fetch).toHaveBeenCalledWith("/api/v1/groups/lab/members/local", expect.objectContaining({ method: "PUT", body: JSON.stringify({ role: "member" }) }))
  fireEvent.keyDown(dialog.getByRole("button", { name: "Actions for lee" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Remove" }))
  const confirm = within(await screen.findByRole("dialog", { name: "Remove member" }))
  expect(groups.find((group) => group.id === "lab")?.members).toHaveLength(2)
  fireEvent.click(confirm.getByRole("button", { name: "Remove member" }))
  await waitFor(() => expect(dialog.queryByRole("row", { name: /^lee/ })).toBeNull())
  expect(fetch).toHaveBeenCalledWith("/api/v1/groups/lab/members/external", expect.objectContaining({ method: "DELETE" }))

  // Only an account that has signed in once can be added.
  fireEvent.keyDown(dialog.getByRole("combobox", { name: "Add member" }), { key: "Enter" })
  expect(await screen.findByRole("option", { name: "lee" })).toBeVisible()
  expect(screen.getAllByRole("option")).toHaveLength(1)
  fireEvent.click(screen.getByRole("option", { name: "lee" }))
  fireEvent.keyDown(dialog.getByRole("combobox", { name: "Role" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "Admin" }))
  fireEvent.click(dialog.getByRole("button", { name: "Add" }))
  await waitFor(() => expect(within(dialog.getByRole("row", { name: /^lee/ })).getByText("Admin")).toBeVisible())
  expect(fetch).toHaveBeenCalledWith("/api/v1/groups/lab/members/external", expect.objectContaining({ method: "PUT", body: JSON.stringify({ role: "admin" }) }))
  expect(groups.find((group) => group.id === "lab")?.members).toEqual([
    { tenant_id: "local", username: "riley", role: "member" }, { tenant_id: "external", username: "lee", role: "admin" },
  ])
})

test("internal legacy group IDs stay out of the edit dialog and the member sheet", async () => {
  history.replaceState({}, "", "/admin/groups")
  const { groups } = mockGroups()
  groups.push({ ...structuredClone(groupFixtures[0]), id: "legacy-0f1e2d3c", display_name: "Legacy Lab", description: "", members: [] })
  render(<App />)
  expect(await screen.findByRole("row", { name: /^Legacy Lab/ })).toBeVisible()
  expect(screen.queryByText("legacy-0f1e2d3c")).not.toBeInTheDocument()
  const edit = await openGroupAction("Legacy Lab", "Edit")
  expect(edit.queryByText("legacy-0f1e2d3c")).not.toBeInTheDocument()
  fireEvent.click(edit.getByRole("button", { name: "Cancel" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  const members = await openGroupAction("Legacy Lab", "Members")
  expect(members.queryByText("legacy-0f1e2d3c")).not.toBeInTheDocument()
})

test("a members sheet slides out with its content and reopens with fresh state", async () => {
  history.replaceState({}, "", "/admin/groups")
  // Plain mockAPI: mockGroups' built-in membership handler would answer the PUT with 204.
  mockAPI(admin, {
    "/api/v1/admin/groups": [{
      id: "lab", display_name: "Lab", description: "", cluster_queue: "", cohort: "", allowed_datasets: [], datasets_overridden: false,
      billing_state: "normal", balance_micros: 0,
      members: [{ tenant_id: "local", username: "riley", role: "admin" }, { tenant_id: "external", username: "lee", role: "member" }],
    }],
    "PUT /api/v1/groups/lab/members/external": () => Response.json({ error: { message: "Not allowed" } }, { status: 403 }),
  })
  const styles = stubSheetAnimation()
  render(<App />)
  const dialog = await openGroupAction("Lab", "Members")
  // Leave the form mid-session: the admin role picked for the next member and a failed
  // mutation's error on screen.
  fireEvent.keyDown(dialog.getByRole("combobox", { name: "Role" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "Admin" }))
  expect(dialog.getByRole("combobox", { name: "Role" })).toHaveTextContent("Admin")
  fireEvent.click(dialog.getByRole("button", { name: "Make admin" }))
  expect(await dialog.findByRole("alert")).toBeVisible()
  fireEvent.keyDown(screen.getByRole("dialog", { name: "Members of Lab" }), { key: "Escape" })
  // The closing sheet keeps its content for the slide-out.
  expect(screen.getByRole("dialog", { name: "Members of Lab" })).toBeVisible()
  screen.getByRole("dialog", { name: "Members of Lab" })
    .dispatchEvent(Object.assign(new Event("animationend"), { animationName: "slide-out-to-right" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Members of Lab" })).toBeNull())
  // Reopening starts from the initial state, never from the last session's.
  const reopened = await openGroupAction("Lab", "Members")
  expect(reopened.getByRole("combobox", { name: "Role" })).toHaveTextContent("Member")
  expect(reopened.queryByRole("alert")).toBeNull()
  styles.mockRestore()
})

test("switching tabs keeps the closing job sheet's detail until animation end", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  mockAPI(member, {
    "/api/v1/jobs?history=true": [liveTrain],
    "/api/v1/jobs/train": liveTrain,
    "/api/v1/devpods?limit=51": [],
  })
  const styles = stubSheetAnimation()
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  const sheet = await screen.findByRole("dialog", { name: "train" })
  expect(await within(sheet).findByText("Job")).toBeVisible()
  // Leaving the jobs kind while the sheet is open starts the slide-out; the departing
  // sheet must keep showing the job detail, never a DevPod detail.
  fireEvent.mouseDown(await screen.findByRole("tab", { name: "DevPods" }), { button: 0 })
  expect(screen.getByRole("dialog", { name: "train" })).toBeVisible()
  const departing = screen.getByRole("dialog", { name: "train" })
  expect(within(departing).getByText("Job")).toBeVisible()
  expect(within(departing).queryByText("Idle policy")).toBeNull()
  departing.dispatchEvent(Object.assign(new Event("animationend"), { animationName: "slide-out-to-right" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "train" })).toBeNull())
  styles.mockRestore()
})

test("a group administrator's members sheet reopens without the typed username or its suggestions", async () => {
  history.replaceState({}, "", "/admin/groups")
  mockAPI(labAdmin, {
    "/api/v1/groups": labAdminMemberships,
    "/api/v1/groups/lab": () => Response.json(labRoster()),
    "/api/v1/groups/lab/member-lookup?q=someone": [{ id: "t-ash", username: "ash" }],
  })
  const styles = stubSheetAnimation()
  render(<App />)
  const dialog = await openGroupAction("Lab", "Members")
  // The lookup debounce settles while the sheet is open and its suggestion renders.
  vi.useFakeTimers()
  fireEvent.change(dialog.getByLabelText("Add member by username"), { target: { value: "someone" } })
  await act(async () => { await vi.advanceTimersByTimeAsync(200) })
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  expect(dialog.getByRole("button", { name: "ash" })).toBeVisible()
  // Closing with a new, still pending debounce must carry neither the text nor the
  // suggestion into the next opening.
  fireEvent.change(dialog.getByLabelText("Add member by username"), { target: { value: "someone else" } })
  fireEvent.keyDown(screen.getByRole("dialog", { name: "Members of Lab" }), { key: "Escape" })
  expect(screen.getByRole("dialog", { name: "Members of Lab" })).toBeVisible()
  // Under fake timers React's own scheduler is faked too: flush the unmount through act.
  act(() => {
    screen.getByRole("dialog", { name: "Members of Lab" })
      .dispatchEvent(Object.assign(new Event("animationend"), { animationName: "slide-out-to-right" }))
  })
  expect(screen.queryByRole("dialog", { name: "Members of Lab" })).toBeNull()
  vi.useRealTimers()
  const reopened = await openGroupAction("Lab", "Members")
  expect(reopened.getByLabelText("Add member by username")).toHaveValue("")
  expect(reopened.queryByRole("listbox", { name: "Matching users" })).toBeNull()
  styles.mockRestore()
})

const labAdmin = { username: "riley", namespace: "riley", groups: ["lab"], role: "member" }
const labAdminMemberships = [{ id: "lab", display_name: "Lab", role: "admin", default: true, status: "active" }]
const labRoster = () => ({ id: "lab", display_name: "Lab", description: "", status: "active", cluster_queue: "", cohort: "",
  allowed_datasets: [], datasets_overridden: false, billing_state: "normal", balance_micros: 0,
  members: [
    { tenant_id: "t-riley", username: "riley", role: "admin" },
    { tenant_id: "t-sage", username: "sage", role: "member" },
  ] })

test("a group administrator manages the members of their group", async () => {
  history.replaceState({}, "", "/admin/groups")
  const roster = labRoster()
  const changes: [string, string][] = []
  const fetch = mockAPI(labAdmin, {
    "/api/v1/groups": labAdminMemberships,
    "/api/v1/groups/lab": () => Response.json(roster),
    "/api/v1/groups/lab/member-lookup?q=ash": [{ id: "t-ash", username: "ash" }],
    "/api/v1/groups/lab/members/t-ash": (init: RequestInit) => {
      changes.push([`${init?.method} members/t-ash`, String(init.body ?? "")])
      if (init.method === "PUT") roster.members.push({ tenant_id: "t-ash", username: "ash", role: "member" })
      if (init.method === "DELETE") roster.members = roster.members.filter((m) => m.tenant_id !== "t-ash")
      return new Response(null, { status: 204 })
    },
  })
  render(<App />)
  // The administered group lists its members.
  fireEvent.click(await screen.findByRole("button", { name: "Members of Lab" }))
  const sheet = within(await screen.findByRole("dialog", { name: "Members of Lab" }))
  expect(sheet.getByText("sage")).toBeVisible()
  // Adding resolves the username through the lookup and sends the tenant ID.
  fireEvent.change(sheet.getByLabelText("Add member by username"), { target: { value: "ash" } })
  fireEvent.click(sheet.getByRole("button", { name: "Add" }))
  await waitFor(() => expect(changes).toContainEqual(["PUT members/t-ash", JSON.stringify({ role: "member" })]))
  // The reloaded roster carries the new member, whose role changes. Target the row: sage is a
  // member too once the roster reloads.
  const row = within(await sheet.findByRole("row", { name: /ash/ }))
  fireEvent.click(row.getByRole("button", { name: "Make admin" }))
  await waitFor(() => expect(changes).toContainEqual(["PUT members/t-ash", JSON.stringify({ role: "admin" })]))
  // Removing goes through the confirm dialog, opened from the keyboard: the Radix trigger
  // listens on pointerdown and keydown, not click.
  fireEvent.keyDown(row.getByRole("button", { name: "Actions for ash" }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Remove" }))
  const confirm = within(screen.getByRole("dialog", { name: "Remove member" }))
  fireEvent.click(confirm.getByRole("button", { name: "Remove member" }))
  // The deletion only counts once the reloaded roster has dropped the member.
  await waitFor(() => expect(sheet.queryByText("ash")).toBeNull())
  expect(changes).toContainEqual(["DELETE members/t-ash", ""])
  expect(fetch).toHaveBeenCalled()
})

test("an owned artifact edits its metadata, shows its size and manages its versions", async () => {
  history.replaceState({}, "", "/artifacts")
  const artifact = { id: "owned", name: "owned", owner: "riley", owned: true, creator: true, description: "First", tags: ["legacy"],
    versions: [
      { id: "v1", version: 1, status: "approved", size_bytes: 1536 },
      { id: "v2", version: 2, status: "pending_approval", size_bytes: 2048 },
      { id: "v3", version: 3, status: "private", size_bytes: 4096 },
    ] }
  const changes: [string, string][] = []
  const fetch = mockAPI(member, {
    [artifactPage("dataset")]: { artifacts: [artifact], total: 1 },
    [scoped("/api/v1/artifacts/owned")]: () => Response.json(artifact),
    "/api/v1/artifacts/owned": (init: RequestInit) => {
      changes.push([init?.method ?? "", String(init.body)])
      return Response.json(artifact)
    },
    "/api/v1/artifacts/owned/unpublish": (init: RequestInit) => {
      changes.push(["POST /unpublish", ""])
      return new Response(null, { status: 204 })
    },
    "/api/v1/artifacts/owned/versions/2/withdraw": (init: RequestInit) => {
      changes.push(["POST /versions/2/withdraw", ""])
      return Response.json(artifact.versions[1])
    },
    "/api/v1/artifacts/owned/versions/3": (init: RequestInit) => {
      changes.push(["DELETE /versions/3", ""])
      return new Response(null, { status: 204 })
    },
  })
  render(<App />)
  // The listing renders the recorded size of the latest version.
  expect(await screen.findByText("4 KiB")).toBeVisible()
  // Opening the sheet shows the management buttons of the owner.
  fireEvent.click(await screen.findByRole("button", { name: "owned" }))
  const sheet = within(await screen.findByRole("dialog", { name: "owned" }))
  fireEvent.click(sheet.getByRole("button", { name: "Edit" }))
  const edit = within(screen.getByRole("dialog", { name: "Edit owned" }))
  fireEvent.change(edit.getByLabelText("Description"), { target: { value: "Rewritten" } })
  fireEvent.click(edit.getByRole("button", { name: "Save" }))
  await waitFor(() => expect(changes).toContainEqual(["PATCH", JSON.stringify({ description: "Rewritten", tags: ["legacy"] })]))
  fireEvent.click(sheet.getByRole("button", { name: "Unpublish" }))
  await waitFor(() => expect(changes).toContainEqual(["POST /unpublish", ""]))
  // Withdrawing a pending request goes through the version menu, opened from the keyboard.
  const pending = sheet.getByRole("button", { name: "Version v2 actions" })
  pending.focus()
  fireEvent.keyDown(pending, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Withdraw" }))
  await waitFor(() => expect(changes).toContainEqual(["POST /versions/2/withdraw", ""]))
  // Deleting a private version confirms first.
  const deletable = sheet.getByRole("button", { name: "Version v3 actions" })
  deletable.focus()
  fireEvent.keyDown(deletable, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Delete version" }))
  const confirm = within(screen.getByRole("dialog", { name: "Delete v3 of owned?" }))
  fireEvent.click(confirm.getByRole("button", { name: "Delete version" }))
  await waitFor(() => expect(changes).toContainEqual(["DELETE /versions/3", ""]))
})

test("patching a secret changes single keys without touching the others", async () => {
  history.replaceState({}, "", "/storage")
  let patch: object | undefined
  const fetch = mockAPI(member, {
    [secretsPath]: () => Response.json([{ name: "demo", keys: ["OLD_KEY", "TOKEN"] }]),
    [`${secretsPath}/demo`]: (init: RequestInit) => {
      if (init.method === "PATCH") {
        patch = JSON.parse(String(init.body))
        return Response.json({ name: "demo", keys: ["TOKEN", "NEW"] })
      }
      return Response.json([{ name: "demo", keys: ["TOKEN", "NEW"] }])
    },
  })
  const panel = within(await openSecrets())
  fireEvent.click(await panel.findByRole("button", { name: "Patch demo" }))
  const form = within(screen.getByRole("dialog", { name: "Patch demo" }))
  fireEvent.change(form.getByLabelText("Key 1"), { target: { value: "NEW" } })
  fireEvent.change(form.getByLabelText("Value 1"), { target: { value: "fresh" } })
  fireEvent.click(form.getAllByRole("checkbox")[0])
  fireEvent.click(form.getByRole("button", { name: "Patch secret" }))
  await waitFor(() => expect(patch).toEqual({ set: { NEW: "fresh" }, remove: ["OLD_KEY"] }))
  expect(fetch.mock.calls.filter(([url, init]) => url === `${secretsPath}/demo` && init?.method === "PATCH")).toHaveLength(1)
})

test("patching a secret can remove a key without naming another one", async () => {
  history.replaceState({}, "", "/storage")
  let patch: object | undefined
  mockAPI(member, {
    [secretsPath]: () => Response.json([{ name: "demo", keys: ["OLD_KEY", "TOKEN"] }]),
    [`${secretsPath}/demo`]: (init: RequestInit) => {
      if (init.method === "PATCH") {
        patch = JSON.parse(String(init.body))
        return Response.json({ name: "demo", keys: ["TOKEN"] })
      }
      return Response.json([{ name: "demo", keys: ["TOKEN"] }])
    },
  })
  const panel = within(await openSecrets())
  fireEvent.click(await panel.findByRole("button", { name: "Patch demo" }))
  const form = within(screen.getByRole("dialog", { name: "Patch demo" }))
  // The empty key row stays empty: the removal alone must pass the form's own validation.
  fireEvent.click(form.getAllByRole("checkbox")[0])
  fireEvent.click(form.getByRole("button", { name: "Patch secret" }))
  await waitFor(() => expect(patch).toEqual({ set: {}, remove: ["OLD_KEY"] }))
})

test("a platform administrator can delete an artifact of another tenant", async () => {
  history.replaceState({}, "", "/artifacts")
  const fetch = mockAPI(admin, {
    [artifactPage("dataset")]: { artifacts: [{ id: "theirs", name: "theirs", owner: "group/lab", owned: false, creator: false, versions: [{ id: "tv1", version: 1, status: "approved" }] }], total: 1 },
    [scoped("/api/v1/artifacts/theirs")]: { id: "theirs", name: "theirs", owner: "group/lab", owned: false, creator: false, versions: [{ id: "tv1", version: 1, status: "approved" }] },
    "/api/v1/artifacts/theirs": () => new Response(null, { status: 204 }),
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "theirs" }))
  const sheet = within(await screen.findByRole("dialog", { name: "theirs" }))
  // The platform administrator neither owns nor created the artifact; Delete is theirs alone
  // here - no New version, no Edit.
  expect(sheet.queryByRole("button", { name: "New version" })).toBeNull()
  expect(sheet.queryByRole("button", { name: "Edit" })).toBeNull()
  fireEvent.click(sheet.getByRole("button", { name: "Delete" }))
  const confirm = within(screen.getByRole("dialog", { name: "Delete theirs?" }))
  fireEvent.click(confirm.getByRole("button", { name: "Delete" }))
  await waitFor(() => expect(fetch.mock.calls.some(([url, init]) =>
    url === "/api/v1/artifacts/theirs" && init?.method === "DELETE")).toBe(true))
})

test("the approvals page previews a pending version for an administrator outside every group", async () => {
  history.replaceState({}, "", "/admin/artifacts")
  mockAPI(admin, {
    "/api/v1/admin/artifacts/pending": [{ id: "pv1", artifact_id: "a1", owner: "group/lab", name: "weights", type: "dataset", version: 1, status: "pending_approval", size_bytes: 10 }],
    "/api/v1/admin/storage/settings": { require_public_approval: true },
    "/api/v1/artifact-versions/pv1/files": { entries: [{ name: "weights.bin", size: 10 }] },
  })
  render(<App />)
  // The administrator belongs to no group; the preview must not answer the group scope.
  fireEvent.click(await screen.findByRole("button", { name: "Browse" }))
  expect(await screen.findByRole("dialog", { name: "weights v1 files" })).toBeVisible()
  expect(await screen.findByText("weights.bin")).toBeVisible()
})

test("a group administrator's /admin/groups survives the memberships loading", async () => {
  history.replaceState({}, "", "/admin/groups")
  let release!: (response: Response) => void
  const hold = new Promise<Response>((resolve) => { release = resolve })
  mockAPI(labAdmin, {
    "/api/v1/groups": () => hold,
    "/api/v1/groups/lab": labRoster(),
  })
  render(<App />)
  // Releasing the memberships after the first render must not bounce the route to /overview.
  release(Response.json(labAdminMemberships))
  expect(await screen.findByRole("heading", { name: "Groups" })).toBeVisible()
  fireEvent.click(await screen.findByRole("button", { name: "Members of Lab" }))
  expect(await screen.findByRole("dialog", { name: "Members of Lab" })).toBeVisible()
  expect(location.pathname).toBe("/admin/groups")
})

const evalJob = { name: "eval", uid: "old", kind: "job", status: "Running", group: "lab", pods: [] }

// Radix defers a detail sheet's pointer-down-outside dismissal to the click, which runs after
// the clicked control's own navigation. A pointer-down whose click already moved the URL must
// not dismiss the sheet: closing would fire its own navigation and override the link's, so the
// sheet follows the URL instead. A pointer-down alone dismisses nothing.
const sheetJobs = (train = liveTrain) => ({
  "/api/v1/jobs?history=true": [train, evalJob],
  "/api/v1/jobs/train": train,
  "/api/v1/jobs/eval": evalJob,
  "/api/v1/devpods?limit=51": [],
})

async function openStorageLink(sheet: string) {
  const storage = within(screen.getByRole("navigation", { name: "Workspace" })).getByRole("link", { name: "Storage & Secrets" })
  fireEvent.pointerDown(storage, { button: 0 })
  // The deferred dismissal has not fired yet: the sheet is still open and the URL unchanged.
  expect(screen.getByRole("dialog", { name: sheet })).toBeVisible()
  fireEvent.click(storage)
  return storage
}

test("a sidebar link navigates out of an open job sheet", async () => {
  history.replaceState({}, "", "/workloads/jobs?status=Running")
  const pushes = vi.spyOn(window.history, "pushState")
  const replaces = vi.spyOn(window.history, "replaceState")
  const go = vi.spyOn(window.history, "go")
  mockAPI(member, sheetJobs())
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await screen.findByRole("dialog", { name: "train" })
  const [basePush, baseReplace] = [pushes.mock.calls.length, replaces.mock.calls.length]
  await openStorageLink("train")
  expect(location.pathname).toBe("/storage")
  // Only the link's own navigation ran: no replacement or back-step from the closing sheet.
  expect(pushes.mock.calls.length).toBe(basePush + 1)
  expect(replaces.mock.calls.length).toBe(baseReplace)
  expect(go).not.toHaveBeenCalled()
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("a sidebar link navigates out of a deep-linked job sheet", async () => {
  history.replaceState({}, "", "/workloads/jobs/train?uid=new&group=lab")
  const pushes = vi.spyOn(window.history, "pushState")
  const replaces = vi.spyOn(window.history, "replaceState")
  mockAPI(member, sheetJobs())
  render(<App />)
  await screen.findByRole("dialog", { name: "train" })
  const [basePush, baseReplace] = [pushes.mock.calls.length, replaces.mock.calls.length]
  await openStorageLink("train")
  expect(location.pathname).toBe("/storage")
  // The deep-linked sheet's replace-to-list close must not swallow the link's push either.
  expect(pushes.mock.calls.length).toBe(basePush + 1)
  expect(replaces.mock.calls.length).toBe(baseReplace)
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("clicking another job row switches an open sheet", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  // The dismissal must not answer the row click with a back-step; its call is recorded
  // synchronously, so the spy needs no traversal to land.
  const go = vi.spyOn(window.history, "go")
  mockAPI(member, sheetJobs())
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await screen.findByRole("dialog", { name: "train" })
  const evalLink = screen.getByRole("link", { name: "eval" })
  fireEvent.pointerDown(evalLink, { button: 0 })
  expect(screen.getByRole("dialog", { name: "train" })).toBeVisible()
  fireEvent.click(evalLink)
  expect(go).not.toHaveBeenCalled()
  expect(location.pathname).toBe("/workloads/jobs/eval")
  expect(await screen.findByRole("dialog", { name: "eval" })).toBeVisible()
  expect(screen.queryByRole("dialog", { name: "train" })).toBeNull()
})

test("a pointer-down outside that does not navigate still closes the sheet", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  const go = vi.spyOn(window.history, "go")
  mockAPI(member, sheetJobs())
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await screen.findByRole("dialog", { name: "train" })
  const heading = screen.getByRole("heading", { name: "Workloads" })
  fireEvent.pointerDown(heading, { button: 0 })
  fireEvent.click(heading)
  // Without a navigation the dismissal closes the sheet with a back-step to its entry.
  expect(go).toHaveBeenCalledTimes(1)
  await waitFor(() => expect(location.pathname).toBe("/workloads/jobs"))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("a sidebar link navigates out of an open catalog sheet", async () => {
  history.replaceState({}, "", "/admin/catalog")
  mockAPI(admin, {
    "/api/v1/admin/catalog": { flavors: [gpuFlavor] },
    "/api/v1/admin/billing/summary": { currency: "USD" },
  })
  render(<App />)
  const row = within(await screen.findByRole("row", { name: /vgpu-8g-25c/ }))
  fireEvent.keyDown(row.getByRole("button", { name: `Actions for ${gpuFlavor.name}` }), { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "View details" }))
  await screen.findByRole("dialog", { name: gpuFlavor.name })
  await openStorageLink(gpuFlavor.name)
  expect(location.pathname).toBe("/storage")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

// Switching rows must not stack a history entry per viewed row: the switch replaces the open
// sheet's entry and claims no open-from-the-list state, so closing always lands on the list.
async function switchToEval() {
  const evalLink = await screen.findByRole("link", { name: "eval" })
  fireEvent.pointerDown(evalLink, { button: 0 })
  fireEvent.click(evalLink)
  return screen.findByRole("dialog", { name: "eval" })
}

test("closing a switched sheet returns to the list, not the previous row", async () => {
  history.replaceState({}, "", "/workloads/jobs?status=Running")
  mockAPI(member, sheetJobs())
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await screen.findByRole("dialog", { name: "train" })
  await switchToEval()
  fireEvent.keyDown(screen.getByRole("dialog", { name: "eval" }), { key: "Escape" })
  // The list keeps its filters, plus the group the rows are read under.
  expect(location.pathname + location.search).toBe("/workloads/jobs?status=Running&group=lab")
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "eval" })).toBeNull())
  expect(await screen.findByRole("link", { name: "train" })).toBeVisible()
})

test("after switching rows, Back from the sheet lands on the list", async () => {
  history.replaceState({}, "", "/workloads/jobs")
  mockAPI(member, sheetJobs())
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await screen.findByRole("dialog", { name: "train" })
  const length = window.history.length
  await switchToEval()
  // The switch replaced train's entry: viewing rows adds no history.
  expect(window.history.length).toBe(length)
  history.back()
  await waitFor(() => {
    expect(location.pathname).toBe("/workloads/jobs")
    expect(screen.queryByRole("dialog")).toBeNull()
  })
  expect(await screen.findByRole("link", { name: "train" })).toBeVisible()
})

test("a switched sheet opened from a deep link closes to the list", async () => {
  history.replaceState({}, "", "/workloads/jobs/train?uid=new&group=lab")
  const go = vi.spyOn(window.history, "go")
  mockAPI(member, sheetJobs())
  render(<App />)
  await screen.findByRole("dialog", { name: "train" })
  await switchToEval()
  fireEvent.keyDown(screen.getByRole("dialog", { name: "eval" }), { key: "Escape" })
  // Closing must stay inside the app: no back-step across the deep link's entry.
  expect(go).not.toHaveBeenCalled()
  expect(location.pathname + location.search).toBe("/workloads/jobs?group=lab")
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "eval" })).toBeNull())
})

test("closing a sheet opened from the list returns to that list entry", async () => {
  history.replaceState({}, "", "/workloads/jobs?status=Running")
  mockAPI(member, sheetJobs())
  render(<App />)
  fireEvent.click(await screen.findByRole("link", { name: "train" }))
  await screen.findByRole("dialog", { name: "train" })
  fireEvent.keyDown(screen.getByRole("dialog", { name: "train" }), { key: "Escape" })
  // One back-step to the very entry the sheet was opened from: same URL, same history index.
  await waitFor(() => expect(location.pathname + location.search).toBe("/workloads/jobs?status=Running"))
  expect(window.history.state?.idx).toBe(0)
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})

test("the DevPod sheet keeps Clone, Start, the actions menu and refresh on one row", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  mockAPI(member, {
    [devPods]: [{ ...studioPod, status: "Stopped" }], [studio]: { ...studioPod, status: "Stopped" },
    [`${studio}/metrics`]: { name: "studio", pods: [] },
  })
  render(<App />)
  const sheet = within(await screen.findByRole("dialog", { name: "studio" }))
  const clone = await sheet.findByRole("button", { name: "Clone" })
  const start = sheet.getByRole("button", { name: "Start" })
  const menu = sheet.getByRole("button", { name: "More DevPod actions" })
  const refresh = sheet.getByRole("button", { name: "Refresh DevPod" })
  const row = clone.parentElement!
  expect(row).toBe(start.parentElement)
  expect(row).toBe(menu.parentElement)
  expect(row).toBe(refresh.parentElement)
  const following = Node.DOCUMENT_POSITION_FOLLOWING
  expect(clone.compareDocumentPosition(start) & following).toBeTruthy()
  expect(start.compareDocumentPosition(menu) & following).toBeTruthy()
  expect(menu.compareDocumentPosition(refresh) & following).toBeTruthy()
})
