import { describe, expect, it } from 'vitest'
import { canSubmit, groupsFrom, outcomeVariant, summarize, toRequest, type Draft } from './access'

const draft = (over: Partial<Draft> = {}): Draft => ({ provider: 'oidc', kind: 'group', selector: 'eng', roles: ['read'], deny: false, ...over })

describe('canSubmit', () => {
  it('needs a provider, a selector and at least one role', () => {
    expect(canSubmit(draft())).toBe(true)
    expect(canSubmit(draft({ provider: '' }))).toBe(false)
    expect(canSubmit(draft({ selector: '   ' }))).toBe(false)
    expect(canSubmit(draft({ roles: [] }))).toBe(false)
  })

  it('refuses more roles than the server takes, so the form says so before the server does', () => {
    const many = Array.from({ length: 21 }, (_, i) => `r${i}`)
    expect(canSubmit(draft({ roles: many.slice(0, 20) }))).toBe(true)
    expect(canSubmit(draft({ roles: many }))).toBe(false)
  })
})

describe('toRequest', () => {
  it('trims the selector, as the server does, and keeps the roles in the order they were ticked', () => {
    expect(toRequest(draft({ selector: '  eng  ', roles: ['write', 'read'] }))).toEqual({
      provider: 'oidc', kind: 'group', selector: 'eng', roles: ['write', 'read'], deny: false,
    })
  })

  it('sends a deny as a deny', () => {
    expect(toRequest(draft({ deny: true })).deny).toBe(true)
  })
})

describe('summarize', () => {
  it('says who gets or loses what, the way a person would', () => {
    expect(summarize({ provider: 'oidc', kind: 'group', selector: 'eng', role: 'read', deny: false })).toBe('Give the group eng on oidc the role read')
    expect(summarize({ provider: 'github', kind: 'user', selector: 'github#12', role: 'admin', deny: true })).toBe('Deny the user github#12 on github the role admin')
  })
})

describe('groupsFrom', () => {
  it('splits what was typed on commas and spaces and drops the empty pieces and repeats', () => {
    expect(groupsFrom(' eng,ops  eng ,, ')).toEqual(['eng', 'ops'])
    expect(groupsFrom('')).toEqual([])
  })
})

describe('outcomeVariant', () => {
  it('draws a refusal and a fault differently from success, and an unknown outcome as plain', () => {
    expect(outcomeVariant('ok')).toBe('secondary')
    expect(outcomeVariant('denied')).toBe('outline')
    expect(outcomeVariant('error')).toBe('destructive')
    expect(outcomeVariant('something-new')).toBe('outline')
  })
})
