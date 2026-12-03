import { useQuery as useCachedQuery, type UseQueryOptions } from "@tanstack/react-query"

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
  return request(path, {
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

export function useQuery<T>(path: string, read: (path: string, signal: AbortSignal) => Promise<T> = get<T>,
  options?: Pick<UseQueryOptions<T>, "refetchInterval">) {
  const query = useCachedQuery({ queryKey: ["api", path], queryFn: ({ signal }) => read(path, signal), ...options })
  const status = query.error instanceof ApiError ? query.error.status : undefined
  return {
    data: status === undefined || status >= 500 ? query.data : undefined,
    loading: query.isPending || query.isFetching,
    error: query.error ? messageOf(query.error) : undefined,
    status,
    refetch: query.refetch,
  }
}
