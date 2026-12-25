import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  build: {
    outDir: '../internal/api/dist',
    emptyOutDir: true,
    // Keep the React runtime stable across page edits. Leave feature code
    // (including charts) in the routes that actually request it.
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [{
            name: 'react-runtime',
            test: /[\\/]node_modules[\\/](react-dom|react|scheduler)[\\/]/,
          }],
        },
      },
    },
  },
  server: {
    proxy: {
      '/api': 'http://localhost:8080',
    }
  }
})
