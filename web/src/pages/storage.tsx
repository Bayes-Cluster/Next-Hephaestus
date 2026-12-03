import { useRef, useState } from "react"
import { Plus } from "lucide-react"
import { Field, FormDialog, GridTable, QueryState, Status, TextField, formText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { TableCell, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { mutate, resource, useQuery } from "@/lib/api"
import { Secrets } from "./secrets"

type Volume = {
  name: string
  size: string
  storage_class: string
  access_mode: string
  phase: string
  mounted_by: { kind: string; name: string }[]
}

type VolumeDialog = { action: "create" }
  | { action: "expand" | "delete"; volume: Volume }

const volumesPath = "/api/v1/volumes"
const accessModes = ["ReadWriteOnce", "ReadWriteOncePod", "ReadWriteMany", "ReadOnlyMany"]

export function Storage() {
  return <Tabs defaultValue="volumes">
    <TabsList aria-label="Storage & Secrets">
      <TabsTrigger value="volumes">Volumes</TabsTrigger>
      <TabsTrigger value="secrets">Secrets</TabsTrigger>
    </TabsList>
    <TabsContent value="volumes" className="min-w-0"><Volumes /></TabsContent>
    <TabsContent value="secrets" className="min-w-0"><Secrets /></TabsContent>
  </Tabs>
}

function Volumes() {
  const query = useQuery<Volume[]>(volumesPath)
  const [dialog, setDialog] = useState<VolumeDialog>()
  const createButton = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)

  function openDialog(next: VolumeDialog, button: HTMLButtonElement) {
    trigger.current = button
    setDialog(next)
  }

  const dialogControls = {
    onClose: () => setDialog(undefined),
    onCloseAutoFocus: (event: Event) => {
      event.preventDefault()
      const button = trigger.current
      if (button?.isConnected && !button.disabled) button.focus()
      else createButton.current?.focus()
    },
  }

  return <div className="space-y-2">
    <div className="flex items-center justify-end gap-3">
      <span role="status" className="text-sm text-muted-foreground">{query.data && query.loading && "Refreshing…"}</span>
      <Button ref={createButton} size="sm" disabled={query.loading && !query.data}
        onClick={(event) => openDialog({ action: "create" }, event.currentTarget)}><Plus />Create volume</Button>
    </div>
    <QueryState query={query}>
      <GridTable columns={["Name", "Requested size", "Storage class", "Access mode", "Status", "Mounted by", "Actions"]} empty="No volumes">
        {query.data?.length ? query.data.map((volume) => {
          const terminating = volume.phase === "Terminating"
          const inUse = volume.mounted_by.length > 0
          return <TableRow key={volume.name}>
            <TableCell className="font-medium">{volume.name}</TableCell>
            <TableCell>{volume.size}</TableCell>
            <TableCell>{volume.storage_class}</TableCell>
            <TableCell>{volume.access_mode}</TableCell>
            <TableCell><Status value={volume.phase} /></TableCell>
            <TableCell>{inUse ? <ul aria-label="Workloads using this volume">
              {volume.mounted_by.map(({ kind, name }) => <li key={`${kind}/${name}`}>{kind}/{name}</li>)}
            </ul> : <span className="text-muted-foreground">—</span>}</TableCell>
            <TableCell>
              <div className="flex justify-end gap-1">
                <Button size="sm" variant="outline" aria-label={`Expand ${volume.name}`} disabled={query.loading || terminating}
                  onClick={(event) => openDialog({ action: "expand", volume }, event.currentTarget)}>Expand</Button>
                <Button size="sm" variant="outline" aria-label={`Delete ${volume.name}`} disabled={query.loading || inUse || terminating}
                  onClick={(event) => openDialog({ action: "delete", volume }, event.currentTarget)}>Delete</Button>
              </div>
            </TableCell>
          </TableRow>
        }) : null}
      </GridTable>
    </QueryState>
    {dialog?.action === "create" && <FormDialog title="Create volume" submit="Create volume" {...dialogControls}
      onSubmit={async (form) => {
        const name = formText(form, "name")
        const size = formText(form, "size")
        const storageClass = formText(form, "storage_class")
        const accessMode = formText(form, "access_mode")
        await mutate(volumesPath, "POST", {
          name, size,
          ...(storageClass && { storage_class: storageClass }),
          ...(accessMode && accessMode !== "default" && { access_mode: accessMode }),
        })
        void query.refetch()
      }}>
      <TextField name="name" label="Name" required />
      <TextField name="size" label="Size" placeholder="10Gi" required />
      <TextField name="storage_class" label="Storage class" placeholder="Default" />
      <Field label="Access mode">{(id) => <Select name="access_mode" defaultValue="default">
        <SelectTrigger id={id} className="w-full"><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="default">Default</SelectItem>
          {accessModes.map((mode) => <SelectItem key={mode} value={mode}>{mode}</SelectItem>)}
        </SelectContent>
      </Select>}</Field>
    </FormDialog>}
    {dialog?.action === "expand" && <FormDialog title={`Expand ${dialog.volume.name}`} submit="Expand volume"
      description={`Current requested size is ${dialog.volume.size}.`} {...dialogControls}
      onSubmit={async (form) => {
        await mutate(resource("volumes", dialog.volume.name), "PATCH", { size: formText(form, "size") })
        void query.refetch()
      }}>
      <TextField name="size" label="New size" placeholder={dialog.volume.size} required />
    </FormDialog>}
    {dialog?.action === "delete" && <FormDialog title={`Delete ${dialog.volume.name}?`} submit="Delete volume"
      description="Deleting the volume can permanently remove its data." destructive {...dialogControls}
      onSubmit={async () => {
        await mutate(resource("volumes", dialog.volume.name), "DELETE")
        trigger.current = null
        void query.refetch()
      }} />}
  </div>
}
