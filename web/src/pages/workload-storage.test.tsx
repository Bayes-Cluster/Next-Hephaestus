import { describe, expect, it } from "vitest"
import { readStorageForm } from "./workload-create"

// The env vars, secret-backed env and volume mounts of a create form become the workload's
// environment and storage: names are validated, blank rows are skipped, and the read-only
// checkbox rides along.
describe("readStorageForm", () => {
  const form = (...rows: [string, string][]) => {
    const data = new FormData()
    for (const [name, value] of rows) data.append(name, value)
    return data
  }

  it("collects env vars and skips blank rows", () => {
    const data = form(["env_name", "KEY"], ["env_value", "1"], ["env_name", ""], ["env_value", "ignored"])
    expect(readStorageForm(data)).toEqual({ env: { KEY: "1" } })
  })

  it("rejects an env name that is not an identifier", () => {
    const data = form(["env_name", "bad name"], ["env_value", "1"])
    expect(() => readStorageForm(data)).toThrow(/must start with a letter or underscore/)
  })

  it("collects volume mounts with the read-only flag", () => {
    const data = new FormData()
    data.append("mount_volume", "cache")
    data.append("mount_path", "/cache")
    data.append("mount_read_only", "0")
    data.append("mount_volume", "")
    data.append("mount_path", "")
    expect(readStorageForm(data)).toEqual({ mounts: [{ type: "vol", name: "cache", mount_path: "/cache", read_only: true }] })
  })

  // Only the checked boxes reach the form, and each carries its row: with two mounts where
  // only the second is read-only, the flags land on the right rows.
  it("pairs read-only flags with their own rows", () => {
    const data = new FormData()
    data.append("mount_volume", "cache")
    data.append("mount_path", "/cache")
    data.append("mount_volume", "models")
    data.append("mount_path", "/models")
    data.append("mount_read_only", "1")
    expect(readStorageForm(data)).toEqual({ mounts: [
      { type: "vol", name: "cache", mount_path: "/cache", read_only: false },
      { type: "vol", name: "models", mount_path: "/models", read_only: true },
    ] })
  })

  it("refuses a mount without a volume or an absolute path", () => {
    expect(() => readStorageForm(form(["mount_volume", "cache"], ["mount_path", "cache"]))).toThrow(/absolute mount path/)
    expect(() => readStorageForm(form(["mount_volume", ""], ["mount_path", "/cache"]))).toThrow(/Select a volume/)
  })

  it("passes secret names through and returns nothing when the form is empty", () => {
    expect(readStorageForm(form(["env_secret", "lake-creds"]))).toEqual({ env_secrets: ["lake-creds"] })
    expect(readStorageForm(new FormData())).toEqual({})
  })
})
