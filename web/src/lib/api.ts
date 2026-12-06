import { useQuery as useCachedQuery, type QueryClient, type UseQueryOptions } from "@tanstack/react-query"

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message)
  }
}

// Unauthorized responses drive the session transition: nearly every mutation is a bare mutate()
// inside a form submit, where a QueryCache hook would never fire, so request() itself reports
// them. /api/v1/me and the auth endpoints are the session's own machinery.
const unauthorizedListeners = new Set<() => void>()

export function onUnauthorized(fn: () => void) {
  unauthorizedListeners.add(fn)
  return () => {
    unauthorizedListeners.delete(fn)
  }
}

function sessionless(path: string) {
  return path === "/api/v1/me" || path.startsWith("/auth/")
}

export async function request(path: string, init?: RequestInit) {
  const response = await fetch(path, { ...init, credentials: "include" })
  if (response.ok) return response
  const body = await response.json().catch(() => null)
  const message = body?.error?.message ?? body?.message
  if (response.status === 401 && !sessionless(path)) for (const fn of unauthorizedListeners) fn()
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

// withGroup scopes a request to a group. Without a group the server reads the caller's default group.
export function withGroup(path: string, group?: string) {
  return group ? `${path}${path.includes("?") ? "&" : "?"}group=${encodeURIComponent(group)}` : path
}

export function messageOf(error: unknown) {
  return error instanceof Error ? error.message : "Request failed."
}

type QueryOptions<T> = Pick<UseQueryOptions<T>, "refetchInterval" | "enabled">

export function useQuery<T>(path: string, read: (path: string, signal: AbortSignal) => Promise<T> = get<T>, options?: QueryOptions<T>) {
  const query = useCachedQuery({ queryKey: ["api", path], queryFn: ({ signal }) => read(path, signal), ...options })
  const status = query.error instanceof ApiError ? query.error.status : undefined
  return {
    data: status === undefined || status >= 500 ? query.data : undefined,
    // `loading` is the first load only. A background refresh keeps the previous data on screen;
    // `refreshing` reports it for the few places that announce one.
    loading: query.isPending,
    refreshing: query.isFetching,
    error: query.error ? messageOf(query.error) : undefined,
    status,
    refetch: query.refetch,
  }
}

// useGroupQuery reads a resource that belongs to a group. It waits until a group is selected.
export function useGroupQuery<T>(path: string, group: string | undefined, read: (path: string, signal: AbortSignal) => Promise<T> = get<T>, options?: QueryOptions<T>) {
  const query = useQuery<T>(withGroup(path, group), read, { ...options, enabled: Boolean(group) && options?.enabled !== false })
  return group ? query : { ...query, loading: false }
}

// Workload actions change the counts and reservations the overview reads. The event stream does
// not announce every manual action, so the action sites mark the summaries stale themselves.
export function invalidateWorkloadCounts(client: QueryClient) {
  void client.invalidateQueries({ predicate: ({ queryKey: [scope, url] }) =>
    scope === "api" && typeof url === "string" && ["/api/v1/quota", "/api/v1/usage"].includes(url.split("?", 1)[0]) })
}
