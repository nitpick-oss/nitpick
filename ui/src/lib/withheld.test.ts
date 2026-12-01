import { describe, expect, it } from 'vitest'
import type { WithheldFinding } from './types'
import { notPostedSummary, whyNotPosted } from './withheld'

const w = (over: Partial<WithheldFinding> = {}): WithheldFinding => ({ path: 'a.go', line: 1, severity: 'error', class: 'bug', title: 't', by: 'Correctness reviewer', reason: 'n is bounded above', ...over })

describe('notPostedSummary', () => {
  it('says how many were dropped and that they are listed, with the right number agreement', () => {
    expect(notPostedSummary(2, 2)).toBe('2 findings the reviewer raised, then dropped after a check. They are listed below.')
    expect(notPostedSummary(1, 1)).toBe('1 finding the reviewer raised, then dropped after a check. It is listed below.')
  })

  // Rule 10: a review kept before the details were stored has a count and no list, and the
  // line must not promise a list that is not there.
  it('says the details were not kept when the count has no list, and does not say they are listed', () => {
    const line = notPostedSummary(3, 0)
    expect(line).toContain('3 findings')
    expect(line).toContain('The details were not kept for this review.')
    expect(line).not.toContain('listed below')
  })

  it('says how many of them are listed when the list is shorter than the count', () => {
    expect(notPostedSummary(340, 200)).toBe('340 findings the reviewer raised, then dropped after a check. 200 of them are listed below.')
    expect(notPostedSummary(2, 1)).toContain('1 of them is listed below')
  })

  it('does not use the words the page used before', () => {
    for (const line of [notPostedSummary(2, 2), notPostedSummary(2, 0), notPostedSummary(9, 3)]) {
      expect(line).not.toMatch(/drafted|later stage|held back/)
    }
  })
})

describe('whyNotPosted', () => {
  it('names the check and gives its reason for a finding it dropped', () => {
    expect(whyNotPosted(w())).toBe('Correctness reviewer dropped it: n is bounded above')
  })

  it('says a re-rated finding was agreed to be real, from what to what, and why it fell below the minimum', () => {
    expect(whyNotPosted(w({ severity: 'critical', revised: 'info', by: 'Security reviewer', reason: 'a hardening note' }))).toBe(
      "Security reviewer agreed this is a real problem but re-rated it from critical to info, below this repository's minimum severity: a hardening note",
    )
  })

  it('does not claim a check it was not told, and does not print an empty reason', () => {
    expect(whyNotPosted(w({ by: '', reason: '' }))).toBe('A check dropped it.')
    expect(whyNotPosted(w({ by: '', reason: '', revised: 'nit' }))).toContain('A check agreed this is a real problem')
    expect(whyNotPosted(w({ reason: '' }))).not.toMatch(/: $/)
  })
})
