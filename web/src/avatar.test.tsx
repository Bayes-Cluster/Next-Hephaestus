import "@testing-library/jest-dom/vitest"
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react"
import { StrictMode } from "react"
import { afterEach, expect, test, vi } from "vitest"
import { UserAvatar } from "./components/user-avatar"
import { gravatarURL, useAvatarInit } from "./lib/avatar"

const account = { id: "alice-id", username: "alice", email: " ALICE@example.com ", avatar_seed: "permanent" }
const gravatar = "https://www.gravatar.com/avatar/ff8d9819fc0e12bf0d24892e45987e249a28dce836a85cad60e28eaaa8c6d976?d=404&s=256"

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

test("uses SHA-256 without Web Crypto and skips missing and noreply email addresses", () => {
  vi.stubGlobal("crypto", undefined)
  expect(gravatarURL(account.email)).toBe(gravatar)
  expect(gravatarURL("")).toBeUndefined()
  expect(gravatarURL("alice@noreply.example.com")).toBeUndefined()
})

test("shows Gravatar first and uses the same bundled Notionists image on error and after locking", () => {
  const { container, rerender } = render(<UserAvatar account={account} />)
  const image = () => container.querySelector("img")
  expect(image()).toHaveAttribute("src", gravatar)
  fireEvent.error(image()!)
  const fallback = image()?.getAttribute("src")
  expect(fallback).toMatch(/^data:image\/svg\+xml/)
  rerender(<UserAvatar account={{ ...account, username: "renamed", avatar_source: "notionists" }} />)
  expect(image()).toHaveAttribute("src", fallback)
})

test("initializes an unsynced avatar once under Strict Mode and skips synced accounts", async () => {
  const srcs: string[] = []
  vi.stubGlobal("Image", class {
    onload?: () => void
    set src(value: string) {
      srcs.push(value)
      queueMicrotask(() => this.onload?.())
    }
  })
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ drawImage: vi.fn() } as unknown as CanvasRenderingContext2D)
  vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockReturnValue("data:image/png;base64,aW1hZ2U=")
  const fetch = vi.fn(async () => Response.json({ avatar_source: "notionists", avatar_gitea_synced: true }))
  vi.stubGlobal("fetch", fetch)
  const locked = { ...account, avatar_source: "notionists" as const }
  function Probe({ data }: { data: typeof locked & { avatar_gitea_synced?: boolean } }) {
    useAvatarInit(data)
    return null
  }
  const view = render(<StrictMode><Probe data={locked} /></StrictMode>)
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/me/avatar/init", expect.objectContaining({
    method: "POST",
    body: JSON.stringify({ source: "notionists", image_png_base64: "aW1hZ2U=" }),
  })))
  view.rerender(<StrictMode><Probe data={{ ...locked }} /></StrictMode>)
  view.unmount()
  render(<Probe data={{ ...locked, avatar_gitea_synced: true }} />)
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(srcs).toHaveLength(1)
  expect(srcs[0]).toMatch(/^data:image\/svg\+xml/)
})
