import { afterEach, expect, test, vi } from "vitest"
import { metricCurve, readMetricPoints } from "./job-metrics"

afterEach(() => vi.unstubAllGlobals())

test("orders by step and omits non-positive values on a log axis", () => {
  const points = [{ step: 9, value: 4 }, { step: 1, value: 2 }, { step: 5, value: 0 }]
  expect(metricCurve(points, true, true)).toEqual([
    { step: 1, value: 2 }, { step: 5, value: null }, { step: 9, value: 4 },
  ])
  const linear = metricCurve(points, true, false).map(({ value }) => value)
  expect(linear[1]).toBeCloseTo(1.4)
  expect(linear[2]).toBeCloseTo(2.18)
})

test("reads every metrics page under the requested group and UID", async () => {
  const first = { tag: "loss", step: 7, value: 0.5 }
  const second = { tag: "loss", step: 8, value: 0 }
  const fetch = vi.fn()
    .mockResolvedValueOnce(Response.json({ points: [first], next: "more", collection: "pending" }))
    .mockResolvedValueOnce(Response.json({ points: [second], collection: "complete" }))
    .mockResolvedValueOnce(Response.json({ points: null }))
  vi.stubGlobal("fetch", fetch)
  const signal = new AbortController().signal
  expect(await readMetricPoints("history-uid", "lab", signal)).toEqual({ points: [first, second], collection: "complete" })
  // A page without a status is a contract violation, not a completed collection.
  await expect(readMetricPoints("replacement-uid", "lab", signal)).rejects.toThrow()
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([
    "/api/v1/job-history/history-uid/metrics?group=lab",
    "/api/v1/job-history/history-uid/metrics?after=more&group=lab",
    "/api/v1/job-history/replacement-uid/metrics?group=lab",
  ])
})
