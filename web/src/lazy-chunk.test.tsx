import "@testing-library/jest-dom/vitest"
import { fireEvent, render, screen } from "@testing-library/react"
import { expect, test, vi } from "vitest"
import { App } from "./app"

const admin = { username: "riley", namespace: "riley", groups: [], role: "admin" }

// A deploy that removes an old chunk makes the dynamic import of a route this tab never loaded
// reject. The boundary must keep the shell up and offer a way back instead of blanking out.
vi.mock("@/pages/billing-admin", () => {
  throw new Error("chunk removed from the origin")
})

test("a lazy chunk that fails to load leaves the shell up with a way back", async () => {
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const path = String(input)
    if (path === "/api/v1/me") return Response.json(admin)
    if (path === "/api/v1/groups") return Response.json([{ id: "lab", display_name: "Lab", role: "member", default: true }])
    return Response.json([])
  })
  vi.stubGlobal("fetch", fetch)
  vi.stubGlobal("EventSource", class extends EventTarget { close = vi.fn() })
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} })
  const storage = new Map<string, string>()
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
  })

  history.replaceState({}, "", "/admin/billing")
  render(<App />)
  // The shell survives: the sidebar navigation and the page heading are still on screen.
  expect(await screen.findByRole("navigation", { name: "Workspace" })).toBeVisible()
  expect(await screen.findByRole("heading", { name: "Billing Admin" })).toBeVisible()
  // The page area shows the failure with a recovery action instead of a blank dashboard.
  expect(await screen.findByRole("alert")).toBeVisible()
  expect(screen.getByRole("button", { name: "Reload" })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Reload" }))
})
