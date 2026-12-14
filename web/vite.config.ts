import { defineConfig } from 'vite'

export default defineConfig({
  cacheDir: process.env.BC_BROWSER_TEST === '1' ? 'node_modules/.vite-browser-tests' : undefined,
  server: {
    hmr: process.env.BC_BROWSER_TEST !== '1',
    watch: { ignored: ['**/test-results/**', '**/playwright-report/**'] },
    proxy: {
      '/api': {
        target: process.env.BC_API_URL || 'http://127.0.0.1:8080',
        changeOrigin: true,
        configure(proxy) {
          proxy.on('proxyReq', (request) => request.removeHeader('origin'))
        },
      },
    },
  },
})
