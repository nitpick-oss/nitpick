import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import type { DayPoint } from '@/lib/types'
import { DailyChart, stack, stackPlace } from './daily-chart'

// The server's order: least severe first.
const SEVERITIES = ['nit', 'info', 'warning', 'error', 'critical']
const day = (d: string, by: Partial<Record<string, number>>): DayPoint => {
  const full = Object.fromEntries(SEVERITIES.map((s) => [s, by[s] ?? 0]))
  const findings = Object.values(full).reduce((a, b) => a + b, 0)
  return { day: d, reviews: 1, findings, errors: full.error + full.critical, by_severity: full }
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
    expect(Object.keys(data[0]).sort()).toEqual(['day', 'error', 'reviews'])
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
