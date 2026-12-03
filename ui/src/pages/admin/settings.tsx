import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { useApi } from '@/hooks/use-api'
import type { SettingRow } from '@/lib/types'

type Answer = { settings: SettingRow[]; unknown_stored: string[] }

const sourceNote: Record<string, string> = {
  file: 'the configuration file',
  database: 'set at run time',
  default: 'the default',
}

// A value is shown as the server holds it. A secret has none to show: the server
// sends only that one is set, so the page cannot say where it lives.
function shown(row: SettingRow): string {
  if (!row.set) return 'not set'
  if (row.secret) return 'set'
  if (Array.isArray(row.value)) return row.value.join(', ')
  return String(row.value)
}

export default function AdminSettings() {
  const { data, loading, error, reload } = useApi<Answer>('/v1/admin/settings')
  const rows = data?.settings ?? []

  const columns: Column<SettingRow>[] = [
    { id: 'key', header: 'Setting', required: true, cell: (r) => <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{r.key}</code> },
    {
      id: 'value',
      header: 'Value',
      required: true,
      cell: (r) => <span className={r.set ? 'break-all' : 'text-muted-foreground'}>{shown(r)}</span>,
    },
    {
      id: 'source',
      header: 'Set by',
      required: true,
      cell: (r) => (
        <span className="flex flex-wrap items-center gap-1.5">
          <span>{r.set ? (sourceNote[r.source] ?? r.source) : 'nothing'}</span>
          {r.overridden && <Badge variant="outline">hides a different value in the database</Badge>}
        </span>
      ),
    },
  ]

  return (
    <>
      <PageHeader title="Settings" description="The settings the server is running with, read only. Change one in the configuration file; a secret shows only that it is set." />
      <DataTable columns={columns} rows={rows} rowKey={(r) => r.key} loading={loading} error={error} onRetry={reload} caption="Server settings" columnsMenu={false} empty={<EmptyState title="This server knows no settings" />} />
      {(data?.unknown_stored.length ?? 0) > 0 && (
        <p className="text-muted-foreground mt-3 text-sm">
          The database holds settings this server does not know and ignores: {data?.unknown_stored.join(', ')}. A newer server may have written them.
        </p>
      )}
    </>
  )
}
