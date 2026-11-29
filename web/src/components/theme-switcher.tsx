import { Moon, Sun } from "lucide-react"
import { Button } from "@/components/ui/button"

export function ThemeSwitcher({ dark, onTheme }: { dark: boolean; onTheme: () => void }) {
  const label = dark ? "Use light theme" : "Use dark theme"
  return <Button size="icon-sm" variant="ghost" aria-label={label} title={label} onClick={onTheme}>{dark ? <Sun /> : <Moon />}</Button>
}
