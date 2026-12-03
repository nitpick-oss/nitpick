import { ChevronDownIcon } from 'lucide-react'
import { useState } from 'react'
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from 'recharts'
import { Button } from '@/components/ui/button'
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from '@/components/ui/chart'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { formatCompact, formatDay, formatMonth, formatNumber } from '@/lib/format'
import type { Bucket, DayPoint } from '@/lib/types'
import { bucketLabel } from './daily-chart'

const config: ChartConfig = { tokens: { label: 'Tokens', color: 'var(--chart-1)' } }

/**
 * The rows the chart draws. A point where no review reported tokens has no value and not a zero, so
 * no bar is drawn for it: a bar of nothing would read as a period that cost nothing.
 */
export function tokenRows(series: DayPoint[]) {
  return series.map((d) => ({ ...d, token_reviews: d.token_reviews ?? 0, shown: (d.token_reviews ?? 0) > 0 ? (d.tokens ?? 0) : undefined }))
}

/**
 * Tokens per day, week or month. A bar covers only the reviews that reported tokens, so the table
 * lists how many those were beside the reviews of the period, and a period nobody reported says so.
 */
export function TokensChart({ series, bucket = 'day' }: { series: DayPoint[]; bucket?: Bucket }) {
  const [table, setTable] = useState(false)
  const rows = tokenRows(series)
  const most = Math.max(...rows.map((r) => r.shown ?? 0), 0)
  const missing = rows.filter((r) => r.shown === undefined).length
  const note = missing ? `, ${missing} of ${rows.length} with no figure reported` : ''
  return (
    <div className="space-y-3">
      <ChartContainer config={config} className="aspect-auto h-56 w-full" role="img" aria-label={`Tokens per ${bucket}, ${rows.length} ${bucket}s, at most ${formatNumber(most)} a ${bucket}${note}`}>
        <BarChart data={rows} margin={{ left: 0, right: 8, top: 8 }} barCategoryGap="18%">
          <CartesianGrid vertical={false} />
          <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} minTickGap={24} tickFormatter={(d: string) => (bucket === 'month' ? formatMonth(d) : formatDay(d))} />
          <YAxis tickLine={false} axisLine={false} width={40} allowDecimals={false} tickFormatter={formatCompact} />
          <ChartTooltip cursor={{ fillOpacity: 0.08 }} content={<ChartTooltipContent labelFormatter={(_, p) => (p[0] ? bucketLabel(p[0].payload as DayPoint, bucket) : '')} />} />
          <Bar dataKey="shown" name="tokens" fill="var(--color-tokens)" />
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
                <TableHead className="text-right">Reviews</TableHead>
                <TableHead className="text-right">Reported tokens</TableHead>
                <TableHead className="text-right">Tokens</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((d) => (
                <TableRow key={d.day}>
                  <TableCell>{bucketLabel(d, bucket)}</TableCell>
                  <TableCell className="text-right tabular-nums">{d.reviews}</TableCell>
                  <TableCell className="text-right tabular-nums">{d.token_reviews}</TableCell>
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
