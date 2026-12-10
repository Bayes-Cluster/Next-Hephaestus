import { useState, type ReactNode } from "react"
import {
  columnFilteringFeature, createColumnHelper, createFilteredRowModel, createPaginatedRowModel, createSortedRowModel, filterFn_includesString,
  FlexRender, globalFilteringFeature, rowPaginationFeature, rowSortingFeature, sortFn_alphanumeric, sortFn_text, tableFeatures, useTable,
  type ColumnDef, type PaginationState, type ReactTable, type RowData,
} from "@tanstack/react-table"
import { ArrowDown, ArrowUp, ChevronsUpDown } from "lucide-react"
import { EmptyState, PageToolbar, Pagination } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { cn } from "@/lib/utils"

const features = tableFeatures({
  columnFilteringFeature, globalFilteringFeature, rowSortingFeature, rowPaginationFeature,
  filteredRowModel: createFilteredRowModel(), paginatedRowModel: createPaginatedRowModel(), sortedRowModel: createSortedRowModel(),
  filterFns: { includesString: filterFn_includesString },
  sortFns: { text: sortFn_text, alphanumeric: sortFn_alphanumeric },
  columnMeta: {} as { align?: "right"; className?: string },
})

export type DataTable<T extends RowData> = ReactTable<typeof features, T>

// Column definitions for one row type: `const column = dataTableColumns<Tenant>()`.
export function dataTableColumns<T extends RowData>() {
  return createColumnHelper<typeof features, T>()
}

type Props<T extends RowData> = {
  // Keep the definitions at module scope. Each `cell` renders as a component, so a function defined again remounts its content.
  columns: ColumnDef<typeof features, T>[]
  // Rows in their stored order. Keep the reference stable: a new array is sorted again and returns to the first page.
  data: ReadonlyArray<T> | null | undefined
  rowId?: (row: T, index: number) => string
  empty: string
  // Offered when no row exists and nothing is filtered.
  emptyAction?: ReactNode
  enableSorting?: boolean
  // A search box over the text of each row.
  search?: { label: string }
  // Controls beside the search box. A column filter is `table.getColumn("status")?.setFilterValue(value)`.
  toolbar?: (table: DataTable<T>) => ReactNode
  // Rows per page. With `page`, the server pages the rows and the table neither sorts nor filters them.
  pageSize?: number
  page?: { index: number; total: number; onChange: (index: number) => void }
  // The last column. It is called as a function, so its content may close over state that changes on every render.
  actions?: { render: (row: T) => ReactNode }
}

const noRows: never[] = []

export function DataTable<T extends RowData>({ columns, data, rowId, empty, emptyAction, search, toolbar, pageSize, page, enableSorting = !page, actions }: Props<T>) {
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize: pageSize ?? Infinity })
  const allColumns: ColumnDef<typeof features, T>[] = actions
    ? [...columns, { id: "actions", header: "Actions", enableSorting: false, meta: { align: "right" } }] : columns
  const table = useTable<typeof features, T>({
    features, columns: allColumns, data: data ?? noRows, getRowId: rowId,
    defaultColumn: { sortUndefined: "last" },
    state: { pagination: page ? { pageIndex: page.index, pageSize: pageSize ?? Infinity } : pagination },
    onPaginationChange: page
      ? (change) => page.onChange((typeof change === "function" ? change({ pageIndex: page.index, pageSize: pageSize ?? Infinity }) : change).pageIndex)
      : setPagination,
    manualPagination: Boolean(page), rowCount: page?.total,
    enableSorting, enableColumnFilters: !page, enableGlobalFilter: !page,
  })
  const rows = table.getRowModel().rows
  const { pageIndex } = table.state.pagination
  const filtered = Boolean(table.state.globalFilter) || table.state.columnFilters.length > 0
  return <div className="grid min-w-0 gap-4">
    {(search || toolbar) && <PageToolbar filters={<>
      {search && <Input type="search" aria-label={search.label} placeholder={`${search.label}…`} value={table.state.globalFilter ?? ""}
        onChange={(event) => table.setGlobalFilter(event.target.value)} className="h-8 w-full sm:w-60" />}
      {toolbar?.(table)}
    </>} />}
    <Card className="min-w-0 overflow-hidden rounded-lg py-0">
      <Table>
        <TableHeader className="bg-sunken"><TableRow>
          {table.getFlatHeaders().map((header) => {
            const { column } = header
            const sorted = column.getIsSorted()
            const align = column.columnDef.meta?.align
            // The plain-text header of a sortable column becomes one button that fills the cell.
            const label = header.isPlaceholder ? undefined : column.columnDef.header
            const sortable = typeof label === "string" && column.getCanSort()
            return <TableHead key={header.id}
              aria-sort={sorted === "asc" ? "ascending" : sorted === "desc" ? "descending" : undefined}
              className={cn("text-ink-2", align === "right" && "text-right",
                sortable ? "p-0 first:[&>button]:pl-3 last:[&>button]:pr-3" : "first:pl-3 last:pr-3")}>
              {sortable ? <Button type="button" variant="ghost" onClick={column.getToggleSortingHandler()}
                className={cn("h-8 w-full justify-start gap-1.5 rounded-none px-3 text-xs has-[>svg]:px-3 font-medium hover:bg-sunken/70", align === "right" && "justify-end")}>
                {label}
                {sorted === "asc" ? <ArrowUp /> : sorted === "desc" ? <ArrowDown /> : <ChevronsUpDown className="text-muted-foreground/50" />}
              </Button>
                : header.isPlaceholder ? null : <FlexRender header={header} />}
            </TableHead>
          })}
        </TableRow></TableHeader>
        <TableBody>
          {rows.length ? rows.map((row) => <TableRow key={row.id}>
            {row.getAllCells().map((cell) => <TableCell key={cell.id}
              className={cn("h-9 first:pl-3 last:pr-3", cell.column.columnDef.meta?.align === "right" && "text-right", cell.column.columnDef.meta?.className)}>
              {cell.column.id === "actions" && actions ? actions.render(row.original) : <FlexRender cell={cell} />}
            </TableCell>)}
          </TableRow>) : <TableRow><TableCell colSpan={table.getFlatHeaders().length} className="h-48">
            <EmptyState title={empty} action={emptyAction} onClearFilters={filtered ? () => {
              table.setGlobalFilter("")
              table.resetColumnFilters(true)
            } : undefined} />
          </TableCell></TableRow>}
        </TableBody>
      </Table>
    </Card>
    {pageSize != null && (table.getPageCount() > 1 || pageIndex > 0) && <Pagination offset={pageIndex * pageSize} pageSize={pageSize}
      total={table.getRowCount()} onChange={(offset) => table.setPageIndex(offset / pageSize)} />}
  </div>
}
