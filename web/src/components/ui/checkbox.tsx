import { Checkbox as Primitive } from "radix-ui"
import { Check } from "lucide-react"

export function Checkbox(props: React.ComponentProps<typeof Primitive.Root>) {
  return <Primitive.Root className="flex size-4 shrink-0 items-center justify-center rounded border border-input focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50 data-[state=checked]:bg-primary data-[state=checked]:text-primary-foreground" {...props}>
    <Primitive.Indicator><Check className="size-3" /></Primitive.Indicator>
  </Primitive.Root>
}
