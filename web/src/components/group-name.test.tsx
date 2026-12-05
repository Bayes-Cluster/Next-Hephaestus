import "@testing-library/jest-dom/vitest"
import { cleanup, render, screen } from "@testing-library/react"
import { afterEach, expect, test } from "vitest"
import { GroupName } from "@/components/dashboard"

afterEach(cleanup)

test("GroupName shows the ID that addresses an ordinary group", () => {
  render(<GroupName name="Lab" id="lab" />)
  expect(screen.getByText("Lab")).toBeVisible()
  expect(screen.getByText("lab")).toBeVisible()
})

test("GroupName hides the internal ID of a legacy group", () => {
  render(<GroupName name="Legacy Lab" id="legacy-0f1e2d3c" />)
  expect(screen.getByText("Legacy Lab")).toBeVisible()
  expect(screen.queryByText("legacy-0f1e2d3c")).not.toBeInTheDocument()
})
