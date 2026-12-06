import { afterEach, expect, test, vi } from "vitest"
import { onUnauthorized, request } from "./api"

afterEach(() => vi.unstubAllGlobals())

// A 401 anywhere outside the session machinery reports an unauthorized event, which is what
// drives the dashboard back to the sign-in page; the session's own endpoints do not.
test("request reports 401s from workload endpoints", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: { code: "UNAUTHENTICATED", message: "gone" } }), { status: 401 })))
  let hits = 0
  const off = onUnauthorized(() => hits++)
  await expect(request("/api/v1/jobs/demo")).rejects.toThrow("gone")
  await expect(request("/api/v1/me")).rejects.toThrow("gone")
  await expect(request("/auth/logout", { method: "POST" })).rejects.toThrow()
  expect(hits).toBe(1)
  off()
  await expect(request("/api/v1/jobs/demo")).rejects.toThrow()
  expect(hits).toBe(1)
})
