import { vi } from 'vitest'

/**
 * Loads a module as if the server had rendered this session into the page. The
 * session is read once when its module is first imported, so each call starts the
 * modules over and sets the meta tag first.
 */
export async function asSession<T>(roles: string[], components: string[], load: () => Promise<T>, links: { name: string; url: string }[] = []): Promise<T> {
  document.head.querySelectorAll('meta[name="nitpick-session"]').forEach((m) => m.remove())
  const meta = document.createElement('meta')
  meta.name = 'nitpick-session'
  meta.content = JSON.stringify({ name: 'pat', provider: 'oidc', roles, components, csrf: 'tok', links })
  document.head.append(meta)
  vi.resetModules()
  return load()
}
