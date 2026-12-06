import { useId, useState, type FormEvent, type ReactNode } from "react"
import { toast } from "sonner"
import { AlertCircle, ArrowUpRight, Check, ChevronLeft, ChevronRight, ChevronsUpDown, Copy, Inbox, LoaderCircle, SearchX } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { messageOf } from "@/lib/api"
import { copyText } from "@/lib/clipboard"
import { isLegacyGroupId } from "@/lib/groups"
import { humanize, quantity } from "@/lib/format"
import { cn } from "@/lib/utils"

export const numeric = "font-mono tabular-nums"
export const pageSize = 50

export function ErrorAlert({ children, onRetry }: { children: ReactNode; onRetry?: () => void }) {
  return <Alert variant="destructive">
    <AlertCircle />
    <AlertTitle className="line-clamp-none min-w-0 whitespace-normal wrap-break-word">{children}</AlertTitle>
    {onRetry && <AlertDescription><Button type="button" variant="outline" size="sm" onClick={onRetry}>Retry</Button></AlertDescription>}
  </Alert>
}

export function QueryState({ query, children, loadingText = "Loading…" }: {
  query: { error?: string; loading: boolean; data?: unknown; refetch?: () => unknown }; children: ReactNode; loadingText?: string
}) {
  if (query.error) return <><ErrorAlert onRetry={query.refetch}>{query.error}</ErrorAlert>{query.data !== undefined && children}</>
  if (query.loading && query.data === undefined) return <div role="status" aria-busy="true" className="grid gap-3">
    <span className="sr-only">{loadingText}</span>
    <Skeleton className="h-3 w-32" />
    <Skeleton className="h-9 w-full" />
    <Skeleton className="h-9 w-full" />
    <Skeleton className="h-9 w-3/5" />
  </div>
  return children
}

// Copies and confirms with a toast. False when the clipboard is unavailable, so the caller can explain how to copy by hand.
export async function copyWithToast(value: string, message = "Copied", container?: HTMLElement) {
  try {
    await copyText(value, container)
    toast.success(message)
    return true
  } catch {
    return false
  }
}

const statusStyles = {
  positive: "border-status-positive/25 bg-status-positive/10 text-status-positive",
  warning: "border-status-warning/25 bg-status-warning/10 text-status-warning",
  danger: "border-status-danger/25 bg-status-danger/10 text-status-danger",
  info: "border-status-info/25 bg-status-info/10 text-status-info",
  neutral: "border-status-neutral/25 bg-status-neutral/10 text-status-neutral",
}

const statusColors: Record<string, keyof typeof statusStyles> = {
  active: "positive", running: "positive", ready: "positive", succeeded: "positive", completed: "positive", normal: "positive", approved: "positive", bound: "positive",
  warning: "warning", pending: "warning", pending_approval: "warning", queued: "warning", waiting: "warning", copying: "warning", importing: "warning", stopping: "warning",
  recovery_paused: "warning", terminating: "warning",
  admitted: "info",
  stopped: "neutral", deleted: "neutral", terminated: "neutral", off: "neutral", awaiting_upload: "neutral",
  suspended: "danger", failed: "danger", error: "danger", not_ready: "danger", rejected: "danger", lost: "danger", oom_killed: "danger",
  billing_hold: "danger", max_runtime: "warning", manual: "neutral", idle: "neutral",
}

// The dot repeats the tone for a scan across rows; the label alone carries the meaning.
export function Status({ value, title }: { value?: string; title?: string }) {
  const key = value?.trim().toLowerCase().replace(/[ -]/g, "_") ?? ""
  return key && value ? <Badge title={title} variant="outline" className={cn("rounded-full", statusStyles[statusColors[key] ?? "neutral"])}>
    <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full bg-current",
      ["running", "copying", "importing", "terminating"].includes(key) && "motion-safe:animate-pulse")} />{humanize(value)}
  </Badge> : <span className="text-muted-foreground">—</span>
}

export function EmptyState({ title, action, onClearFilters }: { title: string; action?: ReactNode; onClearFilters?: () => void }) {
  const Icon = onClearFilters ? SearchX : Inbox
  return <div className="flex flex-col items-center gap-3 whitespace-normal text-center">
    <span className="grid size-10 place-items-center rounded-lg border bg-muted text-muted-foreground"><Icon className="size-5" aria-hidden="true" /></span>
    <p className="text-sm text-muted-foreground">{onClearFilters ? "No matching filters" : title}</p>
    {onClearFilters ? <Button type="button" variant="outline" size="sm" onClick={onClearFilters}>Clear filters</Button> : action}
  </div>
}

export function PageToolbar({ primary, actions, filters }: { primary?: ReactNode; actions?: ReactNode; filters?: ReactNode }) {
  return <div className="grid min-w-0 gap-2">
    {(primary || actions) && <div className="flex min-h-8 flex-wrap items-center justify-between gap-2">{primary}{actions}</div>}
    {filters && <div className="flex flex-wrap items-center gap-2">{filters}</div>}
  </div>
}

export function DetailSheet({ title, description, wide, children, className, ...props }: Omit<React.ComponentProps<typeof SheetContent>, "side" | "title"> & {
  title: ReactNode; description?: string; wide?: boolean
}) {
  return <SheetContent side="right" className={cn("w-full min-w-0 gap-0 bg-card", wide ? "sm:max-w-2xl" : "sm:max-w-xl", className)}
    {...(!description && { "aria-describedby": undefined })} {...props}>
    <SheetHeader className="shrink-0 border-b pr-12">
      <SheetTitle className="wrap-anywhere">{title}</SheetTitle>
      {description && <SheetDescription>{description}</SheetDescription>}
    </SheetHeader>
    <div className="min-h-0 flex-1 overflow-y-auto p-4">{children}</div>
  </SheetContent>
}

export function DetailField({ label, children }: { label: ReactNode; children?: ReactNode }) {
  return <div className="grid min-w-0 gap-1">
    <dt className="text-xs text-muted-foreground">{label}</dt>
    <dd className="wrap-anywhere text-sm">{children == null || children === "" ? <span className="text-muted-foreground">—</span> : children}</dd>
  </div>
}

export function CopyableCode({ value, label = "Copy" }: { value: string; label?: string }) {
  return <div className="flex min-w-0 items-center gap-2 rounded-md border bg-muted/50 px-2 py-1">
    <code className={cn(numeric, "min-w-0 flex-1 whitespace-pre-wrap wrap-anywhere text-xs")}>{value}</code>
    <Button type="button" size="icon-sm" variant="ghost" aria-label={label} title={label} onClick={async (event) => {
      const container = event.currentTarget.closest<HTMLElement>('[role="dialog"]') ?? undefined
      if (!await copyWithToast(value, "Copied", container)) toast.error("Unable to copy")
    }}><Copy /></Button>
  </div>
}

export function Section({ title, actions, children }: { title: string; actions?: ReactNode; children: ReactNode }) {
  const id = useId()
  return <section aria-labelledby={id} className="min-w-0 space-y-3"><div className="flex min-h-8 flex-wrap items-center justify-between gap-2"><h2 id={id} className="text-base font-semibold">{title}</h2>{actions}</div>{children}</section>
}

// GroupName shows a group under its display name and the ID that addresses it. Groups minted by
// the tenant-billing upgrade carry the internal legacy- prefix, so their ID stays out of the
// interface and lives on only in request parameters and keys.
export function GroupName({ name, id, className }: { name: string; id: string; className?: string }) {
  return <span className={cn("grid max-w-64 min-w-0", className)}>
    <span className="truncate" title={name}>{name}</span>{" "}
    {!isLegacyGroupId(id) && <span className="font-mono text-xs font-normal break-all text-muted-foreground">{id}</span>}
  </span>
}

interface Metric {
  label: string
  value: ReactNode
  icon: ReactNode
  subtitle?: string
  to?: string
}

function MetricCard({ label, value, icon, subtitle, to }: Metric) {
  const labelId = useId()
  const card = <Card role={to ? undefined : "group"} aria-labelledby={to ? undefined : labelId} className="h-full min-w-0 gap-3 bg-linear-to-t from-primary/5 to-card py-4 shadow-xs dark:bg-card dark:bg-none">
    <CardHeader className="flex items-center gap-2 px-4">
      <span className="grid size-7 shrink-0 place-items-center rounded-lg border bg-background text-muted-foreground [&>svg]:size-4">{icon}</span>
      <CardTitle id={labelId} className="text-sm leading-tight font-medium text-muted-foreground">{label}</CardTitle>
      {to && <ArrowUpRight className="ml-auto size-4 shrink-0 text-muted-foreground" />}
    </CardHeader>
    <CardContent className="min-w-0 space-y-2 px-4">
      <div className="text-3xl leading-none font-medium tracking-tight tabular-nums [overflow-wrap:anywhere]">{value}</div>
      {subtitle && <p className="text-xs text-muted-foreground">{subtitle}</p>}
    </CardContent>
  </Card>
  return to ? <Link to={to} aria-labelledby={labelId} className="min-w-0 rounded-xl outline-none hover:ring-1 hover:ring-ring focus-visible:ring-2 focus-visible:ring-ring">{card}</Link> : card
}

export function MetricCards({ metrics }: { metrics: Metric[] }) {
  return <div className="@container">
    <div className={cn("grid min-w-0 gap-3 @sm:grid-cols-2", metrics.length === 3 && "@4xl:grid-cols-3",
      metrics.length > 3 && "@4xl:grid-cols-4")}>
      {metrics.map((metric) => <MetricCard key={metric.label} {...metric} />)}
    </div>
  </div>
}

export function Pagination({ offset, pageSize = 50, total, onChange }: {
  offset: number; pageSize?: number; total: number; onChange: (offset: number) => void
}) {
  return <div className="flex items-center justify-end gap-2 text-xs text-muted-foreground">
    <span className={numeric}>{total ? offset + 1 : 0}–{Math.min(offset + pageSize, total)} / {total}</span>
    <Button size="icon-sm" variant="outline" aria-label="Previous page" disabled={offset === 0} onClick={() => onChange(Math.max(offset - pageSize, 0))}><ChevronLeft /></Button>
    <Button size="icon-sm" variant="outline" aria-label="Next page" disabled={offset + pageSize >= total} onClick={() => onChange(offset + pageSize)}><ChevronRight /></Button>
  </div>
}

export function Field({ label, children }: { label?: string; children: (id: string) => ReactNode }) {
  const id = useId()
  return <div className="grid gap-2">{label && <Label htmlFor={id} id={`${id}-label`}>{label}</Label>}{children(id)}</div>
}

export function TextField({ label, error, ...props }: React.ComponentProps<typeof Input> & { label?: string; error?: string }) {
  return <Field label={label}>{(id) => <>
    <Input {...props} id={id} aria-invalid={error ? true : props["aria-invalid"]} aria-describedby={error ? `${id}-error` : props["aria-describedby"]} />
    {error && <p id={`${id}-error`} role="alert" className="text-sm text-destructive">{error}</p>}
  </>}</Field>
}

// An empty value stands for "none of these" inside a Choice. Radix Select reserves it for an
// unset selection, so it crosses the component as this marker, which no listed value spells.
const none = "(none)"

export function Choice({ label, options, value, onChange, name }: {
  label: string; options: { value: string; label: string }[]; value: string; onChange: (value: string) => void
  name?: string
}) {
  return <Field label={label}>{(id) => <>
    {name && <input type="hidden" name={name} value={value} />}
    <Select value={value || (options.some((option) => option.value === "") ? none : "")} onValueChange={(next) => onChange(next === none ? "" : next)}>
      <SelectTrigger id={id} className="w-full"><SelectValue placeholder="Select…" /></SelectTrigger>
      <SelectContent>{options.map((option) => <SelectItem key={option.value} value={option.value || none}>{option.label}</SelectItem>)}</SelectContent>
    </Select>
  </>}</Field>
}

// A unit spells a Kubernetes quantity suffix together with the size of one of it. The unit
// without a suffix is the base one: cores or bytes.
export type Unit = { value: string; label: string; scale: number }
export const cpuUnits: Unit[] = [{ value: "", label: "Cores", scale: 1 }, { value: "m", label: "Millicores", scale: 1e-3 }]
export const memoryUnits: Unit[] = [
  { value: "Gi", label: "GiB", scale: 2 ** 30 }, { value: "Mi", label: "MiB", scale: 2 ** 20 }, { value: "Ti", label: "TiB", scale: 2 ** 40 },
  { value: "", label: "Bytes", scale: 1 },
]
const decimal = /^\d+(\.\d+)?$/

// splitQuantity spells a stored quantity as a number and one of the units. A value that already
// uses a unit keeps its digits. Any other is converted to the largest unit that holds it whole,
// or else to the base unit, so that the number shown is the quantity and not an approximation
// of it.
function splitQuantity(value: string | undefined, units: readonly Unit[]): [string, Unit] {
  const base = units.find((unit) => unit.value === "")
  if (value && base && decimal.test(value)) return [value, base]
  for (const unit of units) {
    const number = value?.slice(0, -unit.value.length) ?? ""
    if (unit.value && value?.endsWith(unit.value) && decimal.test(number)) return [number, unit]
  }
  const total = value ? quantity(value) : NaN
  if (!base || !Number.isFinite(total) || total <= 0) return ["", units[0]]
  const unit = [...units].sort((a, b) => b.scale - a.scale).find((unit) => Number.isInteger(total / unit.scale)) ?? base
  return [plainNumber(total / unit.scale), unit]
}

// plainNumber spells a value as a decimal without an exponent, which a quantity cannot carry.
function plainNumber(value: number) {
  const [digits, exponent] = value.toPrecision(15).split("e")
  const point = digits.indexOf(".") + Number(exponent ?? 0)
  const whole = digits.replace(".", "")
  const text = point <= 0 ? `0.${"0".repeat(-point)}${whole}`
    : whole.length <= point ? whole.padEnd(point, "0") : `${whole.slice(0, point)}.${whole.slice(point)}`
  return text.replace(/(\.\d*?)0+$/, "$1").replace(/\.$/, "")
}

// QuantityField edits a Kubernetes quantity as a number and a unit, such as 10 GiB or 500
// millicores. Changing the unit changes only the unit; the number stays as typed. A quantity
// that was saved before is sent as it was saved until the number or the unit is edited, so that
// a spelling the units do not offer, such as 1e-6 cores or 1 byte, survives unchanged.
export function QuantityField({ label, name, units, defaultValue, required }: {
  label: string; name: string; units: readonly Unit[]; defaultValue?: string; required?: boolean
}) {
  const [initial] = useState(() => splitQuantity(defaultValue, units))
  const [selected, setUnit] = useState(initial[1])
  const [edited, setEdited] = useState(false)
  return <Field label={label}>{(id) => <div className="flex gap-2">
    <input type="hidden" name={`${name}_unit`} value={selected.value} />
    <input type="hidden" name={`${name}_saved`} value={edited ? "" : defaultValue ?? ""} />
    <Input id={id} name={`${name}_number`} type="text" inputMode="decimal" pattern={decimal.source} title="A number such as 10 or 0.5"
      required={required} defaultValue={initial[0]} className="min-w-0 flex-1" onChange={() => setEdited(true)} />
    <Select value={selected.label} onValueChange={(label) => {
      setUnit(units.find((unit) => unit.label === label) ?? selected)
      setEdited(true)
    }}>
      <SelectTrigger aria-label={`${label} unit`} className="w-32"><SelectValue /></SelectTrigger>
      <SelectContent>{units.map((unit) => <SelectItem key={unit.label} value={unit.label}>{unit.label}</SelectItem>)}</SelectContent>
    </Select>
  </div>}</Field>
}

// quantityText reads a QuantityField as the quantity string the API takes, or "" when the
// number was cleared. A quantity that was not edited is sent as it was saved.
export function quantityText(form: FormData, name: string) {
  const number = formText(form, `${name}_number`)
  if (!number) return ""
  return String(form.get(`${name}_saved`) ?? "") || number + String(form.get(`${name}_unit`) ?? "")
}

// Combobox is a form select whose options narrow as the user types. The choice is submitted under `name`.
export function Combobox({ name, label, options, defaultValue = "", value: controlledValue, onChange }: {
  name?: string; label: string; options: { value: string; label?: string; description?: string; keywords?: string[] }[]
  defaultValue?: string
  value?: string
  onChange?: (value: string) => void
}) {
  const [open, setOpen] = useState(false)
  const [localValue, setValue] = useState(defaultValue)
  const value = controlledValue ?? localValue
  const chosen = options.find((option) => option.value === value)
  const search = `Search ${label.toLowerCase()}`
  // The form gets what the button shows: nothing once the choice left the options.
  return <Field label={label}>{(id) => <>
    {name && <input type="hidden" name={name} value={chosen?.value ?? ""} />}
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button type="button" id={id} variant="outline" role="combobox" aria-labelledby={`${id}-label`} aria-expanded={open}
          disabled={!options.length} className="w-full justify-between font-normal">
          <span className="min-w-0 truncate">{chosen?.label ?? chosen?.value ?? (options.length ? `Select ${label.toLowerCase()}` : `No ${label.toLowerCase()} available`)}</span>
          <ChevronsUpDown className="text-muted-foreground" />
        </Button>
      </PopoverTrigger>
      {chosen?.description && <p className="text-sm text-muted-foreground">{chosen.description}</p>}
      <PopoverContent align="start" className="w-(--radix-popover-trigger-width) p-0">
        <Command label={search}>
          <CommandInput placeholder={`${search}…`} />
          <CommandList label={`${label} options`}>
            <CommandEmpty>No {label.toLowerCase()} found.</CommandEmpty>
            <CommandGroup>
              {options.map((option, index) => <CommandItem key={option.value} value={`option-${index}`} keywords={[option.value, option.label, option.description, ...option.keywords ?? []].filter((keyword): keyword is string => Boolean(keyword))}
                aria-label={name === "flavor" ? option.value : undefined}
                onSelect={() => { setValue(option.value); onChange?.(option.value); setOpen(false) }}>
                <span className="min-w-0">
                  <span className="block truncate">{option.label ?? option.value}</span>
                  {option.description && <span className="block truncate text-xs text-muted-foreground">{option.description}</span>}
                </span>
                {value === option.value && <Check className="ml-auto" />}
              </CommandItem>)}
            </CommandGroup>
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  </>}</Field>
}

export function FormDialog({ title, description, submit, destructive, submitDisabled, wide, cancelBusy, onClose, onCloseAutoFocus, onSubmit, children }: {
  title: string; description?: string; submit: string; destructive?: boolean; submitDisabled?: boolean
  // wide gives a form with side-by-side fields the room to show a number next to its unit.
  wide?: boolean
  // cancelBusy offers a control that stays clickable while the submit runs, for forms whose
  // work can be abandoned mid-flight, such as an archive upload.
  cancelBusy?: { label: string; onCancel: () => void }
  onCloseAutoFocus?: (event: Event) => void
  onClose: () => void; onSubmit: (form: FormData) => Promise<void | false>; children?: ReactNode
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  async function submitForm(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || submitDisabled) return
    const form = new FormData(event.currentTarget)
    setBusy(true)
    setError("")
    try {
      if (await onSubmit(form) === false) setBusy(false)
      else onClose()
    } catch (err) {
      setError(messageOf(err))
      setBusy(false)
    }
  }

  return <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
    <DialogContent className={cn("max-h-[90dvh] overflow-y-auto", wide && "sm:max-w-2xl")} onCloseAutoFocus={onCloseAutoFocus} {...(!description && { "aria-describedby": undefined })}>
      <DialogHeader><DialogTitle>{title}</DialogTitle>{description && <DialogDescription>{description}</DialogDescription>}</DialogHeader>
      <form className="grid gap-4" onSubmit={submitForm}>
        <fieldset disabled={busy} className="grid min-w-0 gap-4">{children}</fieldset>
        {error && <ErrorAlert>{error}</ErrorAlert>}
        <DialogFooter>
          <Button type="button" variant="outline" disabled={busy} onClick={onClose}>Cancel</Button>
          {cancelBusy && <Button type="button" variant="outline" disabled={!busy} onClick={cancelBusy.onCancel}>{cancelBusy.label}</Button>}
          <Button type="submit" variant={destructive ? "destructive" : "default"} disabled={busy || submitDisabled}>{busy && <LoaderCircle className="animate-spin" />}{submit}</Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>
}

export function formText(form: FormData, field: string) {
  return String(form.get(field) ?? "").trim()
}

export function ConfirmDialog({ onConfirm, ...props }: Pick<React.ComponentProps<typeof FormDialog>,
  "title" | "description" | "submit" | "submitDisabled" | "onClose" | "onCloseAutoFocus"> & {
  onConfirm: () => Promise<void | false>
}) {
  return <FormDialog {...props} destructive onSubmit={onConfirm} />
}
