import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import type { DayPoint } from '@/lib/types'
import { tokenRows, TokensChart } from './tokens-chart'

const point = (d: string, reviews: number, tokenReviews: number, tokens: number): DayPoint => ({
  day: d, through: d, days: 1, reviews, findings: 0, errors: 0, by_severity: {}, tokens, token_reviews: tokenReviews,
})

describe('the tokens chart', () => {
  // The chart reads these rows and recharts draws nothing under jsdom, so the rows are the thing to hold.
  it('leaves a point nobody reported without a value, and does not turn it into a zero', () => {
    const rows = tokenRows([point('2026-12-01', 3, 3, 900), point('2026-12-02', 2, 0, 0), point('2026-12-03', 1, 1, 0)])
    expect(rows.map((r) => r.shown)).toEqual([900, undefined, 0])
  })

  it('says in its name how many points have no figure', () => {
    render(<TokensChart series={[point('2026-12-01', 3, 3, 900), point('2026-12-02', 2, 0, 0)]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Tokens per day, 2 days, at most 900 a day, 1 of 2 with no figure reported')
  })

  it('names no gap when every point reported', () => {
    render(<TokensChart series={[point('2026-12-01', 3, 3, 900)]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Tokens per day, 1 days, at most 900 a day')
  })

  it('lists in the table how many reviews reported beside the reviews of the period', async () => {
    render(<TokensChart series={[point('2026-12-01', 4, 3, 1200), point('2026-12-02', 2, 0, 0)]} />)
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1)
    const cells = (r: HTMLElement) => within(r).getAllByRole('cell').map((c) => c.textContent)
    expect(cells(rows[0]).slice(1)).toEqual(['4', '3', '1,200'])
    expect(cells(rows[1]).slice(1)).toEqual(['2', '0', 'Not recorded'])
  })

  it('names the unit of a weekly chart', () => {
    render(<TokensChart bucket="week" series={[{ ...point('2026-10-26T00:00:00Z', 5, 5, 700), days: 7, through: '2026-11-01T00:00:00Z' }]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName(/^Tokens per week, 1 weeks/)
  })

  it('draws no bar for a point from a server that sends no tokens, and does not turn it into a zero', () => {
    const rows = tokenRows([{ day: '2026-12-01', through: '2026-12-01', days: 1, reviews: 2, findings: 0, errors: 0, by_severity: {} }])
    expect(rows.map((r) => r.shown)).toEqual([undefined])
  })

  // token_reviews says reviews reported and tokens is missing: the bar is a zero that was reported,
  // and not an absent value that would read as no figure.
  it('shows a reported point whose token sum is missing as zero and not as no figure', () => {
    const rows = tokenRows([{ day: '2026-12-01', through: '2026-12-01', days: 1, reviews: 2, findings: 0, errors: 0, by_severity: {}, token_reviews: 2 }])
    expect(rows.map((r) => r.shown)).toEqual([0])
  })
})
