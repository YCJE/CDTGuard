import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/web/dist',
    emptyOutDir: true,
    target: 'es2020',
    cssCodeSplit: true,
  },
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:43210',
      '/healthz': 'http://127.0.0.1:43210',
    },
  },
})
