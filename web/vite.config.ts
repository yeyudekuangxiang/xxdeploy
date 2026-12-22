import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// 开发时：先以 -dev 启动 Go 服务（127.0.0.1:5080），再 npm run dev。
export default defineConfig({
  plugins: [vue()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/api': { target: 'http://127.0.0.1:5080', changeOrigin: false },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 2000,
  },
})
