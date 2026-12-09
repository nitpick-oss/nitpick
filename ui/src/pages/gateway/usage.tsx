import { useState } from 'react'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Card, CardContent } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useApi } from '@/hooks/use-api'
import { formatNumber } from '@/lib/format'
import { usd } from '@/lib/gateway'
import type { GatewayUsage, UsageLine } from '@/lib/types'

function Figure({ label, value, hint }: { label: string; value?: string; hint?: string }) {
  return (
    <Card size="sm">
      <CardContent className="space-y-1">
        <p className="text-muted-foreground text-sm font-medium">{label}</p>
        {value === undefined ? <Skeleton className="h-8 w-20" /> : <p className="text-3xl font-semibold tracking-tight tabular-nums">{value}</p>}
        <p className="text-muted-foreground min-h-5 text-xs">{hint}</p>
      </CardContent>
    </Card>
  )
}

const PERIODS = [
  { value: '7', label: 'Last 7 days' },
  { value: '30', label: 'Last 30 days' },
  { value: '90', label: 'Last 90 days' },
]

function lines(first: string, rows: UsageLine[] | undefined, caption: string, loading: boolean, error: unknown, reload: () => void) {
  const columns: Column<UsageLine>[] = [
    { id: 'key', header: first, required: true, cell: (l) => <span className="font-medium break-all">{l.key}</span> },
    { id: 'cost', header: 'Spent', required: true, align: 'right', cell: (l) => usd(l.cost_usd) },
    { id: 'calls', header: 'Calls', align: 'right', cell: (l) => formatNumber(l.calls) },
    { id: 'in', header: 'Tokens in', className: 'hidden sm:table-cell', align: 'right', cell: (l) => formatNumber(l.input_tokens) },
    { id: 'out', header: 'Tokens out', className: 'hidden sm:table-cell', align: 'right', cell: (l) => formatNumber(l.output_tokens) },
  ]
  return (
    <DataTable
      columns={columns}
      rows={rows ?? []}
      rowKey={(l) => l.key}
      loading={loading}
      error={error}
      onRetry={reload}
      caption={caption}
      columnsMenu={false}
      empty={<EmptyState title="Nothing spent in this period">Calls through the gateway appear here as they settle.</EmptyState>}
    />
  )
}

export default function GatewayUsagePage() {
  const [days, setDays] = useState('30')
  const usage = useApi<GatewayUsage>('/v1/gateway/admin/usage', { days })
  const u = usage.data
  return (
    <>
      <PageHeader
        title="Usage"
        description="What was spent through the gateway, from its ledger. The ledger keeps counts and costs only, never a prompt or an answer."
        actions={
          <Select items={PERIODS} value={days} onValueChange={(v) => setDays(v ?? '30')}>
            <SelectTrigger className="w-40" aria-label="Period">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {PERIODS.map((p) => (
                <SelectItem key={p.value} value={p.value}>
                  {p.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        }
      />
      <div className="grid gap-3 sm:grid-cols-3">
        <Figure label="Spent" value={u && usd(u.total_usd)} />
        <Figure label="Calls" value={u && formatNumber(u.calls)} />
        <Figure label="Estimated" value={u && formatNumber(u.estimated_calls)} hint="Calls the provider gave no usage for, charged at what was reserved." />
      </div>
      <h2 className="text-lg font-semibold tracking-tight">By person</h2>
      {lines('Person', u?.by_person, 'Spend by person', usage.loading, usage.error, usage.reload)}
      <h2 className="text-lg font-semibold tracking-tight">By model</h2>
      {lines('Model', u?.by_model, 'Spend by model', usage.loading, usage.error, usage.reload)}
      <h2 className="text-lg font-semibold tracking-tight">By day (UTC)</h2>
      {lines('Day', u?.by_day, 'Spend by day', usage.loading, usage.error, usage.reload)}
    </>
  )
}
