import { ArrowRight } from "lucide-react"
import { useEffect } from "react"
import { useLocation } from "react-router"
import { Brand } from "@/components/brand"
import { ThemeSwitcher } from "@/components/theme-switcher"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader } from "@/components/ui/card"

export function SignIn({ dark, onTheme }: { dark: boolean; onTheme: () => void }) {
  const { pathname, search, hash } = useLocation()
  const next = pathname + search + hash
  useEffect(() => {
    document.title = "Sign in | Hephaestus"
  }, [])
  return <main className="relative flex min-h-dvh items-center justify-center overflow-x-hidden px-4 py-10 sm:px-6 lg:px-8">
    <svg aria-hidden="true" viewBox="0 0 560 300" fill="none"
      className="pointer-events-none absolute left-1/2 top-1/2 w-[min(35rem,120vw)] -translate-x-1/2 -translate-y-1/2 select-none stroke-border">
      <path d="M9 221 66 164h98l55 55-55 55H66Z M341 81l55-55h98l57 57-57 57h-98Z" strokeDasharray="5 6" />
      <path d="m29 221 44-44h84l44 44-44 44H73Z M359 83l44-44h84l44 44-44 44h-84Z" className="fill-muted" />
      <path d="m48 221 33-33h68l33 33-33 33H81Z M378 83l33-33h68l33 33-33 33h-68Z" />
    </svg>
    <div className="absolute top-4 right-4 z-20 sm:top-6 sm:right-6">
      <ThemeSwitcher dark={dark} onTheme={onTheme} />
    </div>
    <Card className="z-10 w-full max-w-sm">
      <CardHeader className="gap-5">
        <Brand />
        <h1 className="text-title leading-tight font-semibold tracking-tight">Sign in to Hephaestus</h1>
      </CardHeader>
      <CardContent>
        <Button asChild className="w-full">
          <a href={`/auth/login?next=${encodeURIComponent(next)}`}>Sign in with OAuth2 <ArrowRight /></a>
        </Button>
      </CardContent>
    </Card>
  </main>
}
