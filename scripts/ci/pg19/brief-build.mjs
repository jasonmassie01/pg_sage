import { copyFile } from 'node:fs/promises'
import { isAbsolute, resolve } from 'node:path'
import { build } from 'vite'

const outDir = process.env.ASTRA_PAGE_DIR
if (!outDir || !isAbsolute(outDir) || process.env.GITHUB_ACTIONS !== 'true') {
  throw new Error('Expected a separate output directory for the hosted page check')
}

// Use the application's Vite configuration and scan its entire source tree.
// Only the HTML entry point and the separate temporary output path change.
const entry = 'brief-view/index.html'
await build({
  publicDir: false,
  build: { outDir, emptyOutDir: false, rolldownOptions: { input: resolve(entry) } },
})
await copyFile(resolve(outDir, entry), resolve(outDir, 'index.html'))
