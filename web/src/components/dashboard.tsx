import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react"
import { toast } from "sonner"
import { AlertCircle, ArrowUpRight, Check, ChevronLeft, ChevronRight, ChevronsUpDown, Inbox, LoaderCircle, SearchX } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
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

const toneClasses = {
  positive: "bg-positive",
  warning: "bg-warning",
  danger: "bg-danger",
  neutral: "bg-neutral",
}

const statusTones: Record<string, keyof typeof toneClasses> = {
  active: "positive", running: "positive", ready: "positive", succeeded: "positive", completed: "positive", normal: "positive", approved: "positive", bound: "positive",
  warning: "warning", pending: "warning", pending_approval: "warning", queued: "warning", waiting: "warning", copying: "warning", importing: "warning", stopping: "warning",
  recovery_paused: "warning", terminating: "warning",
  admitted: "neutral",
  stopped: "neutral", deleted: "neutral", terminated: "neutral", off: "neutral", awaiting_upload: "neutral",
  suspended: "danger", failed: "danger", error: "danger", not_ready: "danger", rejected: "danger", lost: "danger", oom_killed: "danger",
  billing_hold: "danger", max_runtime: "warning", manual: "neutral", idle: "neutral",
}

// The dot carries the tone for a scan across rows; the label alone carries the meaning.
export function Status({ value, title }: { value?: string; title?: string }) {
  const key = value?.trim().toLowerCase().replace(/[ -]/g, "_") ?? ""
  return key && value ? <span title={title} className="inline-flex items-center gap-1.5 whitespace-nowrap">
    <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full", toneClasses[statusTones[key] ?? "neutral"],
      ["running", "copying", "importing", "terminating"].includes(key) && "motion-safe:animate-pulse")} />{humanize(value)}
  </span> : <span className="text-muted-foreground">—</span>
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

// The page title lives in the canvas: one line of context and at most one primary action.
export function PageHead({ title, context, actions }: { title: ReactNode; context?: ReactNode; actions?: ReactNode }) {
  return <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
    <div className="min-w-0">
      <h1 className="text-title leading-tight font-semibold tracking-tight">{title}</h1>
      {context && <p className="mt-1 text-sm text-ink-2">{context}</p>}
    </div>
    {actions && <div className="flex flex-none flex-wrap items-center gap-2">{actions}</div>}
  </div>
}

export function DetailSheet({ title, description, wide, children, className, onInteractOutside, ...props }: Omit<React.ComponentProps<typeof SheetContent>, "side" | "title"> & {
  title: ReactNode; description?: string; wide?: boolean
  onInteractOutside?: React.ComponentProps<typeof SheetContent>["onInteractOutside"]
}) {
  // A non-modal detail sheet must not close when focus merely moves outside it: a row menu
  // returning focus to its trigger, or a Tab away, would otherwise dismiss the sheet the
  // moment it opens. Pointer-down outside, Esc and the close button still close it, and
  // stacked dialogs and menus portal above the sheet, so working in them is not an outside
  // interaction either.
  // Radix defers a pointer-down-outside dismissal to the click, which runs after the clicked
  // control's own navigation, so closing there would override the link. A pointer-down whose
  // click already moved the URL therefore does not dismiss: the URL is the page state, and the
  // sheet follows it. The capture-phase listener records the URL every pointer starts from.
  const downHref = useRef("")
  useEffect(() => {
    const record = () => { downHref.current = window.location.href }
    document.addEventListener("pointerdown", record, true)
    return () => document.removeEventListener("pointerdown", record, true)
  }, [])
  const guardOutside: NonNullable<React.ComponentProps<typeof SheetContent>["onInteractOutside"]> = (event) => {
    if (event.type === "dismissableLayer.focusOutside") {
      event.preventDefault()
      return
    }
    if (event.type === "dismissableLayer.pointerDownOutside" && downHref.current && downHref.current !== window.location.href) {
      event.preventDefault()
      onInteractOutside?.(event)
      return
    }
    const target = event.target instanceof Element ? event.target : undefined
    if (target?.closest("[role=dialog], [data-radix-popper-content-wrapper]")) event.preventDefault()
    onInteractOutside?.(event)
  }
  // The shell reserves canvas room for the open sheet through CSS on this element: the
  // [data-detail] mark keeps the phone navigation, also a sheet, out of that rule, and
  // [data-wide] picks the docking width.
  return <SheetContent side="right" data-detail="" data-wide={wide ? "" : undefined} onInteractOutside={guardOutside} className={cn("w-full min-w-0 gap-0 bg-surface", wide ? "sm:max-w-[672px]" : "sm:max-w-[520px]", className)}
    {...(!description && { "aria-describedby": undefined })} {...props}>
    <SheetHeader className="shrink-0 gap-2 border-b pr-12">
      <SheetTitle className="wrap-anywhere font-mono text-base font-medium">{title}</SheetTitle>
      {description && <SheetDescription className="flex flex-wrap items-center gap-x-3 gap-y-0.5">{description}</SheetDescription>}
    </SheetHeader>
    <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">{children}</div>
  </SheetContent>
}

export function DetailField({ label, children }: { label: ReactNode; children?: ReactNode }) {
  return <div className="grid min-w-0 gap-1">
    <dt className="text-xs text-muted-foreground">{label}</dt>
    <dd className="wrap-anywhere text-sm">{children == null || children === "" ? <span className="text-muted-foreground">—</span> : children}</dd>
  </div>
}

export function Section({ title, actions, children }: { title: string; actions?: ReactNode; children: ReactNode }) {
  const id = useId()
  return <section aria-labelledby={id} className="min-w-0 space-y-3"><div className="flex min-h-8 flex-wrap items-center justify-between gap-2"><h2 id={id} className="text-heading font-semibold">{title}</h2>{actions}</div>{children}</section>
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
  subtitle?: ReactNode
  to?: string
}

// One metric of the strip: a hairline-divided cell, its value in mono numerals.
function MetricCell({ label, value, subtitle, to }: Metric) {
  const labelId = useId()
  const cell = <div role={to ? undefined : "group"} aria-labelledby={to ? undefined : labelId}
    className="h-full min-w-0 border-t border-line p-3.5 first:border-t-0 sm:max-[1100px]:[&:nth-child(even)]:border-l sm:max-[1100px]:[&:nth-child(n+3)]:border-t min-[1101px]:border-l min-[1101px]:border-t-0 first:min-[1101px]:border-l-0">
    <div id={labelId} className="text-xs text-ink-2">{label}</div>
    <div className="mt-1.5 flex items-end justify-between gap-3">
      <div className="min-w-0 truncate font-mono text-2xl leading-[1.1] font-medium tracking-tight tabular-nums">{value}</div>
      {to && <ArrowUpRight className="mb-1 ml-auto size-4 shrink-0 text-ink-2" />}
    </div>
    {subtitle && <p className="mt-1.5 text-xs text-ink-2">{subtitle}</p>}
  </div>
  return to ? <Link to={to} aria-labelledby={labelId}
    className="min-w-0 rounded-lg outline-none hover:bg-sunken focus-visible:ring-2 focus-visible:ring-ring">
    {cell}
  </Link> : cell
}

// The metric strip: one divided panel, not a row of cards. It reflows the way the reference
// does — one row on wide screens, two columns down to the phone, where tiles stack so every
// value renders in full.
export function MetricStrip({ metrics }: { metrics: Metric[] }) {
  return <div className="min-w-0">
    <div className="grid grid-cols-1 overflow-hidden rounded-lg border bg-surface sm:max-[1100px]:grid-cols-2 min-[1101px]:grid-flow-col min-[1101px]:auto-cols-fr">
      {metrics.map((metric) => <MetricCell key={metric.label} {...metric} />)}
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
