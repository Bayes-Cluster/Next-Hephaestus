import { useEffect, useRef, useState } from "react"
import { Terminal } from "@xterm/xterm"
import { FitAddon } from "@xterm/addon-fit"
import "@xterm/xterm/css/xterm.css"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { resource } from "@/lib/api"

function encodeInput(bytes: Uint8Array) {
  return btoa(Array.from(bytes, (byte) => String.fromCharCode(byte)).join(""))
}

function TerminalSession({ name }: { name: string }) {
  const host = useRef<HTMLDivElement>(null)
  const [state, setState] = useState("Connecting…")

  useEffect(() => {
    if (!host.current) return
    const element = host.current
    const terminal = new Terminal({ cursorBlink: true, fontSize: 13, theme: { background: "#09090b", foreground: "#f4f4f5" } })
    const fit = new FitAddon()
    terminal.loadAddon(fit)
    terminal.open(element)
    fit.fit()

    const endpoint = new URL(`${resource("devpods", name)}/exec`, location.origin)
    endpoint.protocol = location.protocol === "https:" ? "wss:" : "ws:"
    endpoint.search = new URLSearchParams({ cols: String(terminal.cols), rows: String(terminal.rows) }).toString()
    const socket = new WebSocket(endpoint)
    function send(message: object) {
      if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message))
    }
    function resize(cols: number, rows: number) {
      send({ type: "resize", width: cols, height: rows })
    }
    function input(bytes: Uint8Array) {
      // Keep each JSON frame below the server's WebSocket read limit.
      for (let offset = 0; offset < bytes.length; offset += 64 * 1024) {
        send({ type: "stdin", data: encodeInput(bytes.subarray(offset, offset + 64 * 1024)) })
      }
    }
    let failed = false
    socket.onopen = () => {
      setState("Connected")
      resize(terminal.cols, terminal.rows)
      terminal.focus()
    }
    socket.onmessage = ({ data }) => {
      try {
        const frame = JSON.parse(data) as { type: string; data?: string; message?: string }
        if (frame.type === "stdout" && frame.data) {
          terminal.write(Uint8Array.from(atob(frame.data), (character) => character.charCodeAt(0)))
        }
        if (frame.type === "error") {
          failed = true
          setState(frame.message ?? "Terminal session failed")
        }
      } catch {
        failed = true
        setState("Invalid terminal frame")
        socket.close()
      }
    }
    socket.onerror = () => { failed = true; setState("Terminal connection failed") }
    socket.onclose = () => { if (!failed) setState("Disconnected") }
    const encoder = new TextEncoder()
    const stdin = terminal.onData((data) => input(encoder.encode(data)))
    const binary = terminal.onBinary((data) => input(Uint8Array.from(data, (character) => character.charCodeAt(0))))
    const sizes = terminal.onResize(({ cols, rows }) => resize(cols, rows))
    const observer = new ResizeObserver(() => fit.fit())
    observer.observe(element)
    return () => {
      observer.disconnect()
      stdin.dispose()
      binary.dispose()
      sizes.dispose()
      socket.onopen = socket.onmessage = socket.onerror = socket.onclose = null
      socket.close()
      terminal.dispose()
    }
  }, [name])

  return <>
    <DialogHeader>
      <DialogTitle className="break-all">Terminal · {name}</DialogTitle>
      <DialogDescription role="status">{state}</DialogDescription>
    </DialogHeader>
    <div className="min-w-0 overflow-hidden rounded-md bg-zinc-950 p-2"><div ref={host} className="h-[min(60dvh,32rem)] w-full" /></div>
  </>
}

export default function TerminalDialog({ name, onClose }: { name: string; onClose: () => void }) {
  return <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
    <DialogContent className="sm:max-w-5xl"><TerminalSession name={name} /></DialogContent>
  </Dialog>
}
