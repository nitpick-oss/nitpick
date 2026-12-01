import type { Binding } from './types'

/** What the add form holds before it is sent. */
export type Draft = { provider: string; kind: 'user' | 'group'; selector: string; roles: string[]; deny: boolean }

/** The server takes 1 to 20 roles in one request. */
const MAX_ROLES = 20

export function canSubmit(d: Draft): boolean {
  return d.provider !== '' && d.selector.trim() !== '' && d.roles.length >= 1 && d.roles.length <= MAX_ROLES
}

/** The body the server expects. It trims the selector itself; this sends what it will keep. */
export function toRequest(d: Draft) {
  return { provider: d.provider, kind: d.kind, selector: d.selector.trim(), roles: d.roles, deny: d.deny }
}

type Described = Pick<Binding, 'provider' | 'kind' | 'selector' | 'role' | 'deny'>

/** A sentence for a binding, for a confirmation and for the list's label. */
export function summarize(b: Described): string {
  return `${b.deny ? 'Deny' : 'Give'} the ${b.kind} ${b.selector} on ${b.provider} the role ${b.role}`
}

/** Groups typed into the lookup, split on commas and spaces. */
export function groupsFrom(text: string): string[] {
  return [...new Set(text.split(/[,\s]+/).filter(Boolean))]
}

/** How an audit outcome is drawn. A word this version does not know is drawn plain. */
export function outcomeVariant(outcome: string): 'secondary' | 'outline' | 'destructive' {
  if (outcome === 'ok') return 'secondary'
  if (outcome === 'error') return 'destructive'
  return 'outline'
}
