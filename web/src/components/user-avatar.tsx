import { useMemo, useState } from "react"
import { gravatarURL, notionistsAvatar } from "@/lib/avatar"
import type { AvatarAccount } from "@/lib/types"
import { cn } from "@/lib/utils"

export function UserAvatar({ account, className }: { account: AvatarAccount; className?: string }) {
  const candidate = account.avatar_source === "notionists" ? undefined : account.avatar_url || gravatarURL(account.email)
  const [failed, setFailed] = useState<string>()
  const seed = account.avatar_seed || account.username
  const fallback = useMemo(() => notionistsAvatar({ username: seed }), [seed])
  const src = candidate && failed !== candidate ? candidate : fallback
  return <img alt="" src={src} onError={() => { if (src === candidate) setFailed(src) }}
    className={cn("size-8 shrink-0 rounded-full bg-muted object-cover", className)} />
}
