import { createAvatar } from "@dicebear/core"
import * as notionists from "@dicebear/notionists"
import { useEffect, useRef, useState } from "react"
import { ApiError, get, request } from "@/lib/api"
import type { AvatarAccount, AvatarSource, AvatarState } from "@/lib/types"

const roundConstants = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]

function rotateRight(word: number, bits: number) {
  return (word >>> bits) | (word << (32 - bits))
}

// SHA-256 over UTF-8 works on HTTP origins where SubtleCrypto is unavailable.
function sha256(value: string) {
  const utf8 = new TextEncoder().encode(value)
  const padded = new Uint8Array(Math.ceil((utf8.length + 9) / 64) * 64)
  padded.set(utf8)
  padded[utf8.length] = 0x80
  const data = new DataView(padded.buffer)
  const bits = utf8.length * 8
  data.setUint32(padded.length - 8, Math.floor(bits / 2 ** 32))
  data.setUint32(padded.length - 4, bits)

  const hash = new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19])
  const words = new Uint32Array(64)
  for (let offset = 0; offset < padded.length; offset += 64) {
    for (let i = 0; i < 16; i++) words[i] = data.getUint32(offset + i * 4)
    for (let i = 16; i < 64; i++) {
      const [x, y] = [words[i - 15], words[i - 2]]
      const sigma0 = rotateRight(x, 7) ^ rotateRight(x, 18) ^ (x >>> 3)
      const sigma1 = rotateRight(y, 17) ^ rotateRight(y, 19) ^ (y >>> 10)
      words[i] = words[i - 16] + sigma0 + words[i - 7] + sigma1
    }
    let [a, b, c, d, e, f, g, h] = hash
    for (let i = 0; i < 64; i++) {
      const sum1 = rotateRight(e, 6) ^ rotateRight(e, 11) ^ rotateRight(e, 25)
      const choice = (e & f) ^ (~e & g)
      const temp1 = h + sum1 + choice + roundConstants[i] + words[i]
      const sum0 = rotateRight(a, 2) ^ rotateRight(a, 13) ^ rotateRight(a, 22)
      const majority = (a & b) ^ (a & c) ^ (b & c)
      const temp2 = sum0 + majority
      h = g
      g = f
      f = e
      e = (d + temp1) >>> 0
      d = c
      c = b
      b = a
      a = (temp1 + temp2) >>> 0
    }
    const block = [a, b, c, d, e, f, g, h]
    for (let i = 0; i < hash.length; i++) hash[i] += block[i]
  }
  return Array.from(hash, (word) => word.toString(16).padStart(8, "0")).join("")
}

export function gravatarURL(email?: string) {
  const normalized = email?.trim().toLowerCase()
  if (!normalized || /@noreply(?:\.|$)/.test(normalized)) return
  return `https://www.gravatar.com/avatar/${sha256(normalized)}?d=404&s=256`
}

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
  const url = account.avatar_source === "notionists" || account.avatar_url ? undefined : gravatarURL(account.email)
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
