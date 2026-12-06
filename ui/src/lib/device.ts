import { ApiError } from '@/lib/api'

/** What the server says a sign-in would make: one token for a component, at a role. */
export type DeviceGrant = { component: string; role: string }

/** A request the server holds, as an approver sees it before deciding. */
export type DevicePending = {
  user_code: string
  client_name: string
  hostname: string
  grants: DeviceGrant[]
  token_days: number
}

const ALPHABET = 'BCDFGHJKLMNPQRSTVWXZ'
const LENGTH = 8

/**
 * Reads a code as a person types or pastes it: any case, with or without the hyphen or
 * spaces. Returns null for anything that cannot be a code, so the page does not ask the
 * server (and spend one of the approver's few wrong guesses) on a typo it can see.
 */
export function readCode(text: string): string | null {
  const bare = text.replace(/[\s-]/g, '').toUpperCase()
  if (bare.length !== LENGTH) return null
  for (const ch of bare) if (!ALPHABET.includes(ch)) return null
  return `${bare.slice(0, 4)}-${bare.slice(4)}`
}

/** What a token would let the machine do, in words. */
export function describeGrant(g: DeviceGrant): string {
  const what: Record<string, string> = {
    'insights:write': 'report review findings to the insights dashboard',
    'notary:provisional': 'replay and record reviews on the notary, without clearing or replacing a finished record',
  }
  return what[`${g.component}:${g.role}`] ?? `use ${g.component} as ${g.role}`
}

/**
 * The sentence for an answer the server gave. The server's codes are for programs, and
 * a person who mistyped a code needs to be told so without being told how many guesses
 * remain.
 */
export function deviceMessage(err: unknown): string {
  if (!(err instanceof ApiError)) return 'The page could not reach the server.'
  switch (err.message) {
    case 'unknown_code':
      return 'That code is not valid, or it has expired. Run the login command again for a new one.'
    case 'slow_down':
      return 'Too many wrong codes. Wait about fifteen minutes and try again.'
    case 'already_decided':
      return 'That request was already answered.'
    case 'invalid_request':
      return 'The server did not understand the request.'
  }
  if (err.status === 403) return 'Your account does not hold the role that approves a sign-in.'
  if (err.status >= 500) return 'The server could not answer. Try again in a moment.'
  return err.message
}
