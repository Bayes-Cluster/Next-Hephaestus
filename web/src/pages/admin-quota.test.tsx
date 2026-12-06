import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { EditTenant } from "./admin"
import type { AdminTenantInfo } from "@/lib/types"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// The Radix Select inside the dialog measures itself with a ResizeObserver, which jsdom lacks.
const resizeObserver = () => vi.stubGlobal("ResizeObserver", class {
  observe() {}
  unobserve() {}
  disconnect() {}
})

const tenant: AdminTenantInfo = {
  id: "tenant-1", username: "alice", namespace: "u-alice", auth_source: "local", role: "member", status: "active",
  isolation_profile: "", public_approval_exempt: false, max_storage: "20Gi", max_volumes: 4,
}

// The storage quotas ride the tenants PATCH the dialog already sends: an empty max_storage
// resets to the default, and the checkbox clears the volume limit.
test("sends the storage quotas on the tenant patch", async () => {
  resizeObserver()
  const patches: { path: string; body: unknown }[] = []
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path === "/api/v1/admin/options") return Response.json({ isolation_profiles: [] })
    if (init?.method === "PATCH" && path === "/api/v1/admin/tenants/tenant-1") {
      const body = JSON.parse(String(init.body))
      patches.push({ path, body })
      return Response.json({ ...tenant, ...body })
    }
    return Response.json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    <EditTenant tenant={tenant} onClose={() => {}} refresh={() => {}} />
  </QueryClientProvider>)
  const storage = await screen.findByLabelText("Max storage (empty restores the default)")
  expect(storage).toHaveValue("20Gi")
  fireEvent.change(storage, { target: { value: "" } })
  fireEvent.change(screen.getByLabelText("Max volumes"), { target: { value: "9" } })
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(patches).toHaveLength(1))
  expect(patches[0].body).toEqual({ max_storage: "", max_volumes: 9 })
})

// A successful save closes the dialog, so the reset case is its own render: ticking the
// checkbox sends one PATCH with reset_max_volumes and no volume count.
test("clears the volume limit through the reset flag", async () => {
  resizeObserver()
  const patches: { path: string; body: unknown }[] = []
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path === "/api/v1/admin/options") return Response.json({ isolation_profiles: [] })
    if (init?.method === "PATCH" && path === "/api/v1/admin/tenants/tenant-1") {
      const body = JSON.parse(String(init.body))
      patches.push({ path, body })
      return Response.json({ ...tenant, ...body })
    }
    return Response.json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    <EditTenant tenant={tenant} onClose={() => {}} refresh={() => {}} />
  </QueryClientProvider>)
  await screen.findByLabelText("Max storage (empty restores the default)")
  fireEvent.change(screen.getByLabelText("Max storage (empty restores the default)"), { target: { value: "" } })
  fireEvent.click(screen.getByLabelText("Clear the volume limit"))
  expect(screen.getByLabelText("Max volumes")).toBeDisabled()
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  await waitFor(() => expect(patches).toHaveLength(1))
  expect(patches[0].body).toEqual({ max_storage: "", reset_max_volumes: true })
})
