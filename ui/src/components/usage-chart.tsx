import { ChevronDownIcon } from 'lucide-react'
import { useState } from 'react'
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from 'recharts'
import { Button } from '@/components/ui/button'
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from '@/components/ui/chart'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { formatCompact, formatDay, formatMonth, formatNumber } from '@/lib/format'
import type { Bucket, DayPoint } from '@/lib/types'
import { bucketLabel } from './daily-chart'

/** What a chart of one reported figure reads from a point: the figure, and how many reviews reported it. */
export type Measure = 'tokens' | 'lines' | 'reviews'

const FIELDS: Record<Measure, { label: string; value: (d: DayPoint) => number | undefined; reporting: (d: DayPoint) => number | undefined }> = {
  tokens: { label: 'Tokens', value: (d) => d.tokens, reporting: (d) => d.token_reviews },
  lines: { label: 'Lines', value: (d) => d.lines, reporting: (d) => d.scope_reviews },
  // Every review is counted, so a quiet period is a real zero and the table has no reported column.
  reviews: { label: 'Reviews', value: (d) => d.reviews, reporting: () => 1 },
}

const config = (m: Measure): ChartConfig => ({ [m]: { label: FIELDS[m].label, color: 'var(--chart-1)' } })

/**
 * The rows the chart draws. A point where no review reported the figure has no value and not a
 * zero, so no bar is drawn for it: a bar of nothing would read as a period that read or cost
 * nothing. A point that says reviews reported with the sum missing is a reported zero.
 */
export function measureRows(series: DayPoint[], measure: Measure) {
  const f = FIELDS[measure]
  return series.map((d) => ({ ...d, reported: f.reporting(d) ?? 0, shown: (f.reporting(d) ?? 0) > 0 ? (f.value(d) ?? 0) : undefined }))
}

/**
 * One reported figure per day, week or month. A bar covers only the reviews that reported it, so
 * the table lists how many those were beside the reviews of the period, and a period nobody
 * reported says so.
 */
export function UsageChart({ series, bucket = 'day', measure }: { series: DayPoint[]; bucket?: Bucket; measure: Measure }) {
  const [table, setTable] = useState(false)
  const rows = measureRows(series, measure)
  const label = FIELDS[measure].label
  const most = Math.max(...rows.map((r) => r.shown ?? 0), 0)
  const missing = rows.filter((r) => r.shown === undefined).length
  const note = missing ? `, ${missing} of ${rows.length} with no figure reported` : ''
  return (
    <div className="space-y-3">
      <ChartContainer config={config(measure)} className="aspect-auto h-56 w-full" role="img" aria-label={`${label} per ${bucket}, ${rows.length} ${bucket}s, at most ${formatNumber(most)} a ${bucket}${note}`}>
        <BarChart data={rows} margin={{ left: 0, right: 8, top: 8 }} barCategoryGap="18%">
          <CartesianGrid vertical={false} />
          <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} minTickGap={24} tickFormatter={(d: string) => (bucket === 'month' ? formatMonth(d) : formatDay(d))} />
          <YAxis tickLine={false} axisLine={false} width={40} allowDecimals={false} tickFormatter={formatCompact} />
          <ChartTooltip cursor={{ fillOpacity: 0.08 }} content={<ChartTooltipContent labelFormatter={(_, p) => (p[0] ? bucketLabel(p[0].payload as DayPoint, bucket) : '')} />} />
          <Bar dataKey="shown" name={measure} fill={`var(--color-${measure})`} />
        </BarChart>
      </ChartContainer>
      <Button variant="ghost" size="sm" onClick={() => setTable((t) => !t)} aria-expanded={table}>
        <ChevronDownIcon className={table ? 'rotate-180' : ''} />
        {table ? 'Hide the table' : 'Show as a table'}
      </Button>
      {table && (
        <div className="max-h-72 overflow-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{bucket[0].toUpperCase() + bucket.slice(1)}</TableHead>
                {measure !== 'reviews' && <TableHead className="text-right">Reviews</TableHead>}
                {measure !== 'reviews' && <TableHead className="text-right">Reported {label.toLowerCase()}</TableHead>}
                <TableHead className="text-right">{label}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((d) => (
                <TableRow key={d.day}>
                  <TableCell>{bucketLabel(d, bucket)}</TableCell>
                  {measure !== 'reviews' && <TableCell className="text-right tabular-nums">{d.reviews}</TableCell>}
                  {measure !== 'reviews' && <TableCell className="text-right tabular-nums">{d.reported}</TableCell>}
                  <TableCell className="text-right tabular-nums">{d.shown === undefined ? 'Not recorded' : formatNumber(d.shown)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  )
}
