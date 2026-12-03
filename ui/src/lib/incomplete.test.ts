import { describe, expect, it } from 'vitest'
import { describeReason, incompleteLines } from './incomplete'

describe('incompleteLines', () => {
  it('names each kind of cause', () => {
    expect(
      incompleteLines([
        { kind: 'unread', name: 'a.go' },
        { kind: 'skipped', name: 'big.go', detail: 'exceeded review.max_files' },
        { kind: 'stage', name: 'triage', detail: 'timeout' },
        { kind: 'practices', detail: 'no coverage report' },
        { kind: 'result', detail: 'the review ended as error' },
      ]),
    ).toEqual([
      'a.go was not reviewed because a batch failed',
      'big.go was not reviewed (exceeded review.max_files)',
      'The triage stage did not complete (timeout)',
      'Practices evidence is incomplete: no coverage report',
      'the review ended as error',
    ])
  })

  it('says a review kept before causes were stored has no recorded cause, never nothing', () => {
    expect(incompleteLines(undefined)).toEqual(['This review was kept before the cause was recorded'])
    expect(incompleteLines([])).toEqual(['This review was kept before the cause was recorded'])
  })

  it('says what a poster that sent no cause means, and shows a kind it does not know', () => {
    expect(describeReason({ kind: 'unknown', detail: 'the poster did not say why' })).toBe('The runner did not say why')
    expect(describeReason({ kind: 'other', detail: 'a newer cause' })).toBe('a newer cause')
  })
})
