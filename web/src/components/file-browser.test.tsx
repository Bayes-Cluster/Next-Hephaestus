import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { FileBrowser } from "./file-browser"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function browser({ endpoint, files }: { endpoint: string; files: { name: string; directory: boolean; size: number }[] }) {
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    if (path.includes("preview=true")) {
      return new Response(JSON.stringify({ message: "preview requires UTF-8 text up to 32 KiB" }), { status: 400 })
    }
    expect(path.startsWith(endpoint)).toBeTruthy()
    return Response.json({ entries: files, text: "" })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    <FileBrowser endpoint={endpoint} group="lab" label="Browse" title="run files" />
  </QueryClientProvider>)
  fireEvent.click(screen.getByRole("button", { name: "Browse" }))
}

test("a selected file offers a download naming its path", async () => {
  browser({ endpoint: "/api/v1/job-history/demo/files", files: [{ name: "weights.bin", directory: false, size: 8 * 1024 * 1024 }] })
  fireEvent.click(await screen.findByRole("button", { name: "weights.bin" }))
  const link = await screen.findByRole("link", { name: "Download" })
  expect(link).toHaveAttribute("download")
  const href = link.getAttribute("href") ?? ""
  expect(href).toContain("/api/v1/job-history/demo/files?")
  expect(href).toContain("path=weights.bin")
  expect(href).toContain("download=true")
  expect(href).toContain("group=lab")
})

test("a file over the preview limit keeps its download and the 32 KiB refusal", async () => {
  browser({ endpoint: "/api/v1/job-history/demo/files", files: [{ name: "big.txt", directory: false, size: 40 * 1024 }] })
  fireEvent.click(await screen.findByRole("button", { name: "big.txt" }))
  expect(await screen.findByText(/preview limit/)).toBeInTheDocument()
  expect(screen.getByRole("link", { name: "Download" })).toBeVisible()
  // The preview query never ran: the listing call was the only fetch.
  expect(fetch).toHaveBeenCalledTimes(1)
})

test("a binary file that refuses preview still downloads", async () => {
  browser({ endpoint: "/api/v1/artifact-versions/v1/files", files: [{ name: "model.bin", directory: false, size: 1024 }] })
  fireEvent.click(await screen.findByRole("button", { name: "model.bin" }))
  await screen.findByText(/preview requires UTF-8/)
  expect(screen.getByRole("link", { name: "Download" })).toBeVisible()
  expect(screen.getByRole("button", { name: "Copy" })).toBeDisabled()
})
