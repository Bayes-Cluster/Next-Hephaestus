import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { App } from "../app"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// The app shell reads localStorage for the theme and the group scope at start; jsdom lacks it.
const stubBrowser = () => {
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
}

const member = { username: "riley", namespace: "riley", groups: [], role: "member" }
const memberships = [{ id: "lab", display_name: "Lab", role: "member", default: true }]
const pipeline = {
  name: "pipeline", status: "Running", nodes: [
    { id: "pipeline", name: "pipeline", display_name: "Pipeline DAG", type: "DAG", phase: "Running" },
  ],
}

// Terminate converges on its own: the drawer polls the workflow until a terminal phase lands,
// instead of waiting for the event stream.
test("the workflow drawer polls after termination until the phase is terminal", async () => {
  history.replaceState({}, "", "/workloads/workflows/pipeline")
  const terminating = "/api/v1/workflows/pipeline/terminate"
  let polls = 0
  let terminated = false
  const draining = { ...pipeline, status: "Terminating" }
  const drained = { ...pipeline, status: "Failed", nodes: pipeline.nodes.map((node) => ({ ...node, phase: "Failed" })) }
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    if (init?.method === "POST" && path === terminating) {
      terminated = true
      return new Response(null, { status: 204 })
    }
    if (path === "/api/v1/workflows/pipeline") {
      if (!terminated) return Response.json(pipeline)
      polls++
      return Response.json(polls >= 2 ? drained : draining)
    }
    if (path === "/api/v1/workflows") {
      return Response.json(terminated ? [polls >= 2 ? drained : draining] : [pipeline])
    }
    if (path === "/api/v1/me") return Response.json(member)
    if (path === "/api/v1/groups") return Response.json(memberships)
    return Response.json({})
  })
  vi.stubGlobal("fetch", fetch)
  stubBrowser()
  render(<App />)
  const drawer = within(await screen.findByRole("dialog", { name: "pipeline" }))
  const trigger = await drawer.findByRole("button", { name: "Workflow actions" })
  fireEvent.keyDown(trigger, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Terminate" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Terminate pipeline?" }))
  fireEvent.click(dialog.getByRole("button", { name: "Terminate" }))

  // The status shows Terminating right away, and the drawer polls until Failed arrives.
  await screen.findByText("Terminating")
  await waitFor(() => expect(screen.getAllByText("Failed").length).toBeGreaterThan(0), { timeout: 5000 })
  expect(polls).toBeGreaterThan(0)
})
