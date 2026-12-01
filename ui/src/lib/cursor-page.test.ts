import { describe, expect, it } from 'vitest'
import { cursorPage } from './cursor-page'

const read = cursorPage<{ id: number }>('events')

describe('cursorPage', () => {
  it('reads the items under the field and the cursor beside them', () => {
    expect(read({ events: [{ id: 3 }, { id: 2 }], next: 2 })).toEqual({ items: [{ id: 3 }, { id: 2 }], next: 2 })
  })

  // Rule 10: the end of the list and an answer that forgot its cursor are different facts.
  it('treats an answer with no cursor as a failure and not as the end of the list', () => {
    expect(() => read({ events: [{ id: 1 }] })).toThrow('no events list and next cursor')
    expect(() => read(null)).toThrow()
  })

  it('treats a cursor that is not a number, and a list that is not a list, as failures', () => {
    expect(() => read({ events: [], next: '2' })).toThrow()
    expect(() => read({ events: {}, next: 0 })).toThrow()
    expect(() => read({ rows: [], next: 0 })).toThrow()
  })

  it('accepts an empty final page', () => {
    expect(read({ events: [], next: 0 })).toEqual({ items: [], next: 0 })
  })
})
