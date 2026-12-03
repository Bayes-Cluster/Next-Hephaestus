import type { QueryClient } from "@tanstack/react-query"
import { ApiError, get, resource } from "./api"
import type { DevPodInfo } from "./types"

export const devPodsPath = "/api/v1/devpods"
const listKey = ["api", devPodsPath]
const changesKey = ["devpod-inventory-changes"]
const intervalMs = 500
const reconcileForMs = 10_000

type DevPodRow = Pick<DevPodInfo, "name" | "status" | "uid">
type InventoryChange = { name: string; row: DevPodRow | null; expiresAt: number }

function applyChange(rows: DevPodRow[], { name, row }: InventoryChange) {
  const remaining = rows.filter((item) => item.name !== name)
  return row ? [...remaining, row].sort((a, b) => a.name.localeCompare(b.name)) : remaining
}

export function devPodInventoryInterval(client: QueryClient) {
  return client.getQueryData<InventoryChange[]>(changesKey)?.some(({ expiresAt }) => Date.now() < expiresAt + intervalMs)
    ? intervalMs : false
}

async function readLiveDevPod(name: string, signal: AbortSignal) {
  try {
    return await get<DevPodRow>(resource("devpods", name), signal)
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return null
    throw error
  }
}

export async function readDevPodInventory(client: QueryClient, signal: AbortSignal) {
  const rows = await get<DevPodRow[] | null>(devPodsPath, signal) ?? []
  signal.throwIfAborted()
  const changes = client.getQueryData<InventoryChange[]>(changesKey)
  if (!changes?.length) return rows

  // A disagreeing list may be stale. Check the live Deployment before retaining a row or a deletion.
  const now = Date.now()
  const pending = (await Promise.all(changes.map(async (change) => {
    const listed = rows.find(({ name }) => name === change.name)
    if (listed?.uid === change.row?.uid || now >= change.expiresAt) return null
    const live = await readLiveDevPod(change.name, signal)
    return listed?.uid === live?.uid ? null : { ...change, row: live }
  }))).filter((change) => change !== null)
  signal.throwIfAborted()
  client.setQueryData(changesKey, pending)
  return pending.reduce(applyChange, rows)
}

export async function updateDevPodInventory(client: QueryClient, pod: DevPodRow, deleted: boolean) {
  await client.cancelQueries({ queryKey: listKey, exact: true })
  const change = { name: pod.name, row: deleted ? null : pod, expiresAt: Date.now() + reconcileForMs }
  client.setQueryData<InventoryChange[]>(changesKey, (changes = []) => [
    ...changes.filter((entry) => entry.name !== change.name), change,
  ])
  client.setQueryData<DevPodRow[] | null>(listKey, (rows) => applyChange(rows ?? [], change))
  void client.invalidateQueries({ queryKey: listKey, exact: true })
}
