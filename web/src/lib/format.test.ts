import { expect, it } from "vitest"
import { duration, formatCredits, quantity } from "./format"

it("shows seconds for short jobs and the remainder for minute-long jobs", () => {
  expect(duration(0)).toBe("0s")
  expect(duration(12_000)).toBe("12s")
  expect(duration(225_000)).toBe("3m 45s")
})

it("distinguishes empty quantities and credits from zero", () => {
  expect(quantity(" ")).toBeNaN()
  expect(quantity("0")).toBe(0)
  expect(formatCredits(undefined)).toBe("—")
  expect(formatCredits(0)).toBe("0 credits")
})

it("uses the singular credit unit", () => {
  expect(formatCredits(1_000_000)).toBe("1 credit")
})

it("chooses the credit unit from the displayed amount", () => {
  expect(formatCredits(1_000_001, "credits", { compact: true })).toBe("1 credit")
  expect(formatCredits(-1_000_001, "credits", { compact: true })).toBe("-1 credit")
  expect(formatCredits(1_010_000, "credits", { compact: true })).toBe("1.01 credits")
  expect(formatCredits(1_000_001)).toBe("1.000001 credits")
})
