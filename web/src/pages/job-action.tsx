import { useEffect, useRef, useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Ellipsis, Square, Trash2 } from "lucide-react"
import { ConfirmDialog } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { invalidateWorkloadCounts, mutate } from "@/lib/api"
import { isJobTerminal } from "@/lib/status"
import type { JobInfo } from "@/lib/types"

export const jobsWithHistoryPath = "/api/v1/jobs?history=true"

export type JobRemoval = {
  acknowledge: (uid: string) => void
  close: (message: string) => void
}

type Action = "Cancel job" | "Delete job"

export function JobAction({ path, job, disabled, onJobRemoved }: {
  path: string; job: JobInfo; disabled: boolean; onJobRemoved: JobRemoval
}) {
  const client = useQueryClient()
  const trigger = useRef<HTMLButtonElement>(null)
  // False once the drawer that shows this action has closed.
  const shown = useRef(true)
  const [action, setAction] = useState<Action>()
  useEffect(() => { shown.current = true; return () => { shown.current = false } }, [])
  const terminal = isJobTerminal(job.status)
  const label = terminal ? "Delete job" : "Cancel job"
  const unavailable = disabled || !job.uid
  const removal = useMutation({
    mutationFn: (action: Action) => mutate(`${path}?${new URLSearchParams({ uid: job.uid })}`, "DELETE"),
    // The outcome is reported here, not by a callback given to mutateAsync: a browser removes this action from
    // the page before those run once the removal of its queries below takes effect.
    onSuccess: async (_, action) => {
      const instance = {
        predicate: ({ queryKey: [scope, url] }: { queryKey: readonly unknown[] }) =>
          scope === "api" && typeof url === "string" &&
          [path, `${path}/metrics`, `${path}/logs`].includes(url.split("?", 1)[0]),
      }
      await client.cancelQueries(instance)
      onJobRemoved.acknowledge(job.uid)
      const list = { queryKey: ["api", "/api/v1/jobs"], exact: true }
      void client.invalidateQueries(list)
      void client.invalidateQueries({ predicate: ({ queryKey: [scope, url] }) =>
        scope === "api" && typeof url === "string" && url.startsWith(jobsWithHistoryPath) })
      invalidateWorkloadCounts(client)
      if (shown.current) onJobRemoved.close(action === "Cancel job" ? "Job cancelled." : "Job deleted.")
      client.removeQueries(instance)
    },
  })

  return <>
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} size="icon-sm" variant="outline" aria-label="Job actions" disabled={unavailable}><Ellipsis /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem variant="destructive" disabled={unavailable} onSelect={() => setAction(label)}>
          {terminal ? <Trash2 /> : <Square />}{label}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
    {action && <ConfirmDialog
      title={`${action}?`}
      description={action === "Cancel job" ? `This also deletes ${job.name}.` : `Delete ${job.name} and its Pods?`}
      submit={action}
      submitDisabled={unavailable}
      onClose={() => setAction(undefined)}
      onCloseAutoFocus={(event) => { event.preventDefault(); trigger.current?.focus() }}
      onConfirm={async () => { await removal.mutateAsync(action) }}
    />}
  </>
}
