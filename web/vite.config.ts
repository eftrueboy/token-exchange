import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    // Keep the browser's Host (127.0.0.1:5173) so the admin CSRF Origin check
    // (Origin.Host == r.Host) accepts /admin/login and /admin/logout.
    proxy: {
      '/admin': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: false,
      },
      '/v1': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: false,
      },
      '/metrics': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: false,
      },
      '/healthz': {
        target: 'http://127.0.0.1:18090',
        changeOrigin: false,
      },
    },
  },
})