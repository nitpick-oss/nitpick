import { ChevronDownIcon } from 'lucide-react'
import { useState } from 'react'
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from 'recharts'
import { Button } from '@/components/ui/button'
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent, type ChartConfig } from '@/components/ui/chart'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { formatDay, formatMonth } from '@/lib/format'
import type { Bucket, DayPoint } from '@/lib/types'

const label = (s: string) => `${s[0].toUpperCase()}${s.slice(1)}`

const UNIT: Record<Bucket, string> = { day: 'day', week: 'week', month: 'month' }

/**
 * What a point is called on an axis, in a tooltip and in the table. A week is named by the day it
 * starts on and a month by its name. A bucket that covers fewer days than a whole week or month
 * says how many, because the edge of the period cuts the first and last one short and a short bar
 * would otherwise read as a quiet week.
 */
export function bucketLabel(p: Pick<DayPoint, 'day' | 'days'>, bucket: Bucket): string {
  if (bucket === 'day') return formatDay(p.day)
  const start = new Date(p.day)
  const whole = bucket === 'week' ? 7 : new Date(Date.UTC(start.getUTCFullYear(), start.getUTCMonth() + 1, 0)).getUTCDate()
  const name = bucket === 'week' ? `Week of ${formatDay(p.day)}` : formatMonth(p.day)
  return p.days < whole ? `${name} (${p.days} ${p.days === 1 ? 'day' : 'days'})` : name
}

/**
 * Where a legend or tooltip entry sits: its place in the stack, base first. Recharts sorts both
 * by name unless told otherwise, which put warning after nit and broke "the same order everywhere".
 */
export const stackPlace = (shown: string[]) => (item: { dataKey?: unknown; value?: unknown }) => {
  const at = shown.indexOf(String(item.dataKey ?? item.value))
  return at < 0 ? shown.length : at
}

/**
 * The series a chart stacks and the rows it draws. The server lists severities least severe
 * first and the stack reads most severe first, so the order is reversed here, once, and a
 * severity with no finding in the period is left out. Each row has one key per shown severity.
 */
export function stack(series: DayPoint[], severities: string[]) {
  const shown = [...severities].reverse().filter((s) => series.some((d) => (d.by_severity[s] ?? 0) > 0))
  const data = series.map((d) => ({ day: d.day, through: d.through, days: d.days, reviews: d.reviews, ...Object.fromEntries(shown.map((s) => [s, d.by_severity[s] ?? 0])) }))
  return { shown, data }
}

/**
 * Findings per day, week or month, one stacked series per severity with the most severe at the base. Five
 * colours cannot all be told apart by hue alone, so the order is fixed and the same in the
 * stack, the legend, the tooltip and the table; the ramp in index.css also rises in lightness
 * from the base, and every number is in the tooltip and the table. A severity with no finding
 * in the whole period has no series, no legend entry and no table column, so a period of
 * warnings only does not carry four empty names.
 */
export function DailyChart({ series, severities, bucket = 'day' }: { series: DayPoint[]; severities: string[]; bucket?: Bucket }) {
  const [table, setTable] = useState(false)
  // The server lists them least severe first. The stack and every list read most severe first.
  const { shown, data } = stack(series, severities)
  const config: ChartConfig = Object.fromEntries(shown.map((s) => [s, { label: label(s), color: `var(--color-${s})` }]))
  const most = Math.max(...series.map((d) => d.findings), 0)
  const split = shown.length ? `, split by ${shown.join(', ')}` : ', none in the period'
  return (
    <div className="space-y-3">
      <ChartContainer config={config} className="chart-findings aspect-auto h-64 w-full" role="img" aria-label={`Findings per ${UNIT[bucket]}, ${series.length} ${UNIT[bucket]}s, at most ${most} a ${UNIT[bucket]}${split}`}>
        <BarChart data={data} margin={{ left: 0, right: 8, top: 8 }} barCategoryGap="18%">
          <CartesianGrid vertical={false} />
          <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} minTickGap={24} tickFormatter={(d: string) => (bucket === 'month' ? formatMonth(d) : formatDay(d))} />
          <YAxis tickLine={false} axisLine={false} width={32} allowDecimals={false} />
          <ChartTooltip cursor={{ fillOpacity: 0.08 }} itemSorter={stackPlace(shown)} content={<ChartTooltipContent labelFormatter={(_, p) => (p[0] ? bucketLabel(p[0].payload as DayPoint, bucket) : '')} />} />
          <ChartLegend itemSorter={stackPlace(shown)} content={<ChartLegendContent className="flex-wrap" />} />
          {shown.map((s) => (
            // A thin gap in the card's colour between segments, so two neighbours never merge into one block.
            // The corners are square: a radius is per series, so it rounds the top of a day only when its top series is not zero.
            <Bar key={s} dataKey={s} stackId="a" fill={`var(--color-${s})`} stroke="var(--card)" strokeWidth={1} />
          ))}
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
                <TableHead>{label(UNIT[bucket])}</TableHead>
                <TableHead className="text-right">Reviews</TableHead>
                <TableHead className="text-right">Findings</TableHead>
                {shown.map((s) => (
                  <TableHead key={s} className="text-right">
                    {label(s)}
                  </TableHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {series.map((d) => (
                <TableRow key={d.day}>
                  <TableCell>{bucketLabel(d, bucket)}</TableCell>
                  <TableCell className="text-right tabular-nums">{d.reviews}</TableCell>
                  <TableCell className="text-right tabular-nums">{d.findings}</TableCell>
                  {shown.map((s) => (
                    <TableCell key={s} className="text-right tabular-nums">
                      {d.by_severity[s] ?? 0}
                    </TableCell>
                  ))}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  )
}
