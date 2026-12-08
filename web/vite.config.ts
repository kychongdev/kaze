import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vitest/config"

// https://vite.dev/config/
export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": resolve(import.meta.dirname, "./src"),
    },
  },
  test: {
    // The tests cover logic that needs no page: a plain Node run is enough.
    environment: "node",
    include: ["src/**/*.test.ts"],
    alias: { "@": resolve(import.meta.dirname, "./src") },
  },
  server: {
    // In development the dashboard runs here and the API in `kaze server`.
    // The browser must see one origin, as it does in production, or the
    // session cookie and the WebSockets would not work. Set
    // KAZE_PUBLIC_URL=http://localhost:5173 so setup links point here.
    proxy: {
      "/api": {
        target: process.env.KAZE_API ?? "http://127.0.0.1:8080",
        ws: true,
      },
    },
  },
})
