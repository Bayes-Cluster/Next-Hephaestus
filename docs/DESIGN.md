---
version: alpha
name: Hephaestus Precision
colors:
  primary: "oklch(0.5 0.19 262)"
  light:
    canvas: "oklch(0.968 0.004 255)"
    surface: "oklch(1 0 0)"
    sunken: "oklch(0.945 0.006 255)"
    ink: "oklch(0.18 0.012 260)"
    ink-2: "oklch(0.46 0.014 260)"
    line: "oklch(0.885 0.006 255)"
    line-strong: "oklch(0.62 0.012 260)"
    accent: "oklch(0.5 0.19 262)"
    accent-ink: "oklch(0.42 0.19 262)"
    accent-wash: "oklch(0.955 0.025 262)"
    on-accent: "oklch(1 0 0)"
    positive: "oklch(0.52 0.14 155)"
    warning: "oklch(0.6 0.15 70)"
    danger: "oklch(0.5 0.2 25)"
    neutral: "oklch(0.48 0.01 260)"
    chart-1: "oklch(0.5 0.19 262)"
    chart-2: "oklch(0.56 0.15 165)"
    chart-3: "oklch(0.62 0.16 70)"
    scrim: "oklch(0.18 0.012 260 / 0.28)"
  dark:
    canvas: "oklch(0.155 0.008 260)"
    surface: "oklch(0.19 0.01 260)"
    sunken: "oklch(0.225 0.012 260)"
    ink: "oklch(0.95 0.004 255)"
    ink-2: "oklch(0.7 0.012 260)"
    line: "oklch(1 0 0 / 0.1)"
    line-strong: "oklch(1 0 0 / 0.24)"
    accent: "oklch(0.68 0.16 262)"
    accent-ink: "oklch(0.76 0.12 262)"
    accent-wash: "oklch(0.68 0.16 262 / 0.14)"
    on-accent: "oklch(0.15 0.01 260)"
    positive: "oklch(0.76 0.14 155)"
    warning: "oklch(0.8 0.14 78)"
    danger: "oklch(0.7 0.18 25)"
    neutral: "oklch(0.7 0.01 260)"
    chart-1: "oklch(0.68 0.16 262)"
    chart-2: "oklch(0.7 0.15 165)"
    chart-3: "oklch(0.76 0.15 78)"
    scrim: "oklch(0 0 0 / 0.6)"
typography:
  page-title:
    fontFamily: IBM Plex Sans
    fontSize: 1.375rem
    fontWeight: 600
    lineHeight: 1.2
  section-title:
    fontFamily: IBM Plex Sans
    fontSize: 0.875rem
    fontWeight: 600
    lineHeight: 1.5
  dialog-title:
    fontFamily: IBM Plex Sans
    fontSize: 1rem
    fontWeight: 600
    lineHeight: 1.4
  sheet-title:
    fontFamily: IBM Plex Mono
    fontSize: 1rem
    fontWeight: 500
    lineHeight: 1.4
  body:
    fontFamily: IBM Plex Sans
    fontSize: 0.8125rem
    fontWeight: 400
    lineHeight: 1.5
  metadata:
    fontFamily: IBM Plex Sans
    fontSize: 0.75rem
    fontWeight: 400
    lineHeight: 1.5
  metric:
    fontFamily: IBM Plex Mono
    fontSize: 1.5rem
    fontWeight: 500
    lineHeight: 1.1
rounded:
  control: 5px
  surface: 6px
spacing:
  control-gap: 8px
  section-gap: 10px
  panel-padding: 16px
  canvas-padding: 24px
components:
  button-primary:
    backgroundColor: "{colors.primary}"
    textColor: "{colors.light.on-accent}"
    rounded: "{rounded.control}"
    height: 32px
  button-primary-dark:
    backgroundColor: "{colors.dark.accent}"
    textColor: "{colors.dark.on-accent}"
    rounded: "{rounded.control}"
    height: 32px
  table-header:
    height: 32px
  table-row:
    height: 36px
---

## Overview

Precision is the design for the Hephaestus engineering console. Cool paper surfaces, hairline dividers, cobalt accents, and aligned data make workloads and infrastructure easy to scan. The static HTML references define the target for the dashboard. [Template index](template/README.md)

## Colors

Use canvas for the workspace, surface for panels and sheets, and sunken for table headers and inset controls. Apply ink to primary content and ink-2 to metadata. Use the matching light or dark token group throughout a screen.

Use cobalt for primary actions, focus, selection, and the leading chart series. Reserve positive, warning, danger, and neutral for status meaning. Pair status dots and chart colors with readable labels. [Reference CSS](template/reference.css)

## Typography

IBM Plex Sans carries interface text. IBM Plex Mono carries metrics, quantities, identifiers, and logs. Use tabular numerals and right alignment for comparable numeric columns.

At a 16 px root, the scale is 24 px for metric values, 22 px for page titles, 16 px for sheet and dialog titles, 14 px for section titles, 13 px for body text, and 12 px for metadata. Distinguish nearby levels with weight and spacing.

## Layout

Use a 232 px desktop navigation rail, a centered canvas up to 96 rem wide, and 24 px canvas padding and major gaps. Keep toolbars within two rows. Place related filters together and make one primary action easy to find.

Keep detail sheets on the right, with 520 px for standard inspection and 672 px for wider views such as run comparisons. A standard sheet docks beside the list from 1400 px, a wide one from 1640 px; below its docking width a sheet overlays the canvas and keeps its shadow. A docked sheet never covers the canvas, and the canvas never moves or resizes: it gives up only the room the sheet would cover. Follow the template's narrow-screen layout. [Workload list and detail](template/workload-list-detail.html)

## Elevation & Depth

Use 1 px borders and subtle surface changes for hierarchy. Use a scrim for modal dialogs and reserve shadows for floating surfaces.

## Shapes

Use 5 px corners for controls and 6 px for panels. Use circles for status dots and avatars.

## Motion & Micro-interaction

Use 140 ms control transitions with `cubic-bezier(0.22, 1, 0.36, 1)` for hover and focus. Keep keyboard focus visible and respect reduced-motion preferences.

## Voice & Content Strategy

Use short action labels and names that identify the resource. Explain consequences at the point of confirmation. Place validation messages near the relevant field and give errors a recovery action where available.

## Components

- Use `DataTable` for lists. Keep rows to one primary action plus `DropdownMenu`. See `@template/workload-list-detail.html`.
- Use `DetailSheet` for resource inspection. Put identity and status above tabs and detailed content. See `@template/workload-inspector.html`.
- Group complex forms with dividers and spacing. Keep submission actions at the end of the form. See `@template/workload-create.html`.
- Use `ConfirmDialog` for destructive actions and `ErrorAlert` for request errors. See `@template/interaction-states.html`.
- Use one divided metric strip, compact quota meters, and labeled charts. See `@template/overview-dashboard.html` and `@template/billing-usage.html`.

## Do's and Don'ts

- Format bytes, memory, CPU, VRAM, durations, timestamps, and credits through `web/src/lib/format.ts`. Display human-readable quantities and units.
- Use shared `components/ui/*` controls in `web/src`. Avoid raw HTML form controls and `window.confirm()`.
- Put item details in a right-side sheet. Keep destructive or secondary row actions in the overflow menu.
- Check light and dark themes, narrow layouts, keyboard focus, and relevant loading, empty, error, and submission states when reviewing UI changes.
