# Web UI Reference Templates

Static pages that show the target design of the Hephaestus web console: tokens, density, layout and interaction patterns. They are plain HTML and CSS with no build step. Open any file in a browser; the theme button in the rail switches between light and dark.

- [`overview-dashboard.html`](overview-dashboard.html) — Home overview: metric strip, running workloads, needs-attention list, quota meters.
- [`workload-list-detail.html`](workload-list-detail.html) — Standard list page with a right-side detail sheet: page header, segmented tabs, one filter row, vitals, and tabs for overview, metrics, logs and files.
- [`workload-inspector.html`](workload-inspector.html) — The wide job sheet with run comparison on the Metrics tab.
- [`artifacts-list-detail.html`](artifacts-list-detail.html) — Artifacts list with the version sheet.
- [`cluster-gpu-fleet.html`](cluster-gpu-fleet.html) — Cluster observability: metric strip, GPU fleet tiles filled to their utilization, queue table.
- [`billing-usage.html`](billing-usage.html) — Group billing: metric strip, daily usage chart, usage breakdown and ledger.
- [`admin-people.html`](admin-people.html) — Admin People: users table, groups table, group members sheet.
- [`admin-governance.html`](admin-governance.html) — Admin Governance: platform settings and artifact approvals.
- [`personal-settings.html`](personal-settings.html) — The account dialog with API tokens, shown over the overview.

- [Workload creation](workload-create.html) — Job, Workflow, and DevPod submission forms.
- [Storage](storage-browser.html) — Volumes, directory browsing, sources, exports, and data deletion.
- [DevPods](devpods.html) — Running and stopped sessions, with state-specific actions.
- [Secrets](secrets.html) — Masked value entry, partial updates, and replacement.
- [Admin Catalog](admin-catalog.html) — Images and flavors, with editing examples.
- [Finance](billing-admin.html) — Rate cards, rate history, balances, and credit top-ups.
- [Interaction states](interaction-states.html) — Empty, filtered, loading, error, validation, submission, and confirmation states.

The interactive examples use sample data and local UI controls to demonstrate each flow.

[`reference.css`](reference.css) holds the tokens and the shared components every page uses.

These pages show the Precision redesign described in [DESIGN.md](../DESIGN.md).
