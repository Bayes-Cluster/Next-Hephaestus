# Issue #68 browser verification

The local production build used a mock API and upload endpoint. The desktop
viewport was 1440 × 900 and the narrow viewport was 390 × 844.

- Compared the two-row catalog toolbar, compact table, right-side detail, and
  version action layout with the Artifacts Sheet template. Compared the file
  preview surface with the Artifacts Sheet and Workload Inspector templates.
- Opened artifact details with Enter and reloaded the selected URL to restore
  the sheet. Opened the version menu with Enter, selected Upload archive, and
  exercised the archive PUT and import confirmation. Observed Importing change
  to Imported and Browse become available.
- Opened Browse, entered a folder, and selected a file with the keyboard.
  Confirmed the breadcrumb, selected row, 2 KiB size, and JSON preview. Escape
  closed each layer after its exit animation. The document stayed 390 px wide.
- The Artifact API supplies no version size, so the catalog uses the missing
  value marker for Size. File sizes come from the browse endpoint.

The 12 artifact-focused Vitest tests and the production build passed. Vite
reported a bundle-size warning.

[Desktop catalog](catalog-desktop.png) · [Desktop detail](detail-desktop.png) ·
[Narrow catalog](catalog-narrow.png) · [Narrow detail](detail-narrow.png) ·
[Narrow file preview](files-narrow.png)
