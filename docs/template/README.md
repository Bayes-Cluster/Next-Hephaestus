# Web UI Reference Templates

Standalone HTML + Tailwind reference pages illustrating [`docs/design-system.md`](../design-system.md). Open any file directly in a browser to inspect the target visual density, spacing, light/dark tokens, formatting, and interaction patterns.

- [`overview-dashboard.html`](overview-dashboard.html) — Home overview (actionable KPI cards linking to pages, compact active workloads table, formatted Group quota bars).
- [`artifacts-sheet.html`](artifacts-sheet.html) — Standard list page (`PageToolbar` max 2 rows, 6-column `DataTable`, right-side `DetailSheet`, 1 primary action + `DropdownMenu`, formatted bytes `formatBytes`).
- [`workload-inspector.html`](workload-inspector.html) — Workload detail view with live resource meters, training curve chart, and compact Log Explorer.
- [`billing-usage.html`](billing-usage.html) — Group billing & usage (4 KPI cards, daily spend/GPU-h chart, formatted ledger with usernames).
- [`cluster-gpu-fleet.html`](cluster-gpu-fleet.html) — Cluster observability (KPI cards, GPU Fleet slot trackers with threshold colors, formatted CPU/memory `63.5 cores` / `251.6 GiB`).
- [`admin-users-groups.html`](admin-users-groups.html) — Admin Users & Groups (`Tabs`, 2-row toolbar, `Badge` for roles without status dot, right-side `DetailSheet` for Group members).
- [`settings-tokens.html`](settings-tokens.html) — Platform Settings & Personal API Tokens (policy-grouped settings with human labels + formatted units + `Overridden` badge, clean Tokens table).
