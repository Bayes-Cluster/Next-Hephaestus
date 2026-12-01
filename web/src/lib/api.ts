import { useEffect, useState } from "react"

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message)
  }
}

export async function request(path: string, init?: RequestInit) {
  const response = await fetch(path, { ...init, credentials: "include" })
  if (response.ok) return response
  const body = await response.json().catch(() => null)
  const message = body?.error?.message ?? body?.message
  throw new ApiError(response.status, typeof message === "string" ? message : `Request failed (${response.status}).`)
}

export async function get<T>(path: string, signal?: AbortSignal): Promise<T> {
  return (await request(path, { signal })).json()
}

export async function mutate(path: string, method: "POST" | "PUT" | "PATCH" | "DELETE", data?: object) {
  await request(path, {
    method,
    ...(data && { headers: { "Content-Type": "application/json" }, body: JSON.stringify(data) }),
  })
}

export function resource(collection: string, name: string) {
  return `/api/v1/${collection}/${encodeURIComponent(name)}`
}

export function messageOf(error: unknown) {
  return error instanceof Error ? error.message : "Request failed."
}

export function useQuery<T>(path: string, revision = 0) {
  const [result, setResult] = useState<{ path: string; data?: T; error?: string; status?: number }>()
  const [settled, setSettled] = useState<number>()
  useEffect(() => {
    const controller = new AbortController()
    get<T>(path, controller.signal).then(
      (data) => {
        if (controller.signal.aborted) return
        setResult({ path, data })
        setSettled(revision)
      },
      (error: unknown) => {
        if (controller.signal.aborted) return
        const status = error instanceof ApiError ? error.status : undefined
        setResult((previous) => ({
          path,
          data: previous?.path === path && (status === undefined || status >= 500) ? previous.data : undefined,
          error: messageOf(error),
          status,
        }))
        setSettled(revision)
      },
    )
    return () => controller.abort()
  }, [path, revision])
  const current = result?.path === path ? result : undefined
  return { ...current, loading: !current || settled !== revision }
}
