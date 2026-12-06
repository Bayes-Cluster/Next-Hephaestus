import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { SubmitWorkflow } from "./workload-create"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

// Submitting posts the pasted manifest and hands the created workflow back.
test("submit workflow posts the manifest", async () => {
  const post = vi.fn(async (path: string, init?: RequestInit) => {
    expect(path).toBe("/api/v1/workflows")
    const body = JSON.parse(String(init?.body))
    expect(body.manifest_yaml).toContain("entrypoint:")
    expect(body.group).toBe("lab")
    expect(body.name).toBe("pipe")
    return Response.json({ name: "pipe", status: "Pending" }, { status: 201 })
  })
  vi.stubGlobal("fetch", post)
  const created = vi.fn()
  render(<SubmitWorkflow group="lab" onCreated={created} />)
  fireEvent.click(screen.getByRole("button", { name: "Submit Workflow" }))
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "pipe" } })
  fireEvent.change(screen.getByLabelText("Manifest YAML"), { target: { value: "apiVersion: argoproj.io/v1alpha1\nentrypoint: main\n" } })
  fireEvent.click(screen.getByRole("button", { name: "Submit workflow" }))
  await waitFor(() => expect(created).toHaveBeenCalledWith(expect.objectContaining({ name: "pipe" })))

  // A whitespace-only manifest passes the field's own required check and is refused by the
  // submit handler before any request.
  post.mockClear()
  fireEvent.click(screen.getByRole("button", { name: "Submit Workflow" }))
  fireEvent.change(screen.getByLabelText("Manifest YAML"), { target: { value: "   " } })
  fireEvent.click(screen.getByRole("button", { name: "Submit workflow" }))
  expect(await screen.findByText("Paste a workflow manifest.")).toBeTruthy()
  expect(post).not.toHaveBeenCalled()
})
