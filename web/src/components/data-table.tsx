import { useState, type ReactNode } from "react"
import {
  columnFilteringFeature, createColumnHelper, createFilteredRowModel, createPaginatedRowModel, createSortedRowModel, filterFn_includesString,
  FlexRender, globalFilteringFeature, rowPaginationFeature, rowSortingFeature, sortFn_alphanumeric, sortFn_text, tableFeatures, useTable,
  type ColumnDef, type PaginationState, type ReactTable, type RowData,
} from "@tanstack/react-table"
import { ArrowDown, ArrowUp, ChevronsUpDown, Inbox, SearchX } from "lucide-react"
import { Pagination } from "@/components/dashboard"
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
    {(search || toolbar) && <div className="flex flex-wrap items-center gap-2">
      {search && <Input type="search" aria-label={search.label} placeholder={`${search.label}…`} value={table.state.globalFilter ?? ""}
        onChange={(event) => table.setGlobalFilter(event.target.value)} className="h-8 w-full sm:w-56" />}
      {toolbar?.(table)}
    </div>}
    <Card className="min-w-0 overflow-hidden rounded-lg py-0 shadow-xs">
      <Table>
        <TableHeader className="bg-muted/45"><TableRow>
          {table.getFlatHeaders().map((header) => {
            const { column } = header
            const sorted = column.getIsSorted()
            const align = column.columnDef.meta?.align
            // The plain-text header of a sortable column becomes one button that fills the cell.
            const label = header.isPlaceholder ? undefined : column.columnDef.header
            const sortable = typeof label === "string" && column.getCanSort()
            return <TableHead key={header.id}
              aria-sort={sorted === "asc" ? "ascending" : sorted === "desc" ? "descending" : undefined}
              className={cn(align === "right" && "text-right", sortable && "p-0")}>
              {sortable ? <Button type="button" variant="ghost" onClick={column.getToggleSortingHandler()}
                className={cn("h-10 w-full justify-start gap-1.5 rounded-none px-2 has-[>svg]:px-2 font-medium hover:bg-muted/70", align === "right" && "justify-end")}>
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
              className={cn(cell.column.columnDef.meta?.align === "right" && "text-right", cell.column.columnDef.meta?.className)}>
              {cell.column.id === "actions" && actions ? actions.render(row.original) : <FlexRender cell={cell} />}
            </TableCell>)}
          </TableRow>) : <TableRow><TableCell colSpan={table.getFlatHeaders().length} className="h-48">
            <div className="flex flex-col items-center gap-3">
              <span className="grid size-10 place-items-center rounded-lg border bg-muted text-muted-foreground [&>svg]:size-5">
                {filtered ? <SearchX /> : <Inbox />}
              </span>
              <p className="text-sm text-muted-foreground">{empty}</p>
              {filtered
                ? <Button variant="outline" size="sm" onClick={() => { table.setGlobalFilter(""); table.resetColumnFilters() }}>Clear filters</Button>
                : emptyAction}
            </div>
          </TableCell></TableRow>}
        </TableBody>
      </Table>
    </Card>
    {pageSize != null && (table.getPageCount() > 1 || pageIndex > 0) && <Pagination offset={pageIndex * pageSize} pageSize={pageSize}
      total={table.getRowCount()} onChange={(offset) => table.setPageIndex(offset / pageSize)} />}
  </div>
}
