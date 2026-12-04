import "@testing-library/jest-dom/vitest"
import { render, screen } from "@testing-library/react"
import { expect, it } from "vitest"
import { QueueBars } from "./overview"

it("formats quota values and preserves unavailable usage", () => {
  render(<QueueBars queue={{
    name: "vision",
    admitted_workloads: 0,
    pending_workloads: 0,
    nominal_quota: { default: { cpu: "2", memory: "1048576Ki", "nvidia.com/gpu": "8" } },
    usage: { default: { cpu: "500m", memory: "524288Ki" } },
  }} />)
  expect(screen.getByText("0.5 cores / 2 cores")).toBeInTheDocument()
  expect(screen.getByText("512 MiB / 1 GiB")).toBeInTheDocument()
  expect(screen.getByText("— / 8")).toBeInTheDocument()
  expect(screen.getByText("Usage ratio unavailable")).toBeInTheDocument()
  expect(screen.getAllByRole("progressbar")).toHaveLength(2)
})
