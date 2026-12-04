import { useQuery } from "./api"
import type { AdminOptions } from "./types"

// useAdminOptions reads the values the server lets an administrator pick from.
export function useAdminOptions() {
  return useQuery<AdminOptions>("/api/v1/admin/options")
}

// candidateOptions lists what the server offers for a field, keeping a saved value that is not
// among them selectable so that the form shows what is saved. Once the server has answered, such
// a value is marked; before that nothing is known to be missing.
export function candidateOptions(offered: string[] | undefined, saved: string, mark: string) {
  const options = (offered ?? []).map((value) => ({ value, label: value }))
  if (saved && !options.some((option) => option.value === saved)) {
    options.push({ value: saved, label: offered ? `${saved} (${mark})` : saved })
  }
  return options
}
