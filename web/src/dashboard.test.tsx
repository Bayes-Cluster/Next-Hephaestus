import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import { App } from "./app"
import { formatCredits } from "./lib/format"

// Radix scrolls the focused option into view when a select opens.
Element.prototype.scrollIntoView ??= () => {}

const member = { username: "riley", namespace: "riley", groups: [], role: "member" }
const admin = { ...member, role: "admin" }
const tenants = [
  { id: "local", username: "riley", auth_source: "local", status: "active", role: "admin" },
  { id: "external", username: "lee", auth_source: "external_sso", status: "pending_approval", role: "member" },
  { id: "", username: "avery", auth_source: "external_sso", status: "pending_approval", role: "member" },
]

function mockAPI(me: object | null, routes: Record<string, unknown> = {}) {
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (init?.method && init.method !== "GET") return new Response(null, { status: 204 })
    if (path === "/api/v1/me" && !me) return new Response(null, { status: 401 })
    return Response.json(path === "/api/v1/me" ? me : routes[path] ?? [])
  })
  vi.stubGlobal("fetch", fetch)
  return fetch
}

beforeEach(() => {
  const storage = new Map<string, string>()
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
  })
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  history.replaceState({}, "", "/")
})

test("signed-out users can start OAuth2 with their current page as the return path", async () => {
  history.replaceState({}, "", "/jobs")
  mockAPI(null)
  render(<App />)
  const link = await screen.findByRole("link", { name: "Sign in with OAuth2" })
  expect(link).toHaveAttribute("href", "/auth/login?next=%2Fjobs")
})

test("members can navigate workspace views", async () => {
  mockAPI(member)
  render(<App />)
  const navigation = await screen.findByRole("navigation", { name: "Dashboard" })
  for (const name of ["Overview", "Jobs", "DevPods", "Workflows", "Billing"]) {
    fireEvent.click(within(navigation).getByRole("link", { name }))
    expect(await screen.findByRole("heading", { level: 1, name })).toBeVisible()
    await screen.findByRole("button", { name: "Refresh" })
  }
  expect(within(navigation).queryByText("Users & Tenants")).toBeNull()
  expect(within(navigation).queryByText("Catalog")).toBeNull()
})

test("admins can edit a catalog image", async () => {
  history.replaceState({}, "", "/admin/catalog")
  const fetch = mockAPI(admin, {
    "/api/v1/admin/catalog": { images: [{ name: "studio", image: "alpine:3" }], flavors: [] },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit studio" }))
  fireEvent.change(screen.getByRole("textbox", { name: "Container image" }), { target: { value: "alpine:edge" } })
  fireEvent.click(screen.getByRole("button", { name: "Save image" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/images/studio", expect.objectContaining({
    method: "PUT", body: expect.stringContaining("alpine:edge"),
  })))
})

test("Create DevPod fills and submits the selected image's default ports", async () => {
  history.replaceState({}, "", "/devpods")
  const fetch = mockAPI(member, {
    "/api/v1/flavors": [{ name: "cpu-small", local_queue: "default", cpu: "2", memory: "4Gi", supported_kinds: ["devpod"] }],
    "/api/v1/images": [
      { name: "pytorch-cpu", image: "python:3.12-slim", description: "Python development", default_ports: [6006, 8080] },
      { name: "jupyter-minimal", image: "quay.io/jupyter/minimal-notebook:python-3.12", description: "JupyterLab", default_ports: [8888] },
    ],
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Create DevPod" }))
  const dialog = within(screen.getByRole("dialog", { name: "Create DevPod" }))
  const image = await dialog.findByRole("combobox", { name: "Container image" })
  expect(image).toHaveTextContent("pytorch-cpu — python:3.12-slim")
  const ports = dialog.getByRole("textbox", { name: "Ports (optional)" })
  expect(ports).toHaveValue("6006, 8080")
  fireEvent.change(ports, { target: { value: "9000" } })
  expect(ports).toHaveValue("9000")

  fireEvent.keyDown(image, { key: "Enter" })
  const options = within(await screen.findByRole("listbox"))
  expect(options.getByRole("option", { name: "pytorch-cpu — python:3.12-slim" })).toBeVisible()
  fireEvent.click(options.getByRole("option", { name: /jupyter-minimal/ }))
  expect(image).toHaveTextContent("jupyter-minimal")
  expect(ports).toHaveValue("8888")

  fireEvent.click(dialog.getByRole("button", { name: "Create DevPod" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/devpods", expect.objectContaining({
    method: "POST", credentials: "include", body: JSON.stringify({ flavor: "cpu-small", image: "jupyter-minimal", ports: [8888] }),
  })))
})

test("Create DevPod shows an empty state when no images are configured", async () => {
  history.replaceState({}, "", "/devpods")
  mockAPI(member, { "/api/v1/images": [] })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Create DevPod" }))
  const dialog = within(screen.getByRole("dialog", { name: "Create DevPod" }))
  expect(await dialog.findByText("No images configured")).toBeVisible()
})

test("pending accounts get a status message without loading workspace tables", async () => {
  const fetch = mockAPI({ ...member, status: "pending_approval" })
  render(<App />)
  expect(await screen.findByRole("alert")).toHaveTextContent("Pending approval")
  expect(fetch).toHaveBeenCalledTimes(1)
})

test("local users can be deleted and external tenants can be approved", async () => {
  history.replaceState({}, "", "/admin/tenants")
  const fetch = mockAPI(admin, { "/api/v1/admin/tenants": { tenants, directory_enabled: true } })
  render(<App />)
  const local = within(await screen.findByRole("row", { name: /riley.*Local/ }))
  const external = within(screen.getByRole("row", { name: /lee.*External SSO/ }))
  expect(local.getByRole("button", { name: "Delete user" })).toBeEnabled()
  expect(external.queryByRole("button", { name: "Delete user" })).toBeNull()
  const directoryOnly = within(screen.getByRole("row", { name: /avery.*External SSO/ }))
  expect(directoryOnly.getByText("First sign-in required")).toBeVisible()
  expect(directoryOnly.getByRole("button", { name: "Approve" })).toBeDisabled()
  fireEvent.click(external.getByRole("button", { name: "Approve" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/tenants/external", expect.objectContaining({
    method: "PATCH", credentials: "include", body: JSON.stringify({ status: "active" }),
  })))
})

test("micro-credit formatting preserves fractional amounts", () => {
  expect(formatCredits(1_234_567, "USD")).toBe("$1.234567")
  expect(formatCredits(1, "credits")).toBe("0.000001 credits")
})

test("granting credits sends the selected tenant and integer micro-credit amount", async () => {
  history.replaceState({}, "", "/admin/billing")
  const fetch = mockAPI(admin, {
    "/api/v1/admin/billing/summary": { currency: "credits", tenants: [{ tenant_id: "local", username: "riley" }] },
    "/api/v1/admin/tenants": { tenants, directory_enabled: true },
  })
  render(<App />)
  fireEvent.click(await screen.findByRole("button", { name: "Grant credits to riley" }))
  const dialog = within(screen.getByRole("dialog", { name: "Grant / Top Up Credits" }))
  fireEvent.change(dialog.getByLabelText("Amount (credits)"), { target: { value: "2.030001" } })
  fireEvent.change(dialog.getByLabelText("Note"), { target: { value: "Research allocation" } })
  fireEvent.click(dialog.getByRole("button", { name: "Apply credits" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/admin/billing/credits", expect.objectContaining({
    method: "POST", credentials: "include",
    body: JSON.stringify({ tenant_id: "local", entry_type: "grant", amount_micros: 2_030_001, note: "Research allocation" }),
  })))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
})
