import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'
import { writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

function emitVersionPlugin() {
  return {
    name: 'mpgo-emit-version',
    closeBundle() {
      const version = process.env.MOVIEPILOT_WEB_VERSION || 'v1.0.0'
      try {
        writeFileSync(resolve(__dirname, 'dist-next', 'version.txt'), `${version}\n`, 'utf8')
      } catch {
        // ignore if outDir not created (e.g. test mode)
      }
    },
  }
}

export default defineConfig({
  plugins: [vue(), emitVersionPlugin()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  build: {
    outDir: 'dist-next',
    emptyOutDir: true,
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks: {
          vendor: ['vue', 'vue-router', 'pinia'],
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': { target: 'http://127.0.0.1:3000', changeOrigin: true },
      '/ui': { target: 'http://127.0.0.1:3000', changeOrigin: true },
    },
  },
})
