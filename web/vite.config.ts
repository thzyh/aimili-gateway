import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  build: {
    outDir: '../internal/webassets/dist',
    emptyOutDir: true,
  },
  test: {
    environment: 'happy-dom',
  },
})
