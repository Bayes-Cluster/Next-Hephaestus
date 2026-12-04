import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { DataTable, dataTableColumns } from "./data-table"
import { ErrorAlert } from "./dashboard"

afterEach(cleanup)

const column = dataTableColumns<{ name: string }>()
const columns = column.columns([column.accessor("name", { header: "Name" })])

it("offers the creation action for an empty collection", () => {
  render(<DataTable columns={columns} data={[]} empty="No items yet" emptyAction={<span>Create item</span>} />)
  expect(screen.getByText("No items yet")).toBeTruthy()
  expect(screen.getByText("Create item")).toBeTruthy()
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull()
})

it("clears search and restores rows when there are no matching filters", () => {
  render(<DataTable columns={columns} data={[{ name: "Alpha" }]} empty="No items yet" search={{ label: "Search items" }} />)
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "Beta" } })
  expect(screen.getByText("No matching filters")).toBeTruthy()
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }))
  expect(screen.getByRole("cell", { name: "Alpha" })).toBeTruthy()
})

it("displays the full error and invokes its retry action", () => {
  const retry = vi.fn()
  render(<ErrorAlert onRetry={retry}>Unable to load items. The server returned an unexpected response.</ErrorAlert>)
  expect(screen.getByRole("alert").querySelector("[data-slot=alert-title]")?.classList.contains("line-clamp-1")).toBe(false)
  fireEvent.click(screen.getByRole("button", { name: "Retry" }))
  expect(retry).toHaveBeenCalledTimes(1)
})
