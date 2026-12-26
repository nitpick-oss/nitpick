// The server renders who is signed in into a meta tag. The page holds nothing
// else about them: what they may see is decided again by the API on every request.
export type Session = {
  name: string
  provider: string
  roles: string[]
  components: string[]
  csrf: string
  can_change_password?: boolean
  /** Other applications this account may open, which the server worked out for this page. */
  links: Link[]
}

export type Link = { name: string; url: string }

function read(): Session {
  const raw = document.querySelector<HTMLMetaElement>('meta[name="nitpick-session"]')?.content
  try {
    const s = JSON.parse(raw ?? '') as Session
    return {
      name: s.name,
      provider: s.provider,
      roles: s.roles ?? [],
      components: s.components ?? [],
      csrf: s.csrf,
      can_change_password: Boolean(s.can_change_password),
      links: s.links ?? [],
    }
  } catch {
    return { name: '', provider: '', roles: [], components: [], csrf: '', can_change_password: false, links: [] }
  }
}

export const session: Session = read()

/** Updates the in-memory CSRF token after a route that rotates the session cookie. */
export function setSessionCSRF(token: string) {
  if (token) session.csrf = token
}

export const hasComponent = (name: string) => session.components.includes(name)
export const hasRole = (role: string) => session.roles.includes(role)

/** The admin pages need the access component, which serves them, and the admin role it checks. */
export const canAdminister = () => hasComponent('access') && hasRole('admin')

/**
 * signOut returns a Promise<boolean>: true after navigating to /auth/login on
 * success (normally a redirect) or HTTP 401, false without navigating on other
 * HTTP failures or network errors.
 */
export async function signOut(navigate = (url: string) => window.location.assign(url)): Promise<boolean> {
  try {
    const res = await fetch('/auth/logout', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams({ csrf_token: session.csrf }),
      redirect: 'manual',
    })
    if (res.type !== 'opaqueredirect' && res.status !== 401 && !res.ok) return false
  } catch {
    return false
  }
  navigate('/auth/login')
  return true
}
