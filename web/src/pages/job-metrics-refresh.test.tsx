import "@testing-library/jest-dom/vitest"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { JobMetrics, jobMetricsPendingPoll } from "./job-metrics"

Element.prototype.scrollIntoView ??= () => {}

vi.mock("recharts", async (load) => ({
  ...await load<typeof import("recharts")>(),
  ResponsiveContainer: () => null,
}))

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

test("refreshes empty and populated live metrics and stops once collection is complete", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const first = { tag: "loss", step: 1, value: 2 }
  const second = { tag: "loss", step: 2, value: 1 }
  const last = { tag: "loss", step: 3, value: 0.5 }
  const metrics = vi.fn()
    .mockResolvedValueOnce(Response.json({ points: [], collection: "complete" }))
    .mockResolvedValueOnce(Response.json({ points: [first], collection: "complete" }))
    .mockResolvedValueOnce(Response.json({ points: [first, second], collection: "complete" }))
    .mockResolvedValueOnce(Response.json({ points: [first, second, last], collection: "complete" }))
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
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [first, second], collection: "complete" })
  rerender(view(false))
  await advance(90_000)
  expect(metrics).toHaveBeenCalledTimes(4)
  expect(metrics).toHaveBeenLastCalledWith("/api/v1/job-history/run/metrics?group=lab")
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [first, second, last], collection: "complete" })
  expect(screen.getByRole("combobox", { name: "Tag" })).toHaveTextContent("loss")
  cleanup()
  client.clear()
  metrics.mockResolvedValueOnce(Response.json({ points: [last], collection: "complete" }))
  render(view(false))
  await advance(90_000)
  expect(metrics).toHaveBeenCalledTimes(5)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [last], collection: "complete" })
})

test("keeps polling a terminal job until collection completes", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const first = { tag: "loss", step: 1, value: 2 }
  const second = { tag: "loss", step: 2, value: 1 }
  const metrics = vi.fn()
    .mockResolvedValueOnce(Response.json({ points: [], collection: "pending" }))
    .mockResolvedValueOnce(Response.json({ points: [first], collection: "pending" }))
    .mockResolvedValueOnce(Response.json({ points: [first, second], collection: "complete" }))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  render(<QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={false} />
  </QueryClientProvider>)
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [], collection: "pending" })
  await advance(jobMetricsPendingPoll)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [first], collection: "pending" })
  await advance(jobMetricsPendingPoll)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [first, second], collection: "complete" })
  await advance(60_000)
  expect(metrics).toHaveBeenCalledTimes(3)
})

test("keeps polling while collection is pending, however long it takes", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  let calls = 0
  const metrics = vi.fn().mockImplementation(() => {
    calls++
    return Promise.resolve(Response.json({ points: [], collection: calls <= 45 ? "pending" : "complete" }))
  })
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  render(<QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={false} />
  </QueryClientProvider>)
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  expect(metrics).toHaveBeenCalledTimes(1)
  await advance(45 * jobMetricsPendingPoll)
  // The 46th response is the first complete one; polling stops there.
  expect(metrics).toHaveBeenCalledTimes(46)
  expect(client.getQueryData(["job-scalar-metrics", "lab", "run"])).toEqual({ points: [], collection: "complete" })
  await advance(120_000)
  expect(metrics).toHaveBeenCalledTimes(46)
})

test("retries a failed terminal collection at most five times", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  // A fresh Response per fetch: a reused body cannot be read twice.
  const metrics = vi.fn().mockImplementation(() =>
    Promise.resolve(Response.json({ points: [], collection: "failed" })))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  render(<QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={false} />
  </QueryClientProvider>)
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  expect(metrics).toHaveBeenCalledTimes(1)
  // The retries back off 3s, 6s, 12s, 24s and 48s, then stop.
  await advance(jobMetricsPendingPoll)
  expect(metrics).toHaveBeenCalledTimes(2)
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(6)
  await advance(600_000)
  expect(metrics).toHaveBeenCalledTimes(6)
})

test("failed live reads do not spend the terminal retries", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const metrics = vi.fn().mockImplementation(() =>
    Promise.resolve(Response.json({ points: [], collection: "failed" })))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  const view = (live: boolean) => <QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={live} />
  </QueryClientProvider>
  const { rerender } = render(view(true))
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  rerender(view(false))
  await advance(10)
  // One live read, one terminal read and a full budget of five retries.
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(7)
})

test("a new collection session starts with a fresh retry budget", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const metrics = vi.fn().mockImplementation(() =>
    Promise.resolve(Response.json({ points: [], collection: "failed" })))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  const view = (group: string) => <QueryClientProvider client={client}>
    <JobMetrics job={job} group={group} live={false} />
  </QueryClientProvider>
  const { rerender } = render(view("lab"))
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(6)
  rerender(view("other"))
  await advance(10)
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(12)
})

test("comparison jobs are never polled", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const metrics = vi.fn().mockImplementation((url: string) =>
    Promise.resolve(Response.json(url.includes("compare")
      ? { points: [{ tag: "loss", step: 1, value: 1 }], collection: "complete" }
      : { points: [], collection: "pending" })))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([
      { uid: "compare", name: "eval", kind: "job" },
    ])))
  const client = new QueryClient()
  render(<QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={false} />
  </QueryClientProvider>)
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  fireEvent.keyDown(screen.getByRole("combobox", { name: "Compare jobs" }), { key: "Enter" })
  fireEvent.click(screen.getByRole("option", { name: "eval (compare)" }))
  await advance(30_000)
  expect(metrics.mock.calls.filter(([url]) => String(url).includes("compare")).length).toBe(1)
  expect(metrics.mock.calls.filter(([url]) => String(url).includes("/run/")).length).toBeGreaterThan(1)
})

test("a page without a collection status is an error, not endless polling", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const metrics = vi.fn().mockResolvedValue(Response.json({ points: [] }))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  render(<QueryClientProvider client={client}>
    <JobMetrics job={job} group="lab" live={false} />
  </QueryClientProvider>)
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  expect(client.getQueryState(["job-scalar-metrics", "lab", "run"])?.status).toBe("error")
  expect(metrics).toHaveBeenCalledTimes(1)
  await advance(120_000)
  expect(metrics).toHaveBeenCalledTimes(1)
})

test("switching away and back starts a fresh retry budget", async () => {
  vi.useFakeTimers()
  const job = { uid: "run", name: "train", kind: "job" }
  const metrics = vi.fn().mockImplementation(() =>
    Promise.resolve(Response.json({ points: [], collection: "failed" })))
  vi.stubGlobal("fetch", (url: string) =>
    url.includes("/metrics") ? metrics(url) : Promise.resolve(Response.json([])))
  const client = new QueryClient()
  const view = (group: string) => <QueryClientProvider client={client}>
    <JobMetrics job={job} group={group} live={false} />
  </QueryClientProvider>
  const { rerender } = render(view("lab"))
  const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await advance(10)
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(6)
  rerender(view("other"))
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(12)
  rerender(view("lab"))
  await advance(10)
  await advance(200_000)
  expect(metrics).toHaveBeenCalledTimes(18)
})

test("the toolbar compares jobs, switches tag, toggles the axes and removes a run", async () => {
  const job = { uid: "run", name: "train", kind: "job" }
  const loss = Array.from({ length: 6 }, (_, index) => ({ tag: "loss", step: index + 1, value: 2 - index * 0.25 }))
  const acc = Array.from({ length: 6 }, (_, index) => ({ tag: "acc", step: index + 1, value: 0.4 + index * 0.1 }))
  vi.stubGlobal("fetch", (url: string) => url.includes("/metrics") ? Promise.resolve(Response.json({
    points: url.includes("run-2") ? [...acc, ...loss] : loss,
    collection: "complete",
  })) : Promise.resolve(Response.json([
    { uid: "run-2", name: "eval", kind: "job" },
    { uid: "run-3", name: "sweep", kind: "jobset" },
  ])))
  render(<QueryClientProvider client={new QueryClient()}><JobMetrics job={job} group="lab" live={false} /></QueryClientProvider>)

  // Comparing adds the run and returns the trigger to its placeholder. The trigger stays
  // disabled until the history of candidates has loaded.
  const compare = screen.getByRole("combobox", { name: "Compare jobs" })
  await waitFor(() => expect(compare).toBeEnabled())
  fireEvent.keyDown(compare, { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "eval (run-2)" }))
  await waitFor(() => expect(compare).toHaveTextContent("Select job"))
  expect(await screen.findByText("eval (run-2)")).toBeVisible()
  expect(screen.getByRole("button", { name: "Remove eval (run-2)" })).toBeVisible()

  // Both tags are offered once the compared run has loaded; picking one re-labels the select.
  const tag = screen.getByRole("combobox", { name: "Tag" })
  await waitFor(() => expect(tag).toHaveTextContent("acc"))
  fireEvent.keyDown(tag, { key: "Enter" })
  fireEvent.click(await screen.findByRole("option", { name: "loss" }))
  expect(tag).toHaveTextContent("loss")

  // The toggles flip their checked state.
  fireEvent.click(screen.getByRole("checkbox", { name: "Smoothing" }))
  expect(screen.getByRole("checkbox", { name: "Smoothing" })).toHaveAttribute("data-state", "checked")
  fireEvent.click(screen.getByRole("checkbox", { name: "Log Y axis" }))
  expect(screen.getByRole("checkbox", { name: "Log Y axis" })).toHaveAttribute("data-state", "checked")

  // Removing the compared run drops it from the list.
  fireEvent.click(screen.getByRole("button", { name: "Remove eval (run-2)" }))
  await waitFor(() => expect(screen.queryByText("eval (run-2)")).toBeNull())
  expect(screen.queryByRole("button", { name: "Remove eval (run-2)" })).toBeNull()
})
