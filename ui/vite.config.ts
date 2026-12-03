import { readFileSync } from 'node:fs'
import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin } from 'vitest/config'

// The server's pages name the logo as their tab icon and sign-in logo, and
// internal/server/uibuild refuses a build without it. No component draws it, so
// importing it from one is not a way to keep it: the file would vanish with the
// last import, as it did when the sidebar moved to the mark. It is emitted here
// by name instead, and still gets its content hash from assetFileNames below.
function serverLogo(): Plugin {
  return {
    name: 'nitpick-server-logo',
    apply: 'build',
    generateBundle() {
      this.emitFile({ type: 'asset', name: 'logo.svg', source: readFileSync(path.resolve(import.meta.dirname, 'src/assets/logo.svg')) })
    },
  }
}

// The server serves every built file from /ui/assets/ under the name Vite gives
// it, so each name carries a hash of its content and the server may cache it for
// good. internal/server/uibuild copies the files into the directory the Go
// binary embeds and writes the manifest that says which is which.
export default defineConfig({
  base: '/ui/assets/',
  plugins: [react(), tailwindcss(), serverLogo()],
  resolve: { alias: { '@': path.resolve(import.meta.dirname, './src') } },
  // A zone west of UTC, because the server counts days in UTC and a label read in the reader's own zone is
  // a day early there. A suite run in UTC passes with that fault in, which the label tests were checked against.
  test: { environment: 'jsdom', setupFiles: ['./src/test/setup.ts'], css: false, env: { TZ: 'America/Los_Angeles' } },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    cssCodeSplit: false,
    assetsInlineLimit: 0, // no data: URIs, which the page's policy does not allow
    modulePreload: { polyfill: false },
    rollupOptions: {
      input: { app: path.resolve(import.meta.dirname, 'src/main.tsx'), theme: path.resolve(import.meta.dirname, 'src/theme.ts') },
      output: {
        entryFileNames: '[name].[hash].js',
        chunkFileNames: 'chunk.[name].[hash].js',
        assetFileNames: (info) => (info.names.some((n) => n.endsWith('.css')) ? 'app.[hash][extname]' : 'asset.[name].[hash][extname]'),
      },
    },
  },
})
