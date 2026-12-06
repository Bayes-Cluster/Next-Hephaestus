import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { PersonalSettings } from "./personal-settings"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// While the one-time secret is on screen, an Escape key press must not close the dialog and
// discard the token; only the Done button does.
test("escape does not discard the one-time token", async () => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (init?.method === "POST") {
      return Response.json({ id: "id-1", name: "CI", scope: ["rest"], expires_at: "2026-12-07T00:00:00Z", token: "fixture-secret" }, { status: 201 })
    }
    return Response.json([])
  }))
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><PersonalSettings onClose={onClose} /></QueryClientProvider>)
  await screen.findByText("No active tokens")
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "CI" } })
  fireEvent.click(screen.getByRole("button", { name: "Create token" }))
  const secret = await screen.findByText("fixture-secret")

  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" })
  expect(screen.getByText("fixture-secret")).toBe(secret)
  expect(screen.getByText("Copy your token now. It will only be shown once.")).toBeInTheDocument()
  expect(onClose).not.toHaveBeenCalled()

  // Done still dismisses it.
  // Done clears the secret and closes the token dialog; the settings dialog around it stays
  // open, so its onClose is rightly never called.
  fireEvent.click(screen.getByRole("button", { name: "Done" }))
  await screen.findByText("No active tokens")
  expect(screen.queryByText("fixture-secret")).toBeNull()
  expect(screen.queryByLabelText("New token")).toBeNull()
  expect(onClose).not.toHaveBeenCalled()
})
