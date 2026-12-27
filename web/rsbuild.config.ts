import { defineConfig } from '@rsbuild/core'
import { pluginReact } from '@rsbuild/plugin-react'

export default defineConfig({
  plugins: [pluginReact()],
  html: {
    title: 'Sub2 Hub · 线路质量监测中心',
  },
  server: {
    port: 5178,
    host: '0.0.0.0',
  },
  resolve: {
    alias: {
      '@': './src',
    },
  },
})
