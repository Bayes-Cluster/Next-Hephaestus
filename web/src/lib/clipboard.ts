export async function copyText(value: string, container = document.body) {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(value)
    return
  }

  const active = document.activeElement
  const input = document.createElement("textarea")
  input.value = value
  input.readOnly = true
  input.className = "fixed opacity-0"
  container.append(input)
  try {
    input.select()
    if (!document.execCommand("copy")) throw new Error("Copy unavailable")
  } finally {
    input.remove()
    if (active instanceof HTMLElement) active.focus()
  }
}
