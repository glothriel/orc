import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// The build lands in cmd/orc/dist, embedded into the orc binary
// (go build -tags embedfront). "npm run dev" proxies the API to orc dev.
export default defineConfig({
  plugins: [react()],
  build: { outDir: '../cmd/orc/dist', emptyOutDir: true },
  server: { proxy: { '/api': 'http://localhost:8080' } },
})
