import { describe, expect, it } from 'vitest'
import { canMake, componentsOf, envLine, parseDays, rolesFor, standing, toTokenRequest, type TokenDraft } from './tokens'

const draft = (over: Partial<TokenDraft> = {}): TokenDraft => ({ component: 'insights', name: 'github-ci', role: 'write', days: '', ...over })

describe('parseDays', () => {
  it('reads an empty field as no expiry and a whole number as days', () => {
    expect(parseDays('')).toBe(0)
    expect(parseDays('  ')).toBe(0)
    expect(parseDays('90')).toBe(90)
  })

  it('refuses what the server refuses, so the form says so first', () => {
    expect(parseDays('-1')).toBeNull()
    expect(parseDays('1.5')).toBeNull()
    expect(parseDays('ninety')).toBeNull()
    expect(parseDays('3650')).toBe(3650)
    expect(parseDays('3651')).toBeNull()
  })
})

describe('canMake', () => {
  it('needs a component, a role and a name of at most 100 characters', () => {
    expect(canMake(draft())).toBe(true)
    expect(canMake(draft({ component: '' }))).toBe(false)
    expect(canMake(draft({ role: '' }))).toBe(false)
    expect(canMake(draft({ name: '   ' }))).toBe(false)
    expect(canMake(draft({ name: 'a'.repeat(100) }))).toBe(true)
    expect(canMake(draft({ name: 'a'.repeat(101) }))).toBe(false)
  })

  it('refuses an expiry the server would refuse', () => {
    expect(canMake(draft({ days: '3651' }))).toBe(false)
    expect(canMake(draft({ days: 'x' }))).toBe(false)
  })
})

describe('toTokenRequest', () => {
  it('trims the name, as the server does, and sends no expiry as zero', () => {
    expect(toTokenRequest(draft({ name: '  ci  ' }))).toEqual({ component: 'insights', name: 'ci', role: 'write', expires_in_days: 0 })
    expect(toTokenRequest(draft({ days: '30' })).expires_in_days).toBe(30)
  })
})

describe('the options', () => {
  const options = { token_roles: { notary: ['read'], insights: ['write', 'read'] } }

  it('list the components in order and the roles each one offers', () => {
    expect(componentsOf(options)).toEqual(['insights', 'notary'])
    expect(rolesFor(options, 'insights')).toEqual(['write', 'read'])
  })

  it('offer no role for a component they do not name', () => {
    expect(rolesFor(options, 'scim')).toEqual([])
  })
})

describe('standing', () => {
  const now = new Date('2026-12-01T00:00:00Z')

  it('is expired only when an expiry has passed', () => {
    expect(standing({ expires_at: null }, now)).toBe('active')
    expect(standing({ expires_at: '2026-12-02T00:00:00Z' }, now)).toBe('active')
    expect(standing({ expires_at: '2026-11-30T00:00:00Z' }, now)).toBe('expired')
    expect(standing({ expires_at: '2026-12-01T00:00:00Z' }, now)).toBe('expired')
  })
})

describe('envLine', () => {
  it('names the variable the command reads for each component', () => {
    expect(envLine('insights', 'npt_x')).toBe('export NITPICK_INSIGHTS_TOKEN=npt_x')
    expect(envLine('notary', 'npt_x')).toBe('export NITPICK_NOTARY_TOKEN=npt_x')
    expect(envLine('gateway', 'npt_x')).toBe('export NITPICK_GATEWAY_TOKEN=npt_x')
  })

  it('omits export instructions for unknown components', () => {
    expect(envLine('other', 'npt_x')).toBe('')
    expect(envLine('constructor', 'npt_x')).toBe('')
  })
})
