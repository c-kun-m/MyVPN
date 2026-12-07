import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// Preserve the browser-visible Host so the API can verify the request Origin.
const proxy = { '/api': { target: 'http://127.0.0.1:8080', changeOrigin: false } }

export default defineConfig({
  base: './',
  plugins: [react()],
  server: { host: '127.0.0.1', port: 5173, strictPort: true, proxy },
  preview: { host: '127.0.0.1', port: 4173, strictPort: true, proxy },
})
