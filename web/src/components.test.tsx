import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { toast } from "sonner"
import { afterEach, beforeEach, expect, test, vi } from "vitest"
import { Combobox, copyWithToast, DetailSheet, QueryState, Status } from "./components/dashboard"
import { Dialog, DialogContent } from "./components/ui/dialog"
import { Progress } from "./components/ui/progress"
import { Sheet, SheetContent } from "./components/ui/sheet"
import { Toaster } from "./components/ui/sonner"
import { usageTone } from "./lib/utils"

beforeEach(() => {
  // Radix and cmdk scroll the focused item into view, and cmdk measures its list.
  Element.prototype.scrollIntoView ??= () => {}
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
})

afterEach(() => {
  cleanup()
  toast.dismiss()
  vi.unstubAllGlobals()
})

test("a status repeats its tone as a dot that assistive technology skips", () => {
  render(<Status value="Running" />)
  const status = screen.getByText("Running")
  expect(status.textContent).toBe("Running")
  expect(status.parentElement?.querySelector("span[aria-hidden=true]")).toHaveClass("bg-positive")
})

test("the first load shows a skeleton in place of the content", () => {
  const { rerender } = render(<QueryState query={{ loading: true }}><p>Loaded</p></QueryState>)
  const status = screen.getByRole("status")
  expect(status).toHaveTextContent("Loading…")
  expect(status).toHaveAttribute("aria-busy", "true")
  expect(status.querySelectorAll("[data-slot=skeleton]")).toHaveLength(4)
  expect(screen.queryByText("Loaded")).toBeNull()
  // A refresh keeps the content on screen.
  rerender(<QueryState query={{ loading: true, data: 1 }}><p>Loaded</p></QueryState>)
  expect(screen.getByText("Loaded")).toBeVisible()
  expect(screen.queryByRole("status")).toBeNull()
})

test("a usage bar turns warning at 80% and critical at 90%", () => {
  expect([0, 79.9, 80, 89.9, 90, 100].map(usageTone)).toEqual(["default", "default", "warning", "warning", "critical", "critical"])
  const { container } = render(<Progress value={85} tone={usageTone(85)} />)
  expect(container.querySelector("[data-slot=progress-indicator]")).toHaveAttribute("data-tone", "warning")
})

test("a combobox narrows its options as the user types and submits the choice under its name", async () => {
  let submitted: FormData | undefined
  render(<form onSubmit={(event) => { event.preventDefault(); submitted = new FormData(event.currentTarget) }}>
    <Combobox name="image" label="Image" options={[
      { value: "pytorch", description: "heph/pytorch:latest", keywords: ["heph/pytorch"] },
      { value: "tensorflow", description: "heph/tensorflow:latest" },
    ]} />
  </form>)
  const trigger = screen.getByRole("combobox", { name: "Image" })
  expect(trigger).toHaveTextContent("Select image")
  fireEvent.click(trigger)
  const options = await screen.findByRole("listbox", { name: "Image options" })
  expect(await within(options).findAllByRole("option")).toHaveLength(2)
  const search = screen.getByRole("combobox", { name: "Search image" })
  // The keywords match as well as the name.
  fireEvent.change(search, { target: { value: "heph/py" } })
  expect(within(options).getAllByRole("option")).toHaveLength(1)
  fireEvent.change(search, { target: { value: "zzz" } })
  expect(screen.getByText("No image found.")).toBeVisible()
  fireEvent.change(search, { target: { value: "tensor" } })
  // Enter picks the highlighted option.
  fireEvent.keyDown(search, { key: "Enter" })
  expect(trigger).toHaveTextContent("tensorflow")
  fireEvent.submit(document.querySelector("form")!)
  expect(submitted?.get("image")).toBe("tensorflow")
})

test("a combobox submits nothing once its choice left the options, until another is chosen", async () => {
  let submitted: FormData | undefined
  const image = (name: string) => ({ value: name, description: `heph/${name}:latest` })
  const form = (options: { value: string; description: string }[]) => <form
    onSubmit={(event) => { event.preventDefault(); submitted = new FormData(event.currentTarget) }}>
    <Combobox name="image" label="Image" options={options} />
  </form>
  const { rerender } = render(form([image("pytorch"), image("tensorflow")]))
  const trigger = screen.getByRole("combobox", { name: "Image" })
  const submit = () => { fireEvent.submit(document.querySelector("form")!); return submitted?.get("image") }
  fireEvent.click(trigger)
  fireEvent.click(await screen.findByRole("option", { name: /^pytorch/ }))
  expect(trigger).toHaveTextContent("pytorch")
  expect(submit()).toBe("pytorch")
  // The catalog comes back without the chosen image.
  rerender(form([image("tensorflow")]))
  expect(trigger).toHaveTextContent("Select image")
  expect(submit()).toBe("")
  fireEvent.click(trigger)
  fireEvent.click(await screen.findByRole("option", { name: /^tensorflow/ }))
  expect(trigger).toHaveTextContent("tensorflow")
  expect(submit()).toBe("tensorflow")
})

test("a combobox without options says so and cannot open", () => {
  render(<Combobox name="image" label="Image" options={[]} />)
  const trigger = screen.getByRole("combobox", { name: "Image" })
  expect(trigger).toBeDisabled()
  expect(trigger).toHaveTextContent("No image available")
})

test("copying confirms with a toast, and a refused clipboard reaches the caller", async () => {
  const writeText = vi.fn()
    .mockResolvedValueOnce(undefined)
    .mockRejectedValueOnce(new Error("denied"))
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  let copied: boolean | undefined
  render(<>
    <Toaster theme="light" />
    <button type="button" onClick={() => void copyWithToast("heph login").then((value) => { copied = value })}>Copy</button>
  </>)
  fireEvent.click(screen.getByRole("button", { name: "Copy" }))
  await waitFor(() => expect(copied).toBe(true))
  expect(screen.getByText("Copied").closest("[data-sonner-toast]")).not.toBeNull()
  expect(writeText).toHaveBeenCalledExactlyOnceWith("heph login")
  fireEvent.click(screen.getByRole("button", { name: "Copy" }))
  await waitFor(() => expect(copied).toBe(false))
  expect(screen.getAllByText("Copied")).toHaveLength(1)
})

// A dialog stacked on a sheet must dim the sheet: the scrim orders above the sheet layer and
// the dialog content above its scrim, so the covered sheet never looks interactive.
test("a dialog scrim layers above an open sheet", () => {
  render(<>
    <Sheet open><SheetContent><span>sheet</span></SheetContent></Sheet>
    <Dialog open><DialogContent><span>dialog</span></DialogContent></Dialog>
  </>)
  const layerOf = (slot: string) => {
    const z = document.querySelector(`[data-slot=${slot}]`)?.className.match(/\bz-(\d+)\b/)?.[1]
    return z ? Number(z) : -1
  }
  const sheet = layerOf("sheet-content")
  const scrim = layerOf("dialog-overlay")
  const dialog = layerOf("dialog-content")
  expect(sheet).toBeGreaterThan(0)
  expect(scrim).toBeGreaterThan(sheet)
  expect(dialog).toBeGreaterThan(scrim)
})

// A non-modal detail sheet stays open when focus merely moves outside it — a row menu that
// returns focus to its trigger must not dismiss the sheet it just opened — while a
// pointer-down outside or Escape still closes it.
test("a non-modal detail sheet ignores outside focus but closes on outside click and Escape", async () => {
  const onOpenChange = vi.fn()
  render(<>
    <button type="button">Outside</button>
    <Sheet modal={false} open onOpenChange={onOpenChange}>
      <DetailSheet title="Members of Lab"><button type="button">Inside</button></DetailSheet>
    </Sheet>
  </>)
  // Radix attaches its pointer-down listener one macrotask after mount.
  await new Promise((resolve) => setTimeout(resolve, 0))
  const inside = screen.getByRole("button", { name: "Inside" })
  inside.focus()
  screen.getByRole("button", { name: "Outside" }).focus()
  expect(onOpenChange).not.toHaveBeenCalled()
  const outside = screen.getByRole("button", { name: "Outside" })
  fireEvent.pointerDown(outside)
  fireEvent.click(outside)
  expect(onOpenChange).toHaveBeenCalledWith(false)
  onOpenChange.mockClear()
  fireEvent.keyDown(inside, { key: "Escape" })
  expect(onOpenChange).toHaveBeenCalledWith(false)
})
