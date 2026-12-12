import type { BudgetScope, BudgetWindow, GatewayModel, ListedModel, PriceCard } from './types'

export const WINDOWS: BudgetWindow[] = ['hour', 'day', 'week', 'month']

/** The most the server takes for a limit, a raise or a price, so the form says so before the server does. */
export const MAX_USD = 10_000_000
export const MAX_RATE = 100_000
export const MAX_RAISE_DAYS = 366

/** Dollars as a person reads them: cents for an amount, more places for a fraction of a cent. */
export function usd(v: number): string {
  if (v !== 0 && Math.abs(v) < 0.01) return `$${v.toFixed(4)}`
  return v.toLocaleString(undefined, { style: 'currency', currency: 'USD' })
}

/** A rate in dollars per million tokens, without trailing zeros. */
export function rate(v: number): string {
  return `$${Number(v.toFixed(6)).toString()}`
}

/** A number from a field, or null when the field is empty or not a plain non-negative decimal. */
export function parseAmount(text: string): number | null {
  const t = text.trim().replace(/^\$/, '')
  if (!/^\d+(\.\d+)?$/.test(t)) return null
  const n = Number(t)
  return Number.isFinite(n) ? n : null
}

export type PriceDraft = { input: string; output: string; cacheRead: string; cacheWrite: string }
export const emptyPrice: PriceDraft = { input: '', output: '', cacheRead: '', cacheWrite: '' }

/**
 * The price the fields hold. Input and output are both needed, and zero is a price: a model on
 * your own hardware costs nothing a token. The cache rates may be left empty. Returns null for
 * no price at all, and a string for the sentence that says what is wrong.
 */
export function readPrice(d: PriceDraft): PriceCard | null | string {
  const fields = [d.input, d.output, d.cacheRead, d.cacheWrite].map((s) => s.trim())
  if (fields.every((s) => s === '')) return null
  if (fields[0] === '' || fields[1] === '') return 'A price needs both an input and an output rate.'
  const nums = fields.map((s) => (s === '' ? 0 : parseAmount(s)))
  if (nums.some((n) => n === null)) return 'Rates are dollars per million tokens, as plain numbers.'
  if (nums.some((n) => (n as number) > MAX_RATE)) return `A rate over $${MAX_RATE.toLocaleString()} per million tokens is a mistake.`
  const [input, output, cache_read, cache_write] = nums as number[]
  return { input, output, cache_read, cache_write }
}

export function priceDraftOf(c: PriceCard | null): PriceDraft {
  return c ? { input: String(c.input), output: String(c.output), cacheRead: String(c.cache_read), cacheWrite: String(c.cache_write) } : emptyPrice
}

/** Where a model's price comes from, in the words the table shows. */
export function priceLabel(m: Pick<GatewayModel, 'effective'>, catalogVersion: string): string {
  switch (m.effective.source) {
    case 'admin':
      return 'Set by you'
    case 'catalog':
      return catalogVersion ? `Catalog, SDK ${catalogVersion}` : 'Catalog'
    default:
      return 'No price'
  }
}

/** The lower-case alias the server would give a model: kind, a colon, and the upstream name. */
export function aliasOf(kind: string, upstream: string): string {
  return `${kind.trim().toLowerCase()}:${upstream.trim().toLowerCase()}`
}

export type BudgetDraft = { scope: BudgetScope; subject: string; window: BudgetWindow; limit: string }

/** The sentence for what is missing from a budget form, or '' when it can be sent. */
export function budgetProblem(d: BudgetDraft): string {
  if (d.scope === 'person' && d.subject.trim() === '') return 'Name the person, as the server knows them, such as oidc:ana.'
  if (d.scope !== 'person' && d.subject.trim() !== '') return 'Only a person budget names a person.'
  const n = parseAmount(d.limit)
  if (n === null) return 'The limit is a number of dollars. Zero blocks every request that costs anything.'
  if (n > MAX_USD) return `A limit over $${MAX_USD.toLocaleString()} is a mistake.`
  return ''
}

/**
 * The body for a budget. It throws for a draft that budgetProblem refuses, and does not turn one into
 * something that can be sent: an unreadable limit read as 0 would block every request that costs anything.
 */
export function budgetBody(d: BudgetDraft) {
  const problem = budgetProblem(d)
  if (problem) throw new Error(problem)
  return { scope: d.scope, subject: d.scope === 'person' ? d.subject.trim() : '', window: d.window, limit_usd: parseAmount(d.limit) as number }
}

export type RaiseDraft = { scope: BudgetScope; subject: string; window: BudgetWindow; amount: string; days: string; reason: string }

/** Whole days a raise lasts, or null when the field is not one the server takes (1 to 366). */
export function parseRaiseDays(text: string): number | null {
  const t = text.trim()
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  return n >= 1 && n <= MAX_RAISE_DAYS ? n : null
}

export function raiseProblem(d: RaiseDraft): string {
  if (d.scope === 'person' && d.subject.trim() === '') return 'Name the person, as the server knows them.'
  if (d.scope !== 'person' && d.subject.trim() !== '') return 'Only a person raise names a person.'
  const a = parseAmount(d.amount)
  if (a === null || a <= 0) return 'The amount is more than $0.'
  if (a > MAX_USD) return `An amount over $${MAX_USD.toLocaleString()} is a mistake.`
  if (parseRaiseDays(d.days) === null) return `A raise lasts from 1 to ${MAX_RAISE_DAYS} days. For longer, change the limit.`
  if (d.reason.trim().length > 500) return 'The reason is at most 500 characters.'
  return ''
}

/** The moment a raise of this many days from now ends, as the server reads it. */
export function endOf(days: number, now: Date = new Date()): string {
  return new Date(now.getTime() + days * 86_400_000).toISOString()
}

/**
 * The body for a raise. It throws for a draft that raiseProblem refuses: a duration it cannot read,
 * made into one day, would send a raise meant to last months and end it tomorrow.
 */
export function raiseBody(d: RaiseDraft, now: Date = new Date()) {
  const problem = raiseProblem(d)
  if (problem) throw new Error(problem)
  return {
    scope: d.scope,
    subject: d.scope === 'person' ? d.subject.trim() : '',
    window: d.window,
    add_usd: parseAmount(d.amount) as number,
    expires_at: endOf(parseRaiseDays(d.days) as number, now),
    reason: d.reason.trim(),
  }
}

/** How much of a limit is used, 0 to 1, and 1 for a limit of zero that has anything against it. */
export function used(b: Pick<{ limit_usd: number; raised_usd: number; spent_usd: number; held_usd: number }, 'limit_usd' | 'raised_usd' | 'spent_usd' | 'held_usd'>): number {
  const cap = b.limit_usd + b.raised_usd
  const spent = b.spent_usd + b.held_usd
  if (cap <= 0) return spent > 0 ? 1 : 0
  return Math.min(1, spent / cap)
}

/** The scope in words, for a table. */
export function scopeLabel(scope: BudgetScope, subject: string): string {
  if (scope === 'server') return 'Whole server'
  if (scope === 'default') return 'Everyone without their own'
  return subject
}

/** The most models the picker draws at once. A provider may list hundreds, and a list that long is searched and not scrolled. */
export const PICK_LIMIT = 50

/**
 * The models whose id or name holds every word of the search, in the order the server gave them. Words
 * are matched anywhere and without regard to case, so "sonnet 4" finds "anthropic/claude-sonnet-4". It
 * returns at most PICK_LIMIT and says how many matched, so the page can say there are more.
 */
export function pickModels(models: ListedModel[], search: string): { shown: ListedModel[]; matched: number } {
  const words = search.toLowerCase().split(/\s+/).filter(Boolean)
  const all = words.length === 0 ? models : models.filter((m) => words.every((w) => `${m.id} ${m.name ?? ''}`.toLowerCase().includes(w)))
  return { shown: all.slice(0, PICK_LIMIT), matched: all.length }
}

/** Where a listed model's price comes from, in the words the picker shows. */
export function listedPriceLabel(m: Pick<ListedModel, 'price' | 'price_source'>): string {
  if (!m.price) return 'No price: set one'
  return m.price_source === 'catalog' ? `${rate(m.price.input)} in, ${rate(m.price.output)} out` : `${rate(m.price.input)} in, ${rate(m.price.output)} out, as the provider says`
}
