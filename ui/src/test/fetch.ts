import { vi } from 'vitest'

type Call = { method: string; url: string; headers: Record<string, string>; body?: unknown }
type Handler = (call: Call) => Response | Promise<Response>

/** A JSON response. */
export const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

/**
 * Stands in for fetch with one handler per "METHOD /path?query". A request nothing
 * answers fails the test by name, so a page that asks for something unexpected is
 * caught and not given an empty answer. The calls are kept for the test to read.
 */
export function stubFetch(routes: Record<string, Handler>) {
  const calls: Call[] = []
  const f = vi.fn(async (url: string, init: RequestInit = {}) => {
    const call: Call = {
      method: init.method ?? 'GET',
      url,
      headers: (init.headers ?? {}) as Record<string, string>,
      body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
    }
    calls.push(call)
    const handler = routes[`${call.method} ${url}`]
    if (!handler) throw new Error(`nothing answers ${call.method} ${url}`)
    return handler(call)
  })
  vi.stubGlobal('fetch', f)
  return { calls, of: (method: string, prefix: string) => calls.filter((c) => c.method === method && c.url.startsWith(prefix)) }
}
