import { describe, expect, it } from 'vitest'
import {
  aliasOf, budgetBody, budgetProblem, emptyPrice, endOf, listedPriceLabel, MAX_RATE, MAX_USD, parseAmount, parseRaiseDays, PICK_LIMIT, pickModels, priceDraftOf, priceLabel, raiseBody,
  raiseProblem, rate, readPrice, scopeLabel, usd, used, type BudgetDraft, type RaiseDraft,
} from './gateway'
import type { ListedModel } from './types'

describe('parseAmount', () => {
  it('reads a plain non-negative decimal, with or without a dollar sign', () => {
    expect(parseAmount('12')).toBe(12)
    expect(parseAmount(' $0.25 ')).toBe(0.25)
    expect(parseAmount('0')).toBe(0)
  })
  it('refuses what is not one', () => {
    for (const bad of ['', '  ', '-1', '1e3', '1,000', 'ten', '1.', '.5', '$', '1 2']) expect(parseAmount(bad), bad).toBeNull()
  })
})

describe('readPrice', () => {
  it('is no price when every field is empty, and zero is a price', () => {
    expect(readPrice(emptyPrice)).toBeNull()
    expect(readPrice({ input: '0', output: '0', cacheRead: '', cacheWrite: '' })).toEqual({ input: 0, output: 0, cache_read: 0, cache_write: 0 })
  })
  it('needs both an input and an output rate, and says so', () => {
    expect(readPrice({ input: '1', output: '', cacheRead: '', cacheWrite: '' })).toMatch(/both an input and an output/)
    expect(readPrice({ input: '', output: '2', cacheRead: '', cacheWrite: '' })).toMatch(/both an input and an output/)
    expect(readPrice({ input: '', output: '', cacheRead: '1', cacheWrite: '' })).toMatch(/both an input and an output/)
  })
  it('reads the cache rates when given and refuses a rate that is not a number or is a mistake', () => {
    expect(readPrice({ input: '3', output: '15', cacheRead: '0.3', cacheWrite: '3.75' })).toEqual({ input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 })
    expect(readPrice({ input: 'x', output: '15', cacheRead: '', cacheWrite: '' })).toMatch(/plain numbers/)
    expect(readPrice({ input: '3', output: '-1', cacheRead: '', cacheWrite: '' })).toMatch(/plain numbers/)
    expect(readPrice({ input: String(MAX_RATE + 1), output: '1', cacheRead: '', cacheWrite: '' })).toMatch(/mistake/)
    expect(readPrice({ input: String(MAX_RATE), output: '1', cacheRead: '', cacheWrite: '' })).toEqual({ input: MAX_RATE, output: 1, cache_read: 0, cache_write: 0 })
  })
  it('round-trips through the draft the edit form starts from', () => {
    const card = { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 }
    expect(readPrice(priceDraftOf(card))).toEqual(card)
    expect(priceDraftOf(null)).toEqual(emptyPrice)
  })
})

describe('money and rates', () => {
  it('shows cents for an amount and more places for a fraction of one', () => {
    expect(usd(12.5)).toBe('$12.50')
    expect(usd(0)).toBe('$0.00')
    expect(usd(0.0042)).toBe('$0.0042')
  })
  it('shows a rate without trailing zeros', () => {
    expect(rate(3)).toBe('$3')
    expect(rate(0.15)).toBe('$0.15')
    expect(rate(1.2500001)).toBe('$1.25')
  })
})

describe('priceLabel', () => {
  it('says where a price came from', () => {
    expect(priceLabel({ effective: { source: 'admin', card: null } }, 'v6.16.1')).toBe('Set by you')
    expect(priceLabel({ effective: { source: 'catalog', card: null } }, 'v6.16.1')).toBe('Catalog, SDK v6.16.1')
    expect(priceLabel({ effective: { source: 'catalog', card: null } }, '')).toBe('Catalog')
    expect(priceLabel({ effective: { source: 'none', card: null } }, 'v6.16.1')).toBe('No price')
  })
})

describe('aliasOf', () => {
  it('is the kind and the upstream name, lower-cased, as the server keys it', () => {
    expect(aliasOf('OpenRouter', ' Anthropic/Claude-Sonnet-4 ')).toBe('openrouter:anthropic/claude-sonnet-4')
  })
})

const budget = (over: Partial<BudgetDraft> = {}): BudgetDraft => ({ scope: 'server', subject: '', window: 'day', limit: '50', ...over })

describe('budgetProblem', () => {
  it('is empty for a budget the server takes', () => {
    expect(budgetProblem(budget())).toBe('')
    expect(budgetProblem(budget({ scope: 'person', subject: 'oidc:ana' }))).toBe('')
    expect(budgetProblem(budget({ scope: 'default', limit: '0' }))).toBe('')
  })
  it('names what is wrong', () => {
    expect(budgetProblem(budget({ scope: 'person' }))).toMatch(/Name the person/)
    expect(budgetProblem(budget({ scope: 'person', subject: '  ' }))).toMatch(/Name the person/)
    expect(budgetProblem(budget({ scope: 'server', subject: 'ana' }))).toMatch(/Only a person budget/)
    expect(budgetProblem(budget({ scope: 'default', subject: 'ana' }))).toMatch(/Only a person budget/)
    expect(budgetProblem(budget({ limit: '' }))).toMatch(/number of dollars/)
    expect(budgetProblem(budget({ limit: '-5' }))).toMatch(/number of dollars/)
    expect(budgetProblem(budget({ limit: String(MAX_USD + 1) }))).toMatch(/mistake/)
    expect(budgetProblem(budget({ limit: String(MAX_USD) }))).toBe('')
  })
  it('sends a person only for a person budget, and zero as zero', () => {
    expect(budgetBody(budget({ scope: 'person', subject: ' oidc:ana ', limit: '0' }))).toEqual({ scope: 'person', subject: 'oidc:ana', window: 'day', limit_usd: 0 })
    // A leftover subject on a server budget is a draft the check refuses, so it is never sent as one.
    expect(() => budgetBody(budget({ scope: 'server', subject: 'stale' }))).toThrow(/Only a person budget/)
  })
})

const raise = (over: Partial<RaiseDraft> = {}): RaiseDraft => ({ scope: 'person', subject: 'oidc:ana', window: 'day', amount: '25', days: '7', reason: 'release week', ...over })

describe('raiseProblem', () => {
  it('is empty for a raise the server takes', () => {
    expect(raiseProblem(raise())).toBe('')
    expect(raiseProblem(raise({ scope: 'server', subject: '' }))).toBe('')
    expect(raiseProblem(raise({ days: '366' }))).toBe('')
  })
  it('names what is wrong', () => {
    expect(raiseProblem(raise({ subject: '' }))).toMatch(/Name the person/)
    expect(raiseProblem(raise({ amount: '0' }))).toMatch(/more than \$0/)
    expect(raiseProblem(raise({ amount: 'x' }))).toMatch(/more than \$0/)
    expect(raiseProblem(raise({ amount: String(MAX_USD + 1) }))).toMatch(/mistake/)
    expect(raiseProblem(raise({ days: '0' }))).toMatch(/1 to 366 days/)
    expect(raiseProblem(raise({ days: '367' }))).toMatch(/1 to 366 days/)
    expect(raiseProblem(raise({ days: '1.5' }))).toMatch(/1 to 366 days/)
    expect(raiseProblem(raise({ reason: 'x'.repeat(501) }))).toMatch(/500 characters/)
    // The length is of what is sent, and the body sends the reason trimmed.
    expect(raiseProblem(raise({ reason: 'x'.repeat(500) + '   ' }))).toBe('')
    expect(raiseProblem(raise({ reason: '  ' + 'x'.repeat(501) }))).toMatch(/500 characters/)
  })
  it('counts days from now to the moment it ends', () => {
    const now = new Date('2026-12-10T12:00:00Z')
    expect(endOf(7, now)).toBe('2026-12-17T12:00:00.000Z')
    expect(raiseBody(raise({ days: '2', amount: '3.5' }), now)).toEqual({ scope: 'person', subject: 'oidc:ana', window: 'day', add_usd: 3.5, expires_at: '2026-12-12T12:00:00.000Z', reason: 'release week' })
    // A raise for the server that also names a person is a draft the check refuses, and is never sent with the name dropped.
    expect(raiseProblem(raise({ scope: 'server', subject: 'ignored' }))).toMatch(/Only a person raise names a person/)
    expect(() => raiseBody(raise({ scope: 'server', subject: 'ignored' }), now)).toThrow(/Only a person raise/)
    expect(raiseBody(raise({ scope: 'server', subject: '' }), now).subject).toBe('')
  })
  it('reads whole days from 1 to 366 only', () => {
    expect(parseRaiseDays('1')).toBe(1)
    expect(parseRaiseDays('366')).toBe(366)
    for (const bad of ['', '0', '367', '-1', '1.5', 'x']) expect(parseRaiseDays(bad), bad).toBeNull()
  })
})

describe('used', () => {
  it('is spent and held over the limit and what was raised, at most 1', () => {
    expect(used({ limit_usd: 10, raised_usd: 0, spent_usd: 4, held_usd: 1 })).toBe(0.5)
    expect(used({ limit_usd: 10, raised_usd: 10, spent_usd: 5, held_usd: 0 })).toBe(0.25)
    expect(used({ limit_usd: 10, raised_usd: 0, spent_usd: 20, held_usd: 0 })).toBe(1)
  })
  it('is full for a limit of zero with anything against it, and empty with nothing', () => {
    expect(used({ limit_usd: 0, raised_usd: 0, spent_usd: 0.01, held_usd: 0 })).toBe(1)
    expect(used({ limit_usd: 0, raised_usd: 0, spent_usd: 0, held_usd: 0 })).toBe(0)
  })
})

describe('scopeLabel', () => {
  it('says whose a budget is', () => {
    expect(scopeLabel('server', '')).toBe('Whole server')
    expect(scopeLabel('default', '')).toBe('Everyone without their own')
    expect(scopeLabel('person', 'oidc:ana')).toBe('oidc:ana')
  })
})

describe('the body builders', () => {
  it('refuse a draft that its check refuses and never turn it into one that can be sent', () => {
    expect(() => budgetBody(budget({ limit: 'lots' }))).toThrow(/number of dollars/)
    expect(() => budgetBody(budget({ limit: '' }))).toThrow()
    expect(() => budgetBody(budget({ scope: 'person', subject: '' }))).toThrow(/Name the person/)
    expect(() => raiseBody(raise({ days: 'months' }))).toThrow(/1 to 366 days/)
    expect(() => raiseBody(raise({ days: '400' }))).toThrow(/1 to 366 days/)
    expect(() => raiseBody(raise({ amount: 'x' }))).toThrow(/more than \$0/)
    expect(() => raiseBody(raise({ amount: '0' }))).toThrow()
    expect(() => raiseBody(raise({ scope: 'person', subject: ' ' }))).toThrow(/Name the person/)
  })
  it('still build the body of a draft that is fine, with zero as zero', () => {
    expect(budgetBody(budget({ limit: '0' })).limit_usd).toBe(0)
    expect(raiseBody(raise({ days: '30' }), new Date('2026-12-10T00:00:00Z')).expires_at).toBe('2027-01-09T00:00:00.000Z')
  })
})

describe('pickModels', () => {
  const m = (id: string, name?: string): ListedModel => ({ id, name, price: null, price_source: 'none', added: false })
  const list = [m('anthropic/claude-sonnet-4', 'Anthropic: Claude Sonnet 4'), m('openai/gpt-4o'), m('meta-llama/llama-3.3-70b-instruct', 'Meta: Llama 3.3 70B')]

  it('keeps the whole list, in the server order, for an empty search', () => {
    expect(pickModels(list, '').shown.map((x) => x.id)).toEqual(list.map((x) => x.id))
    expect(pickModels(list, '   ').matched).toBe(3)
  })

  it('matches every word anywhere in the id or the name, without regard to case', () => {
    expect(pickModels(list, 'SONNET 4').shown.map((x) => x.id)).toEqual(['anthropic/claude-sonnet-4'])
    expect(pickModels(list, 'meta 70b').shown.map((x) => x.id)).toEqual(['meta-llama/llama-3.3-70b-instruct'])
    expect(pickModels(list, 'gpt').shown.map((x) => x.id)).toEqual(['openai/gpt-4o'])
  })

  it('needs all the words, so a word that matches nothing leaves nothing', () => {
    expect(pickModels(list, 'claude gpt').matched).toBe(0)
    expect(pickModels(list, 'nothing-like-it').shown).toEqual([])
  })

  it('draws at most the limit and still says how many matched', () => {
    const many = Array.from({ length: PICK_LIMIT + 30 }, (_, i) => m(`model-${i}`))
    const r = pickModels(many, 'model')
    expect(r.shown).toHaveLength(PICK_LIMIT)
    expect(r.matched).toBe(PICK_LIMIT + 30)
    expect(r.shown[0].id).toBe('model-0')
  })
})

describe('listedPriceLabel', () => {
  it('says there is no price when there is none, and who says so when the provider does', () => {
    expect(listedPriceLabel({ price: null, price_source: 'none' })).toBe('No price: set one')
    const price = { input: 3, output: 15, cache_read: 0, cache_write: 0 }
    expect(listedPriceLabel({ price, price_source: 'catalog' })).toBe('$3 in, $15 out')
    expect(listedPriceLabel({ price, price_source: 'provider' })).toBe('$3 in, $15 out, as the provider says')
  })
})
