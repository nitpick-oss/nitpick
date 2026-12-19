import type { AdminOptions } from './types'

export type InviteDraft = {
  username: string
  email: string
  roles: string[]
  note: string
  days: string
  sendEmail: boolean
}

export const MAX_INVITE_DAYS = 90
export const DEFAULT_INVITE_DAYS = 7

/** Parses whole days from the field: blank uses default, 1..90 is valid, else null. */
export function parseInviteDays(text: string): number | null {
  const t = text.trim()
  if (t === '') return DEFAULT_INVITE_DAYS
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  return n >= 1 && n <= MAX_INVITE_DAYS ? n : null
}

export function canInviteAny(options: Pick<AdminOptions, 'providers' | 'local_users_enabled'>): boolean {
  if (options.local_users_enabled) return true
  return options.providers.some((p) => p !== 'password')
}

export function canCreateInvite(d: InviteDraft, options: Pick<AdminOptions, 'local_users_enabled' | 'smtp_configured'>): boolean {
  if (d.roles.length === 0) return false
  if (parseInviteDays(d.days) === null) return false
  const username = d.username.trim()
  if (username !== '' && !options.local_users_enabled) return false
  if (username.length > 100 || /[\s:]/.test(username)) return false
  if (d.sendEmail && (!options.smtp_configured || d.email.trim() === '')) return false
  return true
}

export function toInviteRequest(d: InviteDraft) {
  return {
    username: d.username.trim(),
    email: d.email.trim(),
    roles: d.roles,
    note: d.note.trim(),
    expires_in_days: parseInviteDays(d.days) ?? DEFAULT_INVITE_DAYS,
    send_email: d.sendEmail,
  }
}

export function resolveShareURL(url: string, path: string, origin: string = window.location.origin): string {
  if (url) return url
  return `${origin}${path}`
}
