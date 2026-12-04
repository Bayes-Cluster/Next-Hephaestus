import { useId } from "react"
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts"

export interface DailyUsage {
  day: number
  costMicros: number
  gpuHours: number
}

const shortDay = new Intl.DateTimeFormat("en-US", { timeZone: "UTC", month: "short", day: "numeric" })
const fullDay = new Intl.DateTimeFormat("en-US", { timeZone: "UTC", dateStyle: "medium" })
const tick = { fill: "var(--muted-foreground)", fontSize: 12 }

export default function DailyUsageChart({ title, data, metric, color, formatTick, formatValue }: {
  title: string
  data: DailyUsage[]
  metric: "costMicros" | "gpuHours"
  color: string
  formatTick: (value: number) => string
  formatValue: (value: number) => string
}) {
  const titleId = useId()
  return <figure aria-labelledby={titleId} className="min-w-0 space-y-3 rounded-lg border bg-card p-4">
    <figcaption id={titleId} className="text-sm font-medium">{title}</figcaption>
    <ResponsiveContainer width="100%" height={224}>
      <BarChart data={data} margin={{ top: 4, right: 8, bottom: 0, left: 0 }} aria-labelledby={titleId}>
        <CartesianGrid vertical={false} stroke="var(--border)" />
        <XAxis dataKey="day" tickFormatter={(day: number) => shortDay.format(day)} tick={tick} tickLine={false} axisLine={false} tickMargin={8} />
        <YAxis width="auto" tickFormatter={formatTick} tick={tick} tickLine={false} axisLine={false} />
        <Tooltip
          cursor={{ fill: "var(--muted)" }}
          contentStyle={{ background: "var(--popover)", borderColor: "var(--border)", borderRadius: "var(--radius-md)", color: "var(--popover-foreground)", fontSize: 12 }}
          itemStyle={{ color: "var(--popover-foreground)" }}
          labelFormatter={(day) => `${fullDay.format(Number(day))} (UTC)`}
          formatter={(value) => typeof value === "number" ? formatValue(value) : value}
        />
        <Bar dataKey={metric} name={title} fill={color} radius={[3, 3, 0, 0]} maxBarSize={32} isAnimationActive={false} />
      </BarChart>
    </ResponsiveContainer>
  </figure>
}
