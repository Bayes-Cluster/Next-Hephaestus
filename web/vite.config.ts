import { fileURLToPath, URL } from "node:url"
import tailwind from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vitest/config"

const backend = process.env.HEPH_WEB_BACKEND || "http://127.0.0.1:8080"

export default defineConfig({
  plugins: [react(), tailwind()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  server: { proxy: { "/api": { target: backend, ws: true }, "/auth": backend } },
  test: { environment: "jsdom" },
})
