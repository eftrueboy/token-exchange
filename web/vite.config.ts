import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/admin': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: true,
      },
      '/v1': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: true,
      },
      '/metrics': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: true,
      },
      '/healthz': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: true,
      },
    },
  },
})