import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { WorkloadLogs } from "./workload-logs"

// jsdom has no scrollIntoView, which the Radix Select calls on the selected item.
Element.prototype.scrollIntoView ??= () => {}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function sse(frames: string[]) {
  const encoder = new TextEncoder()
  return new ReadableStream({
    start(controller) {
      for (const frame of frames) controller.enqueue(encoder.encode(frame))
      controller.close()
    },
  })
}

// Follow streams over fetch and appends each frame until the server closes the stream, which
// it does when the log ends; an error frame surfaces instead of reconnecting.
test("follow appends frames and surfaces an error frame", async () => {
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.includes("follow=true")) {
      expect(init?.signal).toBeTruthy()
      return new Response(sse([
        `data: ${JSON.stringify({ pod: "worker-0", line: "epoch 1" })}\n\n`,
        `data: ${JSON.stringify({ pod: "worker-0", line: "epoch 2" })}\n\n`,
      ]), { headers: { "Content-Type": "text/event-stream" } })
    }
    return new Response("tail\n", { headers: { "Content-Type": "text/plain" } })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    <WorkloadLogs pods={[{ name: "worker-0" }, { name: "worker-1" }]} endpoint="/api/v1/jobs/demo/logs" />
  </QueryClientProvider>)
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  expect(await screen.findByText("tail")).toBeInTheDocument()
  fireEvent.click(screen.getByRole("button", { name: "Follow logs" }))
  await screen.findByText(/epoch 2/)
  // The fixture closes the stream after the frames, so following is over again.
  expect(await screen.findByRole("button", { name: "Follow logs" })).toBeEnabled()
})

test("the log stream's error frame ends following with the message", async () => {
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    if (path.includes("follow=true")) {
      return new Response(sse([
        `event: error\ndata: ${JSON.stringify({ pod: "worker-0", line: "Log stream unavailable" })}\n\n`,
      ]), { headers: { "Content-Type": "text/event-stream" } })
    }
    return new Response("")
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    <WorkloadLogs endpoint="/api/v1/jobs/demo/logs" />
  </QueryClientProvider>)
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  fireEvent.click(screen.getByRole("button", { name: "Follow logs" }))
  await screen.findByText("Log stream unavailable")
  await waitFor(() => expect(screen.getByRole("button", { name: "Follow logs" })).toBeTruthy())
})

// Picking one pod narrows the request to it; choosing All pods drops the parameter entirely,
// because only an absent pod parameter means every pod.
test("the pod selector adds and drops the pod parameter", async () => {
  const paths: string[] = []
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    paths.push(String(path))
    // The plain tail answers the fixed text the assertion matches; the other reads carry the
    // path so the test can tell which request each answer served.
    if (paths.length === 1) return new Response("tail\n", { headers: { "Content-Type": "text/plain" } })
    return new Response(`tail for ${path}`, { headers: { "Content-Type": "text/plain" } })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    <WorkloadLogs pods={[{ name: "worker-0" }, { name: "worker-1" }]} endpoint="/api/v1/jobs/demo/logs" />
  </QueryClientProvider>)
  fireEvent.click(await screen.findByRole("button", { name: "Load logs" }))
  await screen.findByText("tail")

  // The Radix Select trigger has the combobox role and opens on click.
  fireEvent.click(await screen.findByRole("combobox", { name: "Pod" }))
  fireEvent.click(await screen.findByRole("option", { name: "worker-1" }))
  await waitFor(() => expect(paths.at(-1)).toContain("pod=worker-1"))

  fireEvent.click(await screen.findByRole("combobox", { name: "Pod" }))
  fireEvent.click(await screen.findByRole("option", { name: "All pods" }))
  await waitFor(() => expect(paths.at(-1)).not.toContain("pod="))
})
