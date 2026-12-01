// `npm run mock`: the hub UI against sample data, with no server and no database.
//
// It wraps the real Vite config and adds a dev-only plugin that fakes the signed-in
// session the server renders into the page and answers the API from routes.ts. It
// applies to `vite` and never to `vite build`, and nothing under dev/ is imported by
// the app, so none of it reaches the binary.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { defineConfig, mergeConfig, type Plugin } from 'vite'
import base from '../vite.config.ts'
import { session } from './fixtures.ts'
import { createMock, parseBody } from './routes.ts'

function mockHub(): Plugin {
  const mock = createMock()
  return {
    name: 'nitpick-mock-hub',
    apply: 'serve',
    configureServer(server) {
      server.httpServer?.once('listening', () => {
        const local = server.resolvedUrls?.local[0]?.replace('/ui/assets/', '/ui/')
        if (local) server.config.logger.info(`\n  Mock hub, signed in as ${session.name} with every role. Open ${local}\n`)
      })

      server.middlewares.use(async (req, res, next) => {
        const url = new URL(req.url ?? '/', 'http://mock')

        if (url.pathname.startsWith('/v1/')) {
          let body: unknown
          if (req.method !== 'GET') {
            const chunks: Buffer[] = []
            for await (const c of req) chunks.push(c as Buffer)
            const read = parseBody(Buffer.concat(chunks).toString())
            if (!read) {
              server.config.logger.warn(`mock: ${req.method} ${url.pathname} sent a body that is not JSON`)
              res.statusCode = 400
              res.setHeader('Content-Type', 'application/json')
              res.end(JSON.stringify({ error: `the request body for ${req.method} ${url.pathname} is not JSON` }))
              return
            }
            body = read.body
          }
          const reply = mock.answer(req.method ?? 'GET', url, body)
          if (!reply) {
            // Say which route has no sample data, in the browser and in this terminal.
            server.config.logger.warn(`mock: nothing answers ${req.method} ${url.pathname}`)
            res.statusCode = 404
            res.setHeader('Content-Type', 'application/json')
            res.end(JSON.stringify({ error: `the mock has no sample data for ${req.method} ${url.pathname}` }))
            return
          }
          res.statusCode = reply.status
          if (reply.body === undefined) return void res.end()
          res.setHeader('Content-Type', 'application/json')
          res.end(JSON.stringify(reply.body))
          return
        }

        // A page of the app: the shell the server would send, with the session in its head.
        if (url.pathname.startsWith('/ui/') && !url.pathname.startsWith('/ui/assets/') && (req.headers.accept ?? '').includes('text/html')) {
          const html = readFileSync(path.resolve(import.meta.dirname, '../index.html'), 'utf8')
          const meta = `<meta name="nitpick-session" content='${JSON.stringify(session)}'>`
          res.setHeader('Content-Type', 'text/html')
          res.end(await server.transformIndexHtml(url.pathname, html.replace('<head>', `<head>${meta}`)))
          return
        }
        next()
      })
    },
  }
}

export default defineConfig(mergeConfig(base, { plugins: [mockHub()], server: { host: '127.0.0.1' } }))
