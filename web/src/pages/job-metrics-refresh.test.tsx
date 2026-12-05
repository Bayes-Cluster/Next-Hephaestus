import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, render, screen } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { JobMetrics } from "./job-metrics"

vi.mock("recharts", async (load) => ({
  ...await load<typeof import("recharts")>(),
  ResponsiveContainer: () => null,
}))

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

test("refreshes empty and populated live metrics and stops at terminal state", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const first = { tag: "loss", step: 1, value: 2 }
  const second = { tag: "loss", step: 2, value: 1 }
  const last = { tag: "loss", step: 3, value: 0.5 }
  const metrics = vi.fn()
    .mockResolvedValueOnce(Response.json({ points: [] }))
    .mockResolvedValueOnce(Response.json({ points: [first] }))
    .mockResolvedValueOnce(Response.json({ points: [first, second] }))
    .mockResolvedValueOnce(Response.json({ points: [first, second, last] }))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  const view = (live: boolean) => <QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={live} />
  </QueryClientProvider>
  const { rerender } = render(view(true))
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  expect(screen.getByText("No metric samples")).toBeTruthy()
  await advance(29_980)
  expect(metrics).toHaveBeenCalledTimes(1)
  await advance(30)
  expect(screen.getByRole("combobox", { name: "Tag" })).toHaveTextContent("loss")
  await advance(30_000)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual([first, second])
  rerender(view(false))
  await advance(90_000)
  expect(metrics).toHaveBeenCalledTimes(4)
  expect(metrics).toHaveBeenLastCalledWith("/api/v1/job-history/run/metrics?group=lab")
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual([first, second, last])
  expect(screen.getByRole("combobox", { name: "Tag" })).toHaveTextContent("loss")
  cleanup()
  client.clear()
  metrics.mockResolvedValueOnce(Response.json({ points: [last] }))
  render(view(false))
  await advance(90_000)
  expect(metrics).toHaveBeenCalledTimes(5)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual([last])
})
