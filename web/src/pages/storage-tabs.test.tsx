import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { Storage } from "./storage"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// The stub keys by the bare path: the page appends its own query strings. The volumes list is
// the page's first query and needs an array, or the volumes table crashes the whole page.
const fixtures = {
  "/api/v1/volumes": [],
  "/api/v1/data": { objects: [{ path: "runs/weights.bin", size: 1024 }], prefixes: ["runs/"] },
  "/api/v1/storage-sources": [{ name: "lake", endpoint: "http://s3", bucket: "bucket", secret_name: "lake-creds" }],
  "/api/v1/git-credentials": [{ host: "github.com", secret_name: "github" }],
  "/api/v1/exports": [{ id: "exp-1", source_type: "workspace", source_name: "demo", source_path: "/workspace",
    destination: "s3://lake/out", status: "failed", attempts: 1, created_at: "2026-12-06T00:00:00Z", updated_at: "2026-12-06T00:05:00Z" }],
}

// The Storage page lists tenant data, sources, Git bindings and exports, retries a failed
// export, and puts the destructive data, source and unbind deletions behind a confirm.
test("data, sources, git and exports tabs", async () => {
  vi.stubGlobal("fetch", vi.fn(async (raw: string, init?: RequestInit) => {
    const path = raw.split("?")[0]
    if (init?.method === "DELETE") return new Response(null, { status: 204 })
    if (init?.method === "POST") return Response.json({})
    if (path === "/api/v1/secrets") return Response.json([])
    if (path === "/api/v1/volumes") return Response.json([])
    return Response.json(fixtures[path as keyof typeof fixtures] ?? {})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Storage /></QueryClientProvider>)

  // Radix Tabs activate on pointer down, not on click. The prefix row shows its path; only
  // the delete action is labelled with the wildcard the confirmation would use. The row's
  // actions open a Radix menu, which opens on key down.
  fireEvent.mouseDown(screen.getByRole("tab", { name: "Data" }), { button: 0 })
  expect(await screen.findByText("runs/weights.bin")).toBeInTheDocument()
  expect(screen.getByText("runs/")).toBeInTheDocument()
  const dataActions = screen.getAllByRole("button", { name: "Actions for runs/*" })[0]
  fireEvent.keyDown(dataActions, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }))
  fireEvent.click(await screen.findByRole("button", { name: "Delete data" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith(
    expect.stringContaining(`/api/v1/data?path=${encodeURIComponent("runs/")}&recursive=true`),
    expect.objectContaining({ method: "DELETE" })))

  fireEvent.mouseDown(screen.getByRole("tab", { name: "Sources" }), { button: 0 })
  expect(await screen.findByText("lake")).toBeInTheDocument()
  const lakeActions = screen.getByRole("button", { name: "Actions for lake" })
  fireEvent.keyDown(lakeActions, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }))
  fireEvent.click(await screen.findByRole("button", { name: "Delete source" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/storage-sources/lake", expect.objectContaining({ method: "DELETE" })))

  fireEvent.mouseDown(screen.getByRole("tab", { name: "Git" }), { button: 0 })
  expect(await screen.findByText("github.com")).toBeInTheDocument()
  const bindingActions = screen.getByRole("button", { name: "Actions for github.com" })
  fireEvent.keyDown(bindingActions, { key: "Enter" })
  fireEvent.click(await screen.findByRole("menuitem", { name: "Delete" }))
  fireEvent.click(await screen.findByRole("button", { name: "Unbind host" }))
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/git-credentials/github.com", expect.objectContaining({ method: "DELETE" })))

  fireEvent.mouseDown(screen.getByRole("tab", { name: "Exports" }), { button: 0 })
  const retry = await screen.findByRole("button", { name: "Retry export s3://lake/out" })
  fireEvent.click(retry)
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/exports/exp-1/retry", expect.objectContaining({ method: "POST" })))
})
