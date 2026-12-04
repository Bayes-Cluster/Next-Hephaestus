import { useRef, useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Square, Trash2 } from "lucide-react"
import { FormDialog } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { mutate } from "@/lib/api"
import type { JobInfo } from "@/lib/types"

export const jobsWithHistoryPath = "/api/v1/jobs?history=true"

export type JobRemoval = {
  acknowledge: (uid: string) => void
  close: (message: string) => void
}

export function JobAction({ path, job, disabled, onJobRemoved }: {
  path: string; job: JobInfo; disabled: boolean; onJobRemoved: JobRemoval
}) {
  const client = useQueryClient()
  const trigger = useRef<HTMLButtonElement>(null)
  const [action, setAction] = useState<"Cancel job" | "Delete job">()
  const terminal = job.status === "Failed" || job.status === "Succeeded"
  const label = terminal ? "Delete job" : "Cancel job"
  const unavailable = disabled || !job.uid
  const removal = useMutation({
    mutationFn: () => mutate(`${path}?${new URLSearchParams({ uid: job.uid })}`, "DELETE"),
    onSuccess: async () => {
      const instance = {
        predicate: ({ queryKey: [scope, url] }: { queryKey: readonly unknown[] }) =>
          scope === "api" && typeof url === "string" &&
          [path, `${path}/metrics`, `${path}/logs`].includes(url.split("?", 1)[0]),
      }
      await client.cancelQueries(instance)
      client.removeQueries(instance)
      onJobRemoved.acknowledge(job.uid)
      const list = { queryKey: ["api", "/api/v1/jobs"], exact: true }
      void client.invalidateQueries(list)
      void client.invalidateQueries({ predicate: ({ queryKey: [scope, url] }) =>
        scope === "api" && typeof url === "string" && url.startsWith(jobsWithHistoryPath) })
    },
  })

  return <>
    <Button ref={trigger} size="sm" variant="outline" disabled={unavailable} onClick={() => setAction(label)}>
      {terminal ? <Trash2 /> : <Square />}{label}
    </Button>
    {action && <FormDialog
      title={`${action}?`}
      description={action === "Cancel job" ? `This also deletes ${job.name}.` : `Delete ${job.name} and its Pods?`}
      submit={action}
      submitDisabled={unavailable}
      destructive
      onClose={() => setAction(undefined)}
      onCloseAutoFocus={(event) => { event.preventDefault(); trigger.current?.focus() }}
      onSubmit={async () => {
        await removal.mutateAsync(undefined, {
          onSuccess: () => onJobRemoved.close(action === "Cancel job" ? "Job cancelled." : "Job deleted."),
        })
      }}
    />}
  </>
}
