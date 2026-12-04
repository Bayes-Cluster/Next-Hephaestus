# Storage & Secrets verification

Chromium rendered the production dashboard with synthetic namespace-scoped API responses. The visual references were [Artifacts](../../template/artifacts-sheet.html) for the toolbar and table, and [Workload Inspector](../../template/workload-inspector.html) for the detail sheet.

| Viewport | Volumes | Secrets |
| --- | --- | --- |
| 1440 × 900 | [Volumes](volumes-desktop.png) | [Secrets](secrets-desktop.png) |
| 390 × 844 | [Volumes](volumes-narrow.png) | [Secrets](secrets-narrow.png), [delete confirmation](confirm-narrow.png) |

The tabs and active action share one row at both widths. At 390 px the volume table scrolls within its 356 px container and the document stays 390 px wide. The mounted job link opens the job detail sheet. Secret keys render as badges and Delete opens a confirmation.

- `npm --prefix web test -- src/dashboard.test.tsx -t 'volumes?|secrets'` passed all 8 selected tests.
- `npm --prefix web run build` passed with a Vite chunk-size warning.
