import { session } from './session'

/** An answer that was not a success, with what the server said. */
export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

export type Paged<T> = { items: T[]; total: number; page: number; page_size: number; pages: number }

export type Params = Record<string, string | number | undefined | null>

/** Builds a query string from the parameters that are set. */
export function query(params: Params): string {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== '') q.set(k, String(v))
  }
  const s = q.toString()
  return s ? `?${s}` : ''
}

/**
 * What the server said was wrong. The admin routes answer {"error": "..."}; the others
 * answer plain text. Either way the message is the sentence, not the JSON around it.
 */
async function failure(res: Response): Promise<ApiError> {
  const text = (await res.text()).trim()
  let message = text
  try {
    const body = JSON.parse(text) as { error?: unknown }
    if (typeof body.error === 'string' && body.error) message = body.error
  } catch {
    // Not JSON: the text is the message.
  }
  return new ApiError(res.status, message || res.statusText)
}

/** A 401 means the session ended: go and sign in again, and come back to this page. */
function signInAgain(): ApiError {
  window.location.assign(`/auth/login?next=${encodeURIComponent(window.location.pathname + window.location.search)}`)
  return new ApiError(401, 'Your session ended.')
}

/** GETs JSON with the session cookie. */
export async function getJSON<T>(path: string, params: Params = {}, signal?: AbortSignal): Promise<T> {
  const res = await fetch(path + query(params), { credentials: 'same-origin', headers: { Accept: 'application/json' }, signal })
  if (res.status === 401) throw signInAgain()
  if (!res.ok) throw await failure(res)
  return (await res.json()) as T
}

/**
 * Sends a change with the session cookie and the page's CSRF token, which the server
 * requires of any write a cookie authorizes. The answer is read as JSON, except that a
 * 204 has none.
 */
export async function sendJSON<T = void>(method: 'POST' | 'PUT' | 'PATCH' | 'DELETE', path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    credentials: 'same-origin',
    headers: { Accept: 'application/json', 'X-CSRF-Token': csrf(), ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 401) throw signInAgain()
  if (!res.ok) throw await failure(res)
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

// What the app shows for an error. The server's text is for the person only when it
// is about what they asked for; a store fault is a sentence that says nothing.
export function describe(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 403) return 'Your account does not hold the role this page needs.'
    if (err.status >= 500) return 'The server could not answer. Try again in a moment.'
    return err.message
  }
  return 'The page could not be loaded.'
}

export const csrf = () => session.csrf
