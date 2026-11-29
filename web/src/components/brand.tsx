import { Hammer } from "lucide-react"

export function Brand({ compact = false }: { compact?: boolean }) {
  return <div className="flex min-w-0 items-center gap-2 font-semibold">
    <span className="grid size-7 shrink-0 place-items-center rounded-md bg-primary text-primary-foreground"><Hammer className="size-4" /></span>
    <span className={compact ? "max-[380px]:sr-only group-data-[state=collapsed]/sidebar:sr-only" : undefined}>Hephaestus</span>
  </div>
}
