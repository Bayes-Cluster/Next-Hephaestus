import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { get, mutate, useQuery } from "./api"
import type { GroupMembership } from "./types"

export const groupsPath = "/api/v1/groups"
const selectionKey = "heph-group"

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
