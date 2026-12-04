import { useRef, useState } from "react"
import { Plus } from "lucide-react"
import { Choice, FormDialog, GridTable, QuantityField, QueryState, Status, TextField, formText, memoryUnits, quantityText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { TableCell, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { mutate, resource, useQuery } from "@/lib/api"
import type { StorageClass } from "@/lib/types"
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

type DialogControls = { onClose: () => void; onCloseAutoFocus: (event: Event) => void }

const volumesPath = "/api/v1/volumes"
const accessModes = ["ReadWriteOnce", "ReadWriteOncePod", "ReadWriteMany", "ReadOnlyMany"]

// CreateVolume asks for a size as a number and a unit. The StorageClass and the access mode are
// picked from the classes the server allows. Leaving them at the default sends neither, so the
// server applies the default class and its first access mode.
function CreateVolume({ classes, error, controls, onCreated }: {
  classes: StorageClass[]; error?: string; controls: DialogControls; onCreated: () => void
}) {
  const [storageClass, setStorageClass] = useState("")
  const [accessMode, setAccessMode] = useState("")
  const defaultClass = classes.find((item) => item.default)
  const selected = classes.find((item) => item.name === storageClass || storageClass === "" && item.default)
  const modes = selected?.access_modes ?? accessModes
  return <FormDialog title="Create volume" submit="Create volume" {...controls} onSubmit={async (form) => {
    const storageClass = formText(form, "storage_class")
    const accessMode = formText(form, "access_mode")
    await mutate(volumesPath, "POST", {
      name: formText(form, "name"), size: quantityText(form, "size"),
      ...(storageClass && { storage_class: storageClass }),
      ...(accessMode && { access_mode: accessMode }),
    })
    onCreated()
  }}>
    <TextField name="name" label="Name" required />
    <QuantityField name="size" label="Size" units={memoryUnits} required />
    <Choice label="Storage class" name="storage_class" value={storageClass} options={[
      { value: "", label: defaultClass ? `Default (${defaultClass.name})` : "Default" },
      ...classes.filter((item) => !item.default).map((item) => ({ value: item.name, label: item.description ? `${item.name} — ${item.description}` : item.name })),
    ]} onChange={(value) => { setStorageClass(value); setAccessMode("") }} />
    <Choice label="Access mode" name="access_mode" value={accessMode} options={[
      { value: "", label: `Default${modes[0] ? ` (${modes[0]})` : ""}` },
      ...modes.map((mode) => ({ value: mode, label: mode })),
    ]} onChange={setAccessMode} />
    {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
  </FormDialog>
}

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
  // The classes a volume may use come from the server; the form offers nothing it would refuse.
  const classes = useQuery<StorageClass[]>("/api/v1/storage-classes")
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
    {dialog?.action === "create" && <CreateVolume classes={classes.data ?? []} error={classes.error} controls={dialogControls}
      onCreated={() => void query.refetch()} />}
    {dialog?.action === "expand" && <FormDialog title={`Expand ${dialog.volume.name}`} submit="Expand volume"
      description={`Current requested size is ${dialog.volume.size}.`} {...dialogControls}
      onSubmit={async (form) => {
        await mutate(resource("volumes", dialog.volume.name), "PATCH", { size: quantityText(form, "size") })
        void query.refetch()
      }}>
      <QuantityField name="size" label="New size" units={memoryUnits} defaultValue={dialog.volume.size} required />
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
