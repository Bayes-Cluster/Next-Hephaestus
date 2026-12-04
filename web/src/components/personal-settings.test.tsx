import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { PersonalSettings } from "./personal-settings"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

test("shows the secret only after creation and revokes by ID", async () => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
  const record = { id: "id-1", name: "CI", scope: ["read:rest"], expires_at: "2026-12-05T00:00:00Z" }
  const secret = "fixture-one-time-secret"
  let records: typeof record[] = []
  const fetcher = vi.fn(async (_path: string, init?: RequestInit) => {
    if (init?.method === "POST") {
      expect(JSON.parse(String(init.body))).toEqual({ name: "CI", scope: ["read:rest"], expires_in: 86400 })
      records = [record]
      return Response.json({ ...record, token: secret }, { status: 201 })
    }
    if (init?.method === "DELETE") {
      records = []
      return new Response(null, { status: 204 })
    }
    return Response.json(records)
  })
  vi.stubGlobal("fetch", fetcher)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const settings = <QueryClientProvider client={client}><PersonalSettings onClose={() => {}} /></QueryClientProvider>
  const view = render(settings)
  await screen.findByText("No active tokens")
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "CI" } })
  fireEvent.click(screen.getByRole("button", { name: "Create token" }))
  await screen.findByText(secret)
  view.unmount()
  render(settings)
  const revoke = await screen.findByRole("button", { name: "Revoke CI" })
  expect(screen.queryByText(secret)).toBeNull()
  fireEvent.click(revoke)
  expect(screen.getByRole("dialog", { name: "Revoke CI?" })).toBeTruthy()
  expect(fetcher.mock.calls.some(([, init]) => init?.method === "DELETE")).toBe(false)
  fireEvent.click(screen.getByRole("button", { name: "Revoke token" }))
  await waitFor(() => expect(fetcher).toHaveBeenCalledWith("/api/v1/tokens/id-1", expect.objectContaining({ method: "DELETE" })))
  await screen.findByText("No active tokens")
})
