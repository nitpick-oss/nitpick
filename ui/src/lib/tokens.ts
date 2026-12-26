import type { AdminOptions, MachineToken } from './types'

/** What the make form holds before it is sent. */
export type TokenDraft = { component: string; name: string; role: string; days: string }

/** The longest the server lets a token last. */
export const MAX_DAYS = 3650

/** Whole days from the field, 0 for none, or null when the field is not a number the server takes. */
export function parseDays(text: string): number | null {
  const t = text.trim()
  if (t === '') return 0
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  return n <= MAX_DAYS ? n : null
}

export function canMake(d: TokenDraft): boolean {
  const name = d.name.trim()
  return d.component !== '' && d.role !== '' && name !== '' && name.length <= 100 && parseDays(d.days) !== null
}

/** The body the server expects. */
export function toTokenRequest(d: TokenDraft) {
  return { component: d.component, name: d.name.trim(), role: d.role, expires_in_days: parseDays(d.days) ?? 0 }
}

/** The roles a component's token may hold, from the options the server sent. */
export function rolesFor(options: Pick<AdminOptions, 'token_roles'>, component: string): string[] {
  return options.token_roles[component] ?? []
}

/** The components that take tokens, in a stable order. */
export function componentsOf(options: Pick<AdminOptions, 'token_roles'>): string[] {
  return Object.keys(options.token_roles).sort()
}

/** How a token stands now: its expiry decides, and a token with none does not expire. */
export function standing(t: Pick<MachineToken, 'expires_at'>, now: Date = new Date()): 'active' | 'expired' {
  return t.expires_at !== null && new Date(t.expires_at).getTime() <= now.getTime() ? 'expired' : 'active'
}

/** What a poster is told to set so the secret is not typed into a command line. */
const tokenVariables: ReadonlyMap<string, string> = new Map([
  ['insights', 'NITPICK_INSIGHTS_TOKEN'],
  ['notary', 'NITPICK_NOTARY_TOKEN'],
  ['gateway', 'NITPICK_GATEWAY_TOKEN'],
])

export function envLine(component: string, secret: string): string {
  const name = tokenVariables.get(component)
  return name ? `export ${name}=${secret}` : ''
}
