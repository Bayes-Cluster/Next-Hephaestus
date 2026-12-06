# Next-Hephaestus Web Design System

This specification defines the visual tokens, formatting rules, layout patterns, and component conventions for the Next-Hephaestus Web Console (`web/src/`). All UI changes and PRs must follow this document and match the reference templates in [`docs/template/`](template/README.md).

---

## 1. Design Principles

1. **Compact Infrastructure Console**: Aim for the visual density and clarity of a cloud observability / compute console — crisp hairlines, subtle surface contrast, compact `13px` data rows, tabular numbers, and zero decorative clutter.
2. **Zero Instructional Prose**: Keep UI labels short and operational. Do not put explanatory paragraphs or marketing copy inside pages or cards.
3. **Human-First Data, Never Raw Internals**: End users must never see raw Kubernetes quantities (`263847120Ki`, `63500m`), raw byte counts (`1,048,576 B`), raw `micros`, or raw RFC 1123 IDs as primary labels.
4. **One Pattern Per Problem**: Every detail view uses a right-side `DetailSheet`; every list uses `DataTable`; every destructive action uses `ConfirmDialog`; every input uses `components/ui/*`.

---

## 2. Design Tokens (`web/src/index.css`)

### 2.1 Color & Surface Hierarchy (OKLCH)

Use a `zinc` neutral canvas with slightly tinted page background (`--canvas`) and elevated white/charcoal cards (`--card`) separated by `1px` borders (`--border`). Add a restrained brand accent for primary interactive focus and explicit semantic status tokens.

| Token | Light Mode | Dark Mode | Usage |
| --- | --- | --- | --- |
| `--background` | `oklch(0.985 0.002 247)` | `oklch(0.13 0.004 260)` | Page canvas (subtle off-white / deep charcoal) |
| `--card` | `oklch(1 0 0)` | `oklch(0.17 0.005 260)` | Cards, tables, sheets, popovers |
| `--sidebar` | `oklch(0.975 0.002 247)` | `oklch(0.15 0.004 260)` | Sidebar background |
| `--foreground` | `oklch(0.145 0.005 260)` | `oklch(0.96 0.003 247)` | Primary text |
| `--muted-foreground` | `oklch(0.52 0.01 260)` | `oklch(0.66 0.01 260)` | Secondary metadata, timestamps, IDs |
| `--border` | `oklch(0.90 0.004 260)` | `oklch(1 0 0 / 10%)` | 1px hairlines on cards, tables, dividers |
| `--primary` | `oklch(0.205 0.01 260)` | `oklch(0.94 0.004 247)` | Primary CTA buttons |
| `--accent-brand` | `oklch(0.55 0.18 255)` | `oklch(0.66 0.17 255)` | Active nav indicator, links, chart primary |

### 2.2 Semantic Status Tokens

Never hardcode raw Tailwind palette classes (`emerald-500/10`, `amber-500/10`, etc.) in page components. Always consume semantic status tokens:

| Semantic Role | Light (bg / fg / border) | Dark (bg / fg / border) | States |
| --- | --- | --- | --- |
| `--status-positive` | emerald tint / `oklch(0.45 0.14 155)` | emerald tint / `oklch(0.75 0.15 155)` | `running`, `ready`, `active`, `succeeded`, `completed`, `approved`, `bound`, `normal` |
| `--status-warning` | amber tint / `oklch(0.52 0.15 70)` | amber tint / `oklch(0.80 0.14 75)` | `pending`, `queued`, `waiting`, `pending_approval`, `copying`, `importing`, `warning`, `stopping`, `recovery_paused`, `terminating` |
| `--status-danger` | red tint / `oklch(0.52 0.20 25)` | red tint / `oklch(0.72 0.18 25)` | `failed`, `error`, `suspended`, `not_ready`, `rejected`, `lost`, `oom_killed`, `billing_hold` |
| `--status-info` | blue tint / `oklch(0.50 0.16 250)` | blue tint / `oklch(0.74 0.15 250)` | `public`, `group`, `admitted` |
| `--status-neutral` | zinc tint / `oklch(0.48 0.01 260)` | zinc tint / `oklch(0.70 0.01 260)` | `stopped`, `private`, `deleted`, `terminated`, `off`, `awaiting_upload` |

### 2.3 Chart Palette (≥ 3:1 Contrast on Card)

| Token | Light | Dark | Typical Series |
| --- | --- | --- | --- |
| `--chart-1` | `oklch(0.55 0.18 255)` (Blue) | `oklch(0.68 0.17 255)` | Spend / Primary loss |
| `--chart-2` | `oklch(0.56 0.15 165)` (Teal) | `oklch(0.70 0.15 165)` | GPU-hours / Eval metric |
| `--chart-3` | `oklch(0.62 0.16 70)` (Amber) | `oklch(0.76 0.15 75)` | Storage / Memory |
| `--chart-4` | `oklch(0.56 0.18 300)` (Violet) | `oklch(0.72 0.17 300)` | Secondary job comparison |
| `--chart-5` | `oklch(0.58 0.19 25)` (Coral) | `oklch(0.70 0.18 25)` | Errors / Alerts |

### 2.4 Typography & Density Scale

- **UI Sans**: `"Geist Variable", system-ui, sans-serif`
- **Monospace**: `"Geist Mono Variable", ui-monospace, monospace` — mandatory for numbers, bytes, currencies, timestamps, resource specs, IDs, commands, and logs, always paired with `tabular-nums`.
- **Type Scale**:
  - Header page title: `text-sm font-semibold` (aligned inside `h-14` topbar)
  - Section heading: `text-sm font-semibold tracking-tight`
  - KPI metric value: `text-2xl font-semibold tracking-tight font-mono tabular-nums`
  - Table cell primary: `text-[13px] font-medium text-foreground`
  - Table cell secondary (sub-line): `text-xs text-muted-foreground font-mono`
  - Table header: `text-xs font-medium text-muted-foreground`
  - Log / code block: `text-xs font-mono leading-5`
- **Radii**: `--radius: 0.5rem` (`8px` for cards/dialogs, `6px` for inputs/buttons, `9999px` for status pills).

---

## 3. Data Formatting Rules (`web/src/lib/format.ts`)

Every value rendered to users **must** pass through `web/src/lib/format.ts`. Direct rendering of raw API/Kubernetes units is forbidden.

| Data Type | Formatter | Examples (Correct) | Forbidden (Never Render) |
| --- | --- | --- | --- |
| File / Archive Size | `formatBytes(bytes)` | `0 B`, `4.2 KiB`, `18.5 MiB`, `2.40 GiB` | `1,048,576 B`, `1048576 Bi` |
| Memory (K8s qty or bytes) | `formatMemory(value)` | `512 MiB`, `16 GiB`, `251.6 GiB` | `263847120Ki`, `16,384 MiB` |
| CPU (K8s qty or millicores) | `formatCPU(value)` | `0.5 cores`, `4 cores`, `63.5 cores` | `63500m`, `4,000 mCPU` |
| GPU VRAM | `formatMemory(mib * 1024 * 1024)` | `24 GiB`, `80 GiB` | `81920 MiB VRAM` |
| Duration | `formatDuration(ms)` | `12s`, `3m 45s`, `2h 15m` | `0m` (for 40s jobs) |
| Timestamp | `formatDate(iso, { seconds? })` | `Dec 4, 18:40` (or `:12` in logs/audit) | Raw ISO / `toLocaleString()` |
| Credits / Currency | `formatCredits(micros, currency, { compact? })` | `$12.40`, `$0.0042`, `1 credit`, `12.5 credits` | `1 credits`, `0.000000 USD` in KPI |
| Missing Value | `—` (`text-muted-foreground`) | `—` | `(empty)`, `null`, `undefined`, `NaN` |

---

## 4. App Shell & Page Layout

### 4.1 Unified Shell Dimensions
- **Sidebar Header & Main Topbar**: Both strictly **`h-14` (`56px`)** with aligned `border-b`.
- **Main Container**: `mx-auto w-full max-w-7xl px-6 py-5 space-y-5` so ultra-wide displays stay scannable.
- **Topbar Controls**: Left = `SidebarTrigger` + divider + page title (or breadcrumb). Right = compact `⌘K` search button (`h-8 w-52 justify-between text-muted-foreground`), Refresh icon button (`size="icon-sm"`), Theme toggle (`size="icon-sm"`). Account menu lives **only** in the sidebar footer (never duplicated in the header).
- **Navigation Naming**: Consistent Title Case across all sidebar items (`Platform Settings`, `Cluster & GPUs`, `Artifact Approvals`); every nav item uses a distinct Lucide icon.

### 4.2 Page Toolbar (Maximum 2 Rows)
Never stack 3 rows of tabs + inputs + filter pills.
- **Row 1 (Primary Bar)**: Left = `TabsList` (when page has tabs) or section heading; Right = primary CTA button (`h-8`, `variant="default"`).
- **Row 2 (Filter Bar, optional)**: Single flex row (`flex flex-wrap items-center gap-2`) containing search `<Input className="h-8 w-60">` + compact `<Select>` / segmented filter (`h-8`), aligned on the same baseline.

### 4.3 Tables (`DataTable` Only)
- Use `DataTable` (`@tanstack/react-table`) across all list pages; do not add new `GridTable` usages.
- Outer cell padding: `first:pl-4 last:pr-4`, vertical cell padding `py-2.5`.
- Primary identifier column uses a **2-line cell**: Line 1 = `display_name` (`font-medium`), Line 2 = owner / secondary metadata (`text-xs text-muted-foreground font-mono`).
- Minimum useful columns: Never ship a 2-column sparse table (`Name` + `Status`). Always include at least 4–5 scannable columns (e.g., `Name`, `Status / Visibility`, `Specs / Latest`, `Updated`, `Actions`).
- Empty state distinguishes **"No items yet"** (shows icon + primary CTA) vs **"No matching filters"** (shows icon + "Clear filters" button).

---

## 5. Detail Views, Row Actions & Forms

### 5.1 Detail Inspection (`DetailSheet`)
- **All detail views** (Workloads, DevPods, Artifacts, Groups) open in a right-side **`DetailSheet`** (`sm:max-w-xl` or `sm:max-w-2xl` for log/file inspectors).
- **Never** append detail sections below a table after an `<hr>` divider.
- Sync selected item ID to URL query params (`?selected=<id>`) so details survive refresh and can be shared.

### 5.2 Row Action Budget & Button Hierarchy
- **Max 2 controls per table row**: At most **1 primary action** (e.g., `Open` / `Browse` / `Start`) + **1 `DropdownMenu` (`⋯`)** containing all secondary and destructive actions. Never place 4–7 buttons side-by-side in a table cell.
- **Button Hierarchy**:
  - `variant="default"`: Reserved for the single primary CTA per view/dialog (`Create`, `Save`, `Start`). Never use `default` for secondary actions like `Clone`.
  - `variant="outline"` / `variant="ghost"`: Secondary actions (`Edit`, `Clone`, `Refresh`).
  - Destructive actions (`Delete`, `Cancel`, `Terminate`, `Revoke`, `Reset`): Always styled with `text-destructive` (in menus/outline buttons) or `variant="destructive"` (inside `ConfirmDialog`).

### 5.3 Zero Raw HTML Form Controls
- **Forbidden** in `web/src/pages/` and `web/src/components/`: raw `<select>`, raw `<input>`, raw `<textarea>`, raw `<button>`, raw `<progress>`, raw `<details>`, and `window.confirm()`.
- Always use `components/ui/*` (`Select`, `Combobox`, `Input`, `Textarea`, `Button`, `Switch`, `Progress`, `Collapsible`) and shared wrappers (`FormDialog`, `ConfirmDialog`, `ErrorAlert`).

---

## 6. Component & Observability Conventions

- **`Status` vs `Badge`**:
  - `<Status value={...} />` (dot + semantic tinted pill, `rounded-full`) is strictly for **lifecycle/health states** (`running`, `queued`, `failed`, `approved`, `bound`, `stopped`). Add `animate-pulse` on the dot only for active in-progress states (`running`, `copying`, `importing`).
  - Roles (`admin`, `member`), tags, visibility (`private`, `group`, `public`), and keys use plain `<Badge variant="secondary">` or `<Badge variant="outline">` (no status dot).
- **`ErrorAlert`**: Must allow multi-line wrapping (`whitespace-normal break-words`, **no** `line-clamp-1`) and accept an optional `onRetry` action.
- **Loading States**: Use shape-matched `<Skeleton>` blocks (KPI card skeleton, table row skeleton, drawer skeleton) instead of a single generic stacked bar.
- **Telemetry & GPU Trackers**:
  - Utilization bars switch semantic color at thresholds: `< 80%` positive/brand, `80–95%` warning, `> 95%` danger.
  - GPU slots render as compact, uniform visual blocks with hover tooltips showing formatted VRAM (`24 / 80 GiB`) and utilization `%`.
- **Log Explorer & File Browser**:
  - Monospace `text-xs leading-5`, muted container (`bg-muted/50 border rounded-md`), sticky toolbar (tail selector, search/filter, wrap toggle, copy, refresh), and ANSI escape stripping.
  - File Browser opens in a wide modal (`sm:max-w-4xl`) or `DetailSheet` tab with clickable breadcrumbs, formatted file sizes (`formatBytes`), and visible active-row highlighting.

---

## 7. Frontend PR Checklist

Before merging any `web/` change, verify:
- [ ] All bytes, memory, CPU, VRAM, durations, timestamps, and credits use `web/src/lib/format.ts` (zero raw `Ki`, `m`, `B`, `micros`).
- [ ] No raw HTML `<select>`, `<input>`, `<textarea>`, `<button>`, `<progress>`, `<details>`, or `window.confirm()`.
- [ ] Header/toolbar has at most 2 rows; table rows have at most 1 primary button + `DropdownMenu`.
- [ ] Details open in a right-side `DetailSheet` (never inline below the table).
- [ ] Destructive actions use destructive styling + `ConfirmDialog`.
- [ ] Both Light and Dark themes pass contrast and alignment checks (`h-14` aligned header).
