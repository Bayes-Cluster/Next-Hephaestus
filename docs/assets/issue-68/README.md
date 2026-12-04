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

## Artifact size availability

The catalog and detail responses use `pkg/api/artifacts.go`'s
`ArtifactVersion`, which has no total size field. Size therefore displays
`—` for empty versions, workspace and job imports, uploaded archives, and
published versions alike.

`artifact_uploads.size_bytes` records the compressed transfer length for
upload validation. It cannot represent the extracted version size or cover
versions created through other paths. `DataUsage.total_bytes` measures S3
locations or export transfers and has no artifact version association.
The browse endpoint reports individual files in a paginated directory.
Those sizes are displayed when browsing. The catalog performs no file-list
requests and does not derive totals from partial listings.

## Approval queue follow-up

The approval queue keeps the server's initial owner/name/version order.
The shared table supports sorting and 50-row client-side pagination. Approve
uses the existing action and Reject requires confirmation before posting.

The 12 artifact-focused Vitest tests and the production build passed. Vite
reported a bundle-size warning.

[Desktop catalog](catalog-desktop.png) · [Desktop detail](detail-desktop.png) ·
[Narrow catalog](catalog-narrow.png) · [Narrow detail](detail-narrow.png) ·
[Narrow file preview](files-narrow.png)
