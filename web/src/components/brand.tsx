import { Hammer } from "lucide-react"

export function Brand() {
  return <div className="flex min-w-0 items-center gap-2 text-base font-semibold tracking-tight">
    <span className="grid size-5 shrink-0 place-items-center rounded-md bg-accent text-on-accent"><Hammer className="size-3.5" /></span>
    Hephaestus
  </div>
}
