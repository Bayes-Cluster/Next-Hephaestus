import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { App } from "../app"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const member = { username: "riley", namespace: "riley", groups: [], role: "member" }
const memberships = [{ id: "lab", display_name: "Lab", role: "member", default: true }]
const devPods = "/api/v1/devpods"
const studio = `${devPods}/studio`
const studioPod = {
  name: "studio", uid: "studio-1", status: "Running", flavor: "cpu-small", image: "heph/pytorch:latest", ports: [8888],
  queue: "default", pod_name: "studio-abc", created_at: "2026-12-06T10:00:00Z", last_active_at: "2026-12-06T10:05:00Z",
  stop_reason: "", on_idle: "stop", idle_timeout_minutes: 30,
}

// Stopping converges on its own: the drawer polls the DevPod while it is unsettled — the stub
// answers Queued once, then Stopped — and stops polling once it settles.
test("the devpod drawer polls after stopping until the pod settles", async () => {
  history.replaceState({}, "", "/workloads/devpods/studio")
  let terminated = false
  let polls = 0
  const stopping = { ...studioPod, status: "Queued" }
  const stopped = { ...studioPod, status: "Stopped", stop_reason: "manual" }
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (init?.method === "POST" && path === `${studio}/stop`) {
      terminated = true
      return Response.json(stopping)
    }
    if (path === studio) {
      if (!terminated) return Response.json(studioPod)
      polls++
      return Response.json(polls >= 2 ? stopped : stopping)
    }
    if (path === devPods) {
      return Response.json(terminated ? [polls >= 2 ? stopped : stopping] : [studioPod])
    }
    if (path === `${studio}/metrics`) return Response.json({ name: "studio", pods: [] })
    if (path === "/api/v1/me") return Response.json(member)
    if (path === "/api/v1/groups") return Response.json(memberships)
    return Response.json({})
  })
  vi.stubGlobal("fetch", fetch)
  const storage = new Map<string, string>()
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
  })
  vi.stubGlobal("sessionStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
  })
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false, media: query, onchange: null,
    addListener() {}, removeListener() {}, addEventListener() {}, removeEventListener() {}, dispatchEvent: () => false,
  }))
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "studio" }))
  fireEvent.click(await drawer.findByRole("button", { name: "Stop" }))
  const form = within(screen.getByRole("dialog", { name: "Stop studio?" }))
  fireEvent.click(form.getByRole("button", { name: "Stop" }))

  // The action's own response leaves the pod unsettled, so the drawer polls until Stopped.
  await waitFor(() => expect(drawer.getByText("Stopped")).toBeVisible(), { timeout: 10000 })
  expect(polls).toBeGreaterThan(0)
  // Settled: the polling stops.
  const readsAtSettle = polls
  await waitFor(() => expect(polls).toBe(readsAtSettle), { timeout: 4000 })
})
