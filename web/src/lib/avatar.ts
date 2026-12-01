import { createAvatar } from "@dicebear/core"
import * as notionists from "@dicebear/notionists"
import { useEffect, useRef, useState } from "react"
import { ApiError, get, request } from "@/lib/api"
import type { AvatarAccount, AvatarSource, AvatarState } from "@/lib/types"

export function notionistsAvatar(account: AvatarAccount) {
  return createAvatar(notionists, { seed: account.avatar_seed || account.username, backgroundColor: ["f4f4f5"] }).toDataUri()
}

function loadImage(src: string, anonymous = false): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const image = new Image()
    if (anonymous) image.crossOrigin = "anonymous"
    const timer = window.setTimeout(() => {
      image.onload = image.onerror = null
      reject(new Error("Avatar image timed out"))
    }, 2500)
    image.onload = () => { window.clearTimeout(timer); resolve(image) }
    image.onerror = () => { window.clearTimeout(timer); reject(new Error("Avatar image unavailable")) }
    image.src = src
  })
}

function toPNG(image: HTMLImageElement) {
  const canvas = document.createElement("canvas")
  canvas.width = canvas.height = 256
  const ctx = canvas.getContext("2d")
  if (!ctx) throw new Error("Canvas unavailable")
  ctx.drawImage(image, 0, 0, 256, 256)
  return canvas.toDataURL("image/png").split(",")[1]
}

export async function initializeAvatar(account: AvatarAccount, endpoint: string): Promise<AvatarState> {
  let source: AvatarSource = account.avatar_source || "notionists"
  let png: string | undefined
  const url = account.avatar_source === "notionists" || account.avatar_url ? undefined : account.gravatar_url
  if (url) {
    const image = await loadImage(url, true).catch(() => undefined)
    if (image) {
      source = "gravatar"
      try {
        png = toPNG(image)
      } catch {
        // The server can try fetching the image if canvas export is unavailable.
      }
    } else if (!account.avatar_source && await loadImage(url).catch(() => undefined)) {
      source = "gravatar"
    }
  }
  if (source === "notionists") png = toPNG(await loadImage(notionistsAvatar(account)))
  const response = await request(endpoint, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ source, image_png_base64: png }),
  })
  return response.json()
}

export function useAvatarInit(account: AvatarAccount) {
  const attempted = useRef<string>(undefined)
  const [result, setResult] = useState<{ id: string; avatar: AvatarState }>()

  useEffect(() => {
    const { id, avatar_seed, avatar_source, avatar_gitea_synced } = account
    if (!id || !avatar_seed || attempted.current === id || (avatar_source && avatar_gitea_synced)) return
    attempted.current = id
    void initializeAvatar(account, "/api/v1/me/avatar/init")
      .catch((error: unknown) => {
        if (error instanceof ApiError && error.status === 409) return get<AvatarState>("/api/v1/me")
        return undefined
      })
      .then((avatar) => { if (avatar) setResult({ id, avatar }) })
      .catch(() => {})
  }, [account])

  return result && result.id === account.id && !account.avatar_gitea_synced ? result.avatar : undefined
}
