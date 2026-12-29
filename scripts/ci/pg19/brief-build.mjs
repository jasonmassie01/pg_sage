import { isAbsolute, resolve } from 'node:path'
import { build } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

const outDir = process.env.ASTRA_PAGE_DIR
if (!outDir || !isAbsolute(outDir) || process.env.GITHUB_ACTIONS !== 'true') {
  throw new Error('Expected a separate output directory for the hosted page check')
}

await build({
  configFile: false,
  root: resolve('brief-view'),
  publicDir: false,
  plugins: [react(), tailwindcss()],
  build: { outDir, emptyOutDir: false },
})
