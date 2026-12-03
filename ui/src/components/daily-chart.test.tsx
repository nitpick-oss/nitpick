import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import type { DayPoint } from '@/lib/types'
import { bucketLabel, DailyChart, stack, stackPlace } from './daily-chart'

// The server's order: least severe first.
const SEVERITIES = ['nit', 'info', 'warning', 'error', 'critical']
const day = (d: string, by: Partial<Record<string, number>>): DayPoint => {
  const full = Object.fromEntries(SEVERITIES.map((s) => [s, by[s] ?? 0]))
  const findings = Object.values(full).reduce((a, b) => a + b, 0)
  return { day: d, through: d, days: 1, reviews: 1, findings, errors: full.error + full.critical, by_severity: full, tokens: 0, token_reviews: 0 }
}
const table = async (series: DayPoint[]) => {
  render(<DailyChart series={series} severities={SEVERITIES} />)
  await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
  return screen.getByRole('table')
}
const headers = (t: HTMLElement) => within(t).getAllByRole('columnheader').map((h) => h.textContent)

describe('the findings per day chart', () => {
  // A series that folded two severities into one would show fewer columns and a sum under one name.
  it('has one column per severity, most severe first, with each day split across them', async () => {
    const t = await table([day('2026-12-01', { critical: 1, error: 2, warning: 3, info: 4, nit: 5 })])
    expect(headers(t)).toEqual(['Day', 'Reviews', 'Findings', 'Critical', 'Error', 'Warning', 'Info', 'Nit'])
    const cells = within(within(t).getAllByRole('row')[1]).getAllByRole('cell').map((c) => c.textContent)
    expect(cells.slice(2)).toEqual(['15', '1', '2', '3', '4', '5'])
  })

  it('names the split in the label of the chart, and not only the total', async () => {
    render(<DailyChart series={[day('2026-12-01', { error: 2, nit: 1 })]} severities={SEVERITIES} />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Findings per day, 1 days, at most 3 a day, split by error, nit')
  })

  // The period had findings of one kind only: the others are not listed, as the legend would be four empty names.
  it('lists only the severities that occur in the period', async () => {
    const t = await table([day('2026-12-01', { warning: 4 }), day('2026-12-02', { warning: 1 })])
    expect(headers(t)).toEqual(['Day', 'Reviews', 'Findings', 'Warning'])
    expect(screen.getByRole('img')).toHaveAccessibleName(/split by warning$/)
  })

  it('keeps a severity that occurs on one day of the period for every day, as zero', async () => {
    const t = await table([day('2026-12-01', { critical: 2 }), day('2026-12-02', { info: 1 })])
    expect(headers(t).slice(3)).toEqual(['Critical', 'Info'])
    const rows = within(t).getAllByRole('row').slice(1)
    expect(rows.map((r) => within(r).getAllByRole('cell').slice(3).map((c) => c.textContent))).toEqual([['2', '0'], ['0', '1']])
  })

  // Rule 10: no findings at all is said, and is not a chart of no series that reads as a failure to load.
  it('says an empty period has no findings, and lists no severity', async () => {
    const t = await table([day('2026-12-01', {}), day('2026-12-02', {})])
    expect(headers(t)).toEqual(['Day', 'Reviews', 'Findings'])
    expect(screen.getByRole('img')).toHaveAccessibleName('Findings per day, 2 days, at most 0 a day, none in the period')
  })

  it('takes the severities from the server and not from a list of its own', async () => {
    render(<DailyChart series={[{ ...day('2026-12-01', {}), by_severity: { blocker: 2, nit: 1 }, findings: 3 }]} severities={['nit', 'blocker']} />)
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    expect(headers(screen.getByRole('table')).slice(3)).toEqual(['Blocker', 'Nit'])
  })

  // The chart reads these rows, and recharts draws nothing under jsdom, so the rows are the thing to hold.
  // Two severities folded into one key would put their sum under one name and leave the other at zero.
  it('stacks each severity under its own key, most severe at the base, and each day sums to its findings', () => {
    const series = [day('2026-12-01', { critical: 1, error: 2, warning: 3, info: 4, nit: 5 }), day('2026-12-02', { warning: 2 })]
    const { shown, data } = stack(series, SEVERITIES)
    expect(shown).toEqual(['critical', 'error', 'warning', 'info', 'nit'])
    expect(data[0]).toMatchObject({ critical: 1, error: 2, warning: 3, info: 4, nit: 5 })
    expect(data[1]).toMatchObject({ critical: 0, error: 0, warning: 2, info: 0, nit: 0 })
    for (const [i, row] of data.entries()) expect(shown.reduce((n, s) => n + (row as unknown as Record<string, number>)[s], 0)).toBe(series[i].findings)
  })

  it('leaves no key for a severity absent from the whole period', () => {
    const { shown, data } = stack([day('2026-12-01', { error: 1 })], SEVERITIES)
    expect(shown).toEqual(['error'])
    expect(Object.keys(data[0]).sort()).toEqual(['day', 'days', 'error', 'reviews', 'through'])
  })

  // Recharts sorts a legend and a tooltip by name unless given a sorter, which put warning after nit.
  it('puts the legend and the tooltip in the order of the stack', () => {
    const place = stackPlace(['critical', 'error', 'warning', 'info', 'nit'])
    const alphabetical = ['critical', 'error', 'info', 'nit', 'warning']
    expect([...alphabetical].sort((a, b) => place({ dataKey: a }) - place({ dataKey: b }))).toEqual(['critical', 'error', 'warning', 'info', 'nit'])
    expect(place({ value: 'info' })).toBe(3)
  })

  it('draws its legend in the order of the stack, and lets it wrap on a narrow card', () => {
    render(<DailyChart series={[day('2026-12-01', { critical: 1, error: 2, warning: 3, info: 4, nit: 5 })]} severities={SEVERITIES} />)
    const items = screen.getAllByText(/^(Critical|Error|Warning|Info|Nit)$/)
    expect(items.map((i) => i.textContent)).toEqual(['Critical', 'Error', 'Warning', 'Info', 'Nit'])
    expect(items[0].parentElement).toHaveClass('flex-wrap')
  })
})

// The suite runs in America/Los_Angeles (vite.config.ts). The server sends a bucket's first day as
// midnight UTC, so a label read in the reader's zone is a day early there.
describe('what a bucket is called', () => {
  const at = (d: string, days: number, through = d) => ({ day: `${d}T00:00:00Z`, through: `${through}T00:00:00Z`, days })

  it('names a day by its UTC date, not the reader\'s, so 1 November is not 31 October', () => {
    expect(bucketLabel(at('2026-11-01', 1), 'day')).toBe('Nov 1')
  })

  it('names a whole week by the day it starts on and says nothing of its length', () => {
    expect(bucketLabel(at('2026-10-26', 7, '2026-11-01'), 'week')).toBe('Week of Oct 26')
  })

  it('says how many days a week covers when the period cuts it short', () => {
    expect(bucketLabel(at('2026-11-02', 3, '2026-11-04'), 'week')).toBe('Week of Nov 2 (3 days)')
    expect(bucketLabel(at('2026-11-01', 1), 'week')).toBe('Week of Nov 1 (1 day)')
    // Six days is one short of a week, and seven is a whole one: the length is pinned from both sides.
    expect(bucketLabel(at('2026-10-27', 6, '2026-11-01'), 'week')).toBe('Week of Oct 27 (6 days)')
  })

  it('names a month by the month in UTC and says when the period holds only part of it', () => {
    expect(bucketLabel(at('2026-10-01', 31, '2026-10-31'), 'month')).toBe('Oct 2026')
    expect(bucketLabel(at('2026-11-01', 1), 'month')).toBe('Nov 2026 (1 day)')
    expect(bucketLabel(at('2026-10-12', 20, '2026-10-31'), 'month')).toBe('Oct 2026 (20 days)')
  })

  it('counts the days of a short month as whole when all of them are covered', () => {
    expect(bucketLabel(at('2026-02-01', 28, '2026-02-28'), 'month')).toBe('Feb 2026')
  })
})

describe('the chart grouped by week or month', () => {
  const weeks: DayPoint[] = [
    { ...day('2026-10-26T00:00:00Z', { error: 3, nit: 1 }), through: '2026-11-01T00:00:00Z', days: 7 },
    { ...day('2026-11-02T00:00:00Z', { warning: 2 }), through: '2026-11-04T00:00:00Z', days: 3 },
  ]

  it('names its unit in the label of the chart and the first column of the table', async () => {
    render(<DailyChart series={weeks} severities={SEVERITIES} bucket="week" />)
    expect(screen.getByRole('img')).toHaveAccessibleName('Findings per week, 2 weeks, at most 4 a week, split by error, warning, nit')
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    expect(headers(screen.getByRole('table'))[0]).toBe('Week')
  })

  it('marks the short week in the table, and not the whole one', async () => {
    render(<DailyChart series={weeks} severities={SEVERITIES} bucket="week" />)
    await userEvent.click(screen.getByRole('button', { name: 'Show as a table' }))
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1)
    expect(within(rows[0]).getAllByRole('cell')[0]).toHaveTextContent(/^Week of Oct 26$/)
    expect(within(rows[1]).getAllByRole('cell')[0]).toHaveTextContent(/^Week of Nov 2 \(3 days\)$/)
  })

  it('keeps the daily wording when it is not told otherwise', async () => {
    render(<DailyChart series={[day('2026-12-01', { error: 2 })]} severities={SEVERITIES} />)
    expect(screen.getByRole('img')).toHaveAccessibleName(/^Findings per day, 1 days/)
  })
})
