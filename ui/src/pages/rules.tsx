import { useState } from 'react'
import { RepoName, When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { SearchInput } from '@/components/data-table/toolbar'
import { useScope } from '@/components/layout/insights-controls'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { useApi } from '@/hooks/use-api'

type RepoPolicyRow = {
  repo: string
  review_mode: string
  min_severity: string
  fail_on: string
  whole_pr: boolean
  analyzers: string[]
  custom_rules: string[]
  learnings_mode?: string
  updated_at: string
}

export default function Rules() {
  const { repo } = useScope()
  const [q, setQ] = useState('')
  const { data, error, loading, reload } = useApi<{ items: RepoPolicyRow[] }>('/v1/insights/rules', {
    repo: repo || undefined,
    q: q || undefined,
  })

  const columns: Column<RepoPolicyRow>[] = [
    { id: 'repo', header: 'Repository', required: true, cell: (r) => <RepoName repo={r.repo} /> },
    { id: 'mode', header: 'Mode', cell: (r) => <Badge variant="secondary" className="font-normal">{r.review_mode || 'default'}</Badge> },
    {
      id: 'thresholds',
      header: 'Thresholds',
      cell: (r) => (
        <span className="font-mono text-xs">
          min: {r.min_severity || '–'} · fail: {r.fail_on || 'none'}
        </span>
      ),
    },
    {
      id: 'analyzers',
      header: 'Analyzers',
      className: 'hidden md:table-cell',
      cell: (r) =>
        r.analyzers.length ? (
          <span className="flex flex-wrap gap-1">
            {r.analyzers.map((a) => (
              <Badge key={a} variant="outline" className="font-normal">
                {a}
              </Badge>
            ))}
          </span>
        ) : (
          <span className="text-muted-foreground">–</span>
        ),
    },
    {
      id: 'custom_rules',
      header: 'Custom rules',
      className: 'hidden lg:table-cell',
      cell: (r) =>
        r.custom_rules.length ? (
          <span className="text-xs">{r.custom_rules.length} rule{r.custom_rules.length === 1 ? '' : 's'}</span>
        ) : (
          <span className="text-muted-foreground">–</span>
        ),
    },
    { id: 'updated', header: 'Updated', className: 'hidden sm:table-cell', cell: (r) => <When at={r.updated_at} /> },
  ]

  return (
    <>
      <PageHeader
        title="Rules"
        description="Redacted effective review policies (.nitpick.yaml) reported by each repository. Provider keys and credentials are never stored."
      />
      <DataTable
        columns={columns}
        rows={data?.items ?? []}
        rowKey={(r) => r.repo}
        loading={loading}
        error={error}
        onRetry={reload}
        caption="Repository review rules"
        toolbar={<SearchInput value={q} onChange={setQ} placeholder="Search repos, analyzers, or rules" label="Search rules" />}
        empty={<EmptyState title={q ? 'No repository policy matches' : 'No repository policies reported yet'} />}
      />
    </>
  )
}
