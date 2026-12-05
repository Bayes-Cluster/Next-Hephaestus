import { useQueryClient } from "@tanstack/react-query"
import { useEffect, useState } from "react"
import { useLocation, useSearchParams } from "react-router"
import { get, mutate, useQuery } from "./api"
import type { GroupMembership } from "./types"

export const groupsPath = "/api/v1/groups"
const selectionKey = "heph-group"

// Group IDs minted by the tenant-billing upgrade carry the internal legacy- prefix. The
// interface hides them; they live on in request parameters, React keys and table search.
export function isLegacyGroupId(id: string) {
  return id.startsWith("legacy-")
}

// The label of a group ID spells a renamed legacy group by its display name, so the internal
// prefix stays out of the interface, and every other group — or one the viewer does not know —
// by its bare ID. The names come from the viewer's memberships.
export function groupLabel(memberships: GroupMembership[], id: string) {
  if (!isLegacyGroupId(id)) return id
  return memberships.find((membership) => membership.id === id)?.display_name ?? id
}

export interface GroupScope {
  /** The group the dashboard acts under: the one chosen in the switcher, else the default group. */
  group?: string
  memberships: GroupMembership[]
  /** True until the memberships have been read. */
  pending: boolean
  error?: string
  select: (id: string) => void
  /** Selects the default group on the server. It applies here as well. */
  setDefault: (id: string) => Promise<void>
  /** The display name of a group among the memberships, else its ID. */
  name: (id: string) => string
}

export function clearGroupSelection() {
  localStorage.removeItem(selectionKey)
}

export function useGroupScope(enabled: boolean): GroupScope {
  const client = useQueryClient()
  const memberships = useQuery<GroupMembership[]>(groupsPath, get, { enabled })
  const [selected, setSelected] = useState(() => localStorage.getItem(selectionKey) ?? "")
  const groups = memberships.data ?? []
  const group = groups.some((membership) => membership.id === selected) ? selected : groups.find((membership) => membership.default)?.id
  return {
    group, memberships: groups, pending: enabled && memberships.loading, error: memberships.error,
    select(id) {
      localStorage.setItem(selectionKey, id)
      setSelected(id)
    },
    async setDefault(id) {
      await mutate(`${groupsPath}/${encodeURIComponent(id)}/default`, "PUT")
      client.setQueryData<GroupMembership[]>(["api", groupsPath],
        (current) => current?.map((membership) => ({ ...membership, default: membership.id === id })))
      clearGroupSelection()
      setSelected("")
      await client.invalidateQueries({ queryKey: ["api", groupsPath] })
    },
    name(id) {
      return groups.find((membership) => membership.id === id)?.display_name ?? id
    },
  }
}

// A workload link names the group its workload belongs to. A viewer who belongs to that group
// opens the dashboard under it, and choosing another group rewrites the link. A group the viewer
// is outside is ignored, so the server's own permission checks stay in force.
export function useLinkedGroup(selection: GroupScope): GroupScope {
  const { pathname } = useLocation()
  const [params, setParams] = useSearchParams()
  const workload = pathname.startsWith("/workloads")
  const linked = workload ? params.get("group") : null
  const shared = linked && selection.memberships.some((membership) => membership.id === linked) ? linked : undefined
  // The link's group becomes the selection, so it outlives the link like a choice in the switcher.
  useEffect(() => {
    if (shared && shared !== selection.group) selection.select(shared)
  }, [shared, selection])
  if (!workload) return selection
  return {
    ...selection,
    group: shared ?? selection.group,
    select(id) {
      // Choosing the group the page already acts under changes nothing.
      if (id === (shared ?? selection.group)) return
      // The link now names the new group and the effect above stores the choice. The workload page
      // drops what belonged to the previous group when it reads this state.
      const next = new URLSearchParams(params)
      next.set("group", id)
      next.delete("binding")
      setParams(next, { replace: true, state: { groupSwitched: true } })
    },
  }
}
