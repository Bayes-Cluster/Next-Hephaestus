const numberFormat = new Intl.NumberFormat("en-US", { maximumFractionDigits: 3 })

export function number(value?: number | null) {
  return value == null || !Number.isFinite(value) ? "—" : numberFormat.format(value)
}

export function formatCredits(micros?: number, currency = "credits") {
  if (micros == null || !Number.isFinite(micros)) return "—"
  const value = micros / 1_000_000
  if (/^[A-Z]{3}$/.test(currency)) {
    return new Intl.NumberFormat("en-US", { style: "currency", currency, maximumFractionDigits: 6 }).format(value)
  }
  return `${new Intl.NumberFormat("en-US", { maximumFractionDigits: 6 }).format(value)} ${currency}`
}

export function parseCredits(input: string) {
  const parts = /^(-?)(\d+)(?:\.(\d{1,6}))?$/.exec(input.trim())
  if (!parts) return null
  const amount = Number(parts[2]) * 1_000_000 + Number((parts[3] ?? "").padEnd(6, "0"))
  return Number.isSafeInteger(amount) ? (parts[1] ? -amount : amount) : null
}

// maxMicros is the largest amount a rate may hold, and the largest integer micros a browser
// keeps exact. The API refuses a larger rate for the same reason, so a rate never loses digits
// on its way through the console.
export const maxMicros = Number.MAX_SAFE_INTEGER

// parseAmount reads a rate as integer micros. The text is a decimal amount of at most six
// places without a sign, an exponent or digit grouping, so that what is typed is what is kept.
export function parseAmount(input: string) {
  return input.trim().startsWith("-") ? null : parseCredits(input)
}

// amountInput spells integer micros as a plain decimal amount for an input field, without a
// currency symbol or digit grouping. It is the exact counterpart of parseAmount.
export function amountInput(micros: number) {
  const whole = Math.floor(Math.abs(micros) / 1_000_000)
  const fraction = String(Math.abs(micros) % 1_000_000).padStart(6, "0").replace(/0+$/, "")
  return `${micros < 0 ? "-" : ""}${whole}${fraction ? `.${fraction}` : ""}`
}

const dateFormat = new Intl.DateTimeFormat("en-US", { dateStyle: "medium", timeStyle: "short" })

export function date(value?: string) {
  if (!value || value.startsWith("0001-01-01")) return "—"
  const time = new Date(value)
  return Number.isNaN(time.getTime()) ? "—" : dateFormat.format(time)
}

export function humanize(value: string) {
  return value.replaceAll("_", " ").replace(/^./, (first) => first.toUpperCase())
}

const units: Record<string, number> = {
  n: 1e-9, u: 1e-6, m: 1e-3, "": 1, k: 1e3, K: 1e3, M: 1e6, G: 1e9, T: 1e12, P: 1e15, E: 1e18,
  Ki: 2 ** 10, Mi: 2 ** 20, Gi: 2 ** 30, Ti: 2 ** 40, Pi: 2 ** 50, Ei: 2 ** 60,
}

export function quantity(value: string) {
  if (Number.isFinite(Number(value))) return Number(value)
  const parts = /^([+-]?(?:\d+(?:\.\d*)?|\.\d+))([a-zA-Z]+)$/.exec(value)
  return parts ? Number(parts[1]) * (units[parts[2]] ?? NaN) : NaN
}

export function duration(ms: number) {
  if (!Number.isFinite(ms)) return "—"
  const minutes = Math.max(0, Math.floor(ms / 60_000))
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  if (days) return `${days}d ${hours}h`
  return hours ? `${hours}h ${minutes % 60}m` : `${minutes}m`
}
