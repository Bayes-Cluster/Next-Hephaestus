import { useEffect, useState } from "react"

// Re-renders each minute so countdowns stay current.
export function useMinuteClock() {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 60_000)
    return () => clearInterval(id)
  }, [])
  return now
}
