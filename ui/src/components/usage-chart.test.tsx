import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import type { DayPoint } from '@/lib/types'
import { MEASURES } from '@/lib/measures'
import { measureRows, UsageChart } from './usage-chart'

const point = (d: string, reviews: number, tokenReviews: number, tokens: number): DayPoint => ({
  day: d, through: d, days: 1, reviews, findings: 0, errors: 0, by_severity: {}, tokens, token_reviews: tokenReviews,
})

const MEASURE = 'tokens' as const

describe('the chart of tokens', () => {
  // The chart reads these rows and recharts draws nothing under jsdom, so the rows are the thing to hold.
  it('leaves a point nobody reported without a value, and does not turn it into a zero', () => {
    const rows = measureRows([point('2026-12-01', 3, 3, 900), point('2026-12-02', 2, 0, 0), point('2026-12-03', 1, 1, 0)], MEASURE)
    expect(rows.map((r) => r.shown)).toEqual([900, undefined, 0])
  })

  it('says in its name how many points have no figure', () => {
    render(<UsageChart measure="tokens" series={[point('2026-12-01', 3, 3, 900), point('2026-12-02', 2, 0, 0)]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Tokens per day, 2 days, at most 900 a day, 1 of 2 with no figure reported')
  })

  it('names no gap when every point reported', () => {
    render(<UsageChart measure="tokens" series={[point('2026-12-01', 3, 3, 900)]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Tokens per day, 1 days, at most 900 a day')
  })

  it('lists in the table how many reviews reported beside the reviews of the period', async () => {
    render(<UsageChart measure="tokens" series={[point('2026-12-01', 4, 3, 1200), point('2026-12-02', 2, 0, 0)]} />)
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1)
    const cells = (r: HTMLElement) => within(r).getAllByRole('cell').map((c) => c.textContent)
    expect(cells(rows[0]).slice(1)).toEqual(['4', '3', '1,200'])
    expect(cells(rows[1]).slice(1)).toEqual(['2', '0', 'Not recorded'])
  })

  it('names the unit of a weekly chart', () => {
    render(<UsageChart measure="tokens" bucket="week" series={[{ ...point('2026-10-26T00:00:00Z', 5, 5, 700), days: 7, through: '2026-11-01T00:00:00Z' }]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName(/^Tokens per week, 1 weeks/)
  })

  it('draws no bar for a point from a server that sends no tokens, and does not turn it into a zero', () => {
    const rows = measureRows([{ day: '2026-12-01', through: '2026-12-01', days: 1, reviews: 2, findings: 0, errors: 0, by_severity: {} }], MEASURE)
    expect(rows.map((r) => r.shown)).toEqual([undefined])
  })

  // token_reviews says reviews reported and tokens is missing: the bar is a zero that was reported,
  // and not an absent value that would read as no figure.
  it('shows a reported point whose token sum is missing as zero and not as no figure', () => {
    const rows = measureRows([{ day: '2026-12-01', through: '2026-12-01', days: 1, reviews: 2, findings: 0, errors: 0, by_severity: {}, token_reviews: 2 }], MEASURE)
    expect(rows.map((r) => r.shown)).toEqual([0])
  })
})

describe('the chart of lines', () => {
  const lined = (d: string, reviews: number, scopeReviews: number, lines: number): DayPoint => ({
    day: d, through: d, days: 1, reviews, findings: 0, errors: 0, by_severity: {}, lines, scope_reviews: scopeReviews,
  })

  it('reads the lines and the reviews that reported a scope, and not the tokens', () => {
    const point = { ...lined('2026-12-01', 4, 3, 120), tokens: 9_999, token_reviews: 4 }
    expect(measureRows([point], 'lines').map((r) => [r.shown, r.reported])).toEqual([[120, 3]])
    expect(measureRows([point], 'tokens').map((r) => [r.shown, r.reported])).toEqual([[9_999, 4]])
  })

  it('leaves a point where no review reported a scope without a value, and keeps a reported zero', () => {
    const rows = measureRows([lined('2026-12-01', 3, 0, 0), lined('2026-12-02', 2, 2, 0)], 'lines')
    expect(rows.map((r) => r.shown)).toEqual([undefined, 0])
  })

  it('names the measure and the gap in its label and the table', async () => {
    render(<UsageChart measure="lines" series={[lined('2026-12-01', 4, 3, 120), lined('2026-12-02', 2, 0, 0)]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Lines per day, 2 days, at most 120 a day, 1 of 2 with no figure reported')
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    expect(within(screen.getByRole('table')).getByRole('columnheader', { name: 'Reported lines' })).toBeInTheDocument()
  })
})

describe('the chart of reviews', () => {
  const day = (d: string, reviews: number): DayPoint => ({ day: d, through: d, days: 1, reviews, findings: 0, errors: 0, by_severity: {} })

  // A day with no review is a real zero, unlike a figure nobody reported, so it keeps its bar.
  it('shows a quiet day as zero and not as no figure', () => {
    const rows = measureRows([day('2026-12-01', 4), day('2026-12-02', 0)], 'reviews')
    expect(rows.map((r) => r.shown)).toEqual([4, 0])
  })

  it('names no gap and no reporting column, since every review counts', async () => {
    render(<UsageChart measure="reviews" series={[day('2026-12-01', 4), day('2026-12-02', 0)]} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Reviews per day, 2 days, at most 4 a day')
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    const head = within(screen.getByRole('table')).getAllByRole('columnheader').map((c) => c.textContent)
    expect(head).toEqual(['Day', 'Reviews'])
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1)
    expect(within(rows[1]).getAllByRole('cell')[1]).toHaveTextContent('0')
  })

  // Series colors come from a class in index.css, because the page's policy forbids the inline style
  // that would otherwise set them. A chart without the class is drawn in the SVG default, black.
  it.each(MEASURES)('carries the color class on the %s chart', (measure) => {
    const { container } = render(<UsageChart measure={measure} series={[point('2026-12-01', 1, 1, 1)]} />)
    expect(container.querySelector('[data-slot="chart"]')?.className).toContain('chart-usage')
  })
})
