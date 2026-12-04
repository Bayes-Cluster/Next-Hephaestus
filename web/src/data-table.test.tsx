import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { DataTable, dataTableColumns } from "./components/data-table"

type Row = { name: string; kind?: string }

// Pages keep their column definitions at module scope.
const column = dataTableColumns<Row>()
const columns = [
  ...column.columns([
    column.accessor("name", { header: "Name" }),
    column.accessor("kind", { header: "Kind" }),
  ]),
]
const rows: Row[] = [{ name: "alpha", kind: "cpu" }, { name: "beta" }, { name: "gamma", kind: "gpu" }, { name: "delta", kind: "cpu" }]
const order = ["alpha", "beta", "gamma", "delta"]
const names = () => within(screen.getByRole("table")).getAllByRole("row").slice(1).map((row) => within(row).getAllByRole("cell")[0].textContent)

afterEach(cleanup)

test("a column header sorts through a button, keeps missing values last and returns to the stored order", async () => {
  render(<DataTable columns={columns} data={rows} empty="No rows" />)
  const name = screen.getByRole("columnheader", { name: "Name" })
  const kind = screen.getByRole("columnheader", { name: "Kind" })
  expect(names()).toEqual(order)
  expect(name).not.toHaveAttribute("aria-sort")
  // A native button answers Enter and Space.
  expect(within(name).getByRole("button", { name: "Name" })).toHaveAttribute("type", "button")
  fireEvent.click(within(kind).getByRole("button", { name: "Kind" }))
  await waitFor(() => expect(kind).toHaveAttribute("aria-sort", "ascending"))
  expect(names()).toEqual(["alpha", "delta", "gamma", "beta"])
  fireEvent.click(within(kind).getByRole("button", { name: "Kind" }))
  await waitFor(() => expect(kind).toHaveAttribute("aria-sort", "descending"))
  expect(names()).toEqual(["gamma", "alpha", "delta", "beta"])
  fireEvent.click(within(kind).getByRole("button", { name: "Kind" }))
  await waitFor(() => expect(kind).not.toHaveAttribute("aria-sort"))
  expect(names()).toEqual(order)
})

test("a search and a column filter narrow the rows together, and the empty state clears both", async () => {
  render(<DataTable columns={columns} data={rows} empty="No rows" search={{ label: "Search rows" }}
    toolbar={(table) => <button type="button" onClick={() => table.getColumn("kind")?.setFilterValue("gpu")}>GPU</button>} />)
  const search = screen.getByRole("searchbox", { name: "Search rows" })
  fireEvent.change(search, { target: { value: "ALP" } })
  await waitFor(() => expect(names()).toEqual(["alpha"]))
  // Nothing matches the search and the filter together.
  fireEvent.click(screen.getByRole("button", { name: "GPU" }))
  expect(await screen.findByText("No matching filters")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }))
  await waitFor(() => expect(names()).toEqual(order))
  expect(search).toHaveValue("")
})

test("an unfiltered empty table offers its primary action instead", async () => {
  const create = vi.fn()
  render(<DataTable columns={columns} data={[]} empty="No rows" search={{ label: "Search rows" }}
    emptyAction={<button type="button" onClick={create}>Add row</button>} />)
  expect(screen.getByText("No rows")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Add row" }))
  expect(create).toHaveBeenCalledOnce()
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "x" } })
  expect(screen.getByText("No matching filters")).toBeVisible()
  expect(screen.queryByRole("button", { name: "Add row" })).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }))
  expect(screen.getByText("No rows")).toBeVisible()
  expect(screen.getByRole("button", { name: "Add row" })).toBeVisible()
})

test("rows are paged in the browser and a filter returns to the first page", async () => {
  render(<DataTable columns={columns} data={rows} empty="No rows" search={{ label: "Search rows" }} pageSize={2} />)
  expect(screen.getByText("1–2 / 4")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "Next page" }))
  expect(names()).toEqual(["gamma", "delta"])
  expect(screen.getByText("3–4 / 4")).toBeVisible()
  expect(screen.getByRole("button", { name: "Next page" })).toBeDisabled()
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "a" } })
  await waitFor(() => expect(names()).toEqual(["alpha", "beta"]))
  expect(screen.getByText("1–2 / 4")).toBeVisible()
  // Without a page size every row is on one page and no pager is shown.
  cleanup()
  render(<DataTable columns={columns} data={rows} empty="No rows" />)
  expect(names()).toEqual(order)
  expect(screen.queryByRole("button", { name: "Next page" })).toBeNull()
})

test("a server-paged table passes its rows through and reports each page change", () => {
  const onChange = vi.fn()
  render(<DataTable columns={columns} data={rows.slice(2)} empty="No rows" pageSize={2} page={{ index: 1, total: 4, onChange }} />)
  expect(names()).toEqual(["gamma", "delta"])
  expect(screen.getByText("3–4 / 4")).toBeVisible()
  // Sorting and filtering would only see this page, so the table offers neither.
  expect(within(screen.getByRole("columnheader", { name: "Name" })).queryByRole("button")).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "Previous page" }))
  expect(onChange).toHaveBeenCalledExactlyOnceWith(0)
  // The rows stay as the server sent them until it answers with the new page.
  expect(names()).toEqual(["gamma", "delta"])
})
