import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { ArchiveUploadDialog } from "./artifacts"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

class FakeXHR {
  static instances: FakeXHR[] = []
  onload: (() => void) | null = null
  onabort: (() => void) | null = null
  onerror: (() => void) | null = null
  upload = { onprogress: null as (() => void) | null }
  status = 0
  private headers: Record<string, string> = {}
  open(_method: string, _url: string) {}
  setRequestHeader(name: string, value: string) { this.headers[name] = value }
  send() { FakeXHR.instances.push(this) }
  abort() { this.onabort?.() }
  finish(status: number) { this.status = status; this.onload?.() }
}

const target = {
  action: "upload" as const,
  artifact: { id: "a1", owner: "alice", name: "weights", type: "model", description: "", tags: [], versions: [] },
  version: 3, group: "",
}

const dialog = () => (
  <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <ArchiveUploadDialog target={target} onClose={() => {}} onCloseAutoFocus={() => {}} refresh={async () => {}} />
  </QueryClientProvider>
)

const fileSelected = () => {
  const input = screen.getByLabelText("Archive") as HTMLInputElement
  Object.defineProperty(input, "files", { value: [new File([new Uint8Array(8)], "w.tar.gz")] })
  fireEvent.change(input)
}

// Cancel upload aborts the transfer in flight, keeps the dialog open without an error, and
// resets the session so a fresh upload starts from the beginning.
test("cancel upload resets the dialog in place", async () => {
  const instances = FakeXHR.instances = []
  vi.stubGlobal("XMLHttpRequest", FakeXHR as unknown as typeof XMLHttpRequest)
  const uploads = vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/uploads") && init?.method === "POST") {
      return Response.json({ id: `up-${uploads.mock.calls.length}`, url: "http://lake/upload", headers: {}, expires_at: "2026-12-07T00:00:00Z" }, { status: 201 })
    }
    return Response.json({})
  })
  vi.stubGlobal("fetch", uploads)

  render(dialog())
  fileSelected()
  fireEvent.click(screen.getByRole("button", { name: "Upload and import" }))
  await screen.findByRole("button", { name: "Cancel upload" })
  expect(FakeXHR.instances).toHaveLength(1)

  fireEvent.click(screen.getByRole("button", { name: "Cancel upload" }))
  // The reset runs in the abort callback, one tick after the click.
  await waitFor(() => expect(screen.getByLabelText("Archive")).toBeEnabled())
  expect(screen.queryByRole("button", { name: "Cancel upload" })).toBeNull()
  expect(screen.queryByRole("alert")).toBeNull()

  // A fresh upload starts from the beginning.
  fireEvent.click(screen.getByRole("button", { name: "Upload and import" }))
  await waitFor(() => expect(FakeXHR.instances).toHaveLength(2))
  expect(uploads.mock.calls.filter(([path]) => String(path).endsWith("/uploads"))).toHaveLength(2)
})
