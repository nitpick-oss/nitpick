import { ExternalLinkIcon } from 'lucide-react'
import { useState } from 'react'
import { RepoName, When } from '@/components/columns'
import { SeverityBadge } from '@/components/severity-badge'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination } from '@/components/data-table/pagination'
import { SearchInput } from '@/components/data-table/toolbar'
import { useScope } from '@/components/layout/insights-controls'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { useApi } from '@/hooks/use-api'

type VulnerabilityRow = {
  repo: string
  advisory_id: string
  package: string
  ecosystem: string
  version: string
  fixed_version?: string
  severity: string
  title: string
  url?: string
  updated_at: string
}

type VulnerabilitiesResponse = {
  items: VulnerabilityRow[]
  total: number
  page: number
  page_size: number
  pages: number
  by_severity: Record<string, number>
  repos: string[]
}

const SEVERITY_OPTIONS = ['critical', 'error', 'warning', 'info', 'nit']

function AdvisoryLink({ id, url }: { id: string; url?: string }) {
  if (!url || !/^https?:\/\//i.test(url)) {
    return <span className="font-mono text-xs">{id}</span>
  }
  return (
    <a href={url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 font-mono text-xs hover:underline">
      {id}
      <ExternalLinkIcon className="text-muted-foreground size-3" aria-hidden />
      <span className="sr-only"> (opens in a new tab)</span>
    </a>
  )
}

export default function Vulnerabilities() {
  const { repo } = useScope()
  const [severity, setSeverity] = useState('')
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(25)

  const { data, error, loading, reload } = useApi<VulnerabilitiesResponse>('/v1/insights/vulnerabilities', {
    repo: repo || undefined,
    severity: severity || undefined,
    q: q || undefined,
    page,
    page_size: pageSize,
  })

  const columns: Column<VulnerabilityRow>[] = [
    { id: 'severity', header: 'Severity', required: true, cell: (v) => <SeverityBadge severity={v.severity} /> },
    { id: 'advisory', header: 'Advisory', required: true, cell: (v) => <AdvisoryLink id={v.advisory_id} url={v.url} /> },
    { id: 'repo', header: 'Repository', required: true, cell: (v) => <RepoName repo={v.repo} /> },
    {
      id: 'package',
      header: 'Package',
      cell: (v) => (
        <span className="font-mono text-xs">
          {v.package}
          {v.version ? `@${v.version}` : ''}
        </span>
      ),
    },
    { id: 'fixed', header: 'Fixed in', className: 'hidden md:table-cell', cell: (v) => <span className="font-mono text-xs">{v.fixed_version || '–'}</span> },
    { id: 'title', header: 'Summary', className: 'hidden lg:table-cell', cell: (v) => v.title || '–' },
    { id: 'updated', header: 'Updated', className: 'hidden sm:table-cell', cell: (v) => <When at={v.updated_at} /> },
  ]

  const counts = data?.by_severity ?? {}

  return (
    <>
      <PageHeader
        title="Vulnerabilities"
        description="Known package advisories reported across repositories, ranked by severity."
      />
      {Object.keys(counts).length > 0 && (
        <div className="flex flex-wrap gap-2">
          {SEVERITY_OPTIONS.filter((s) => (counts[s] ?? 0) > 0).map((s) => (
            <Badge key={s} variant="secondary" className="font-normal">
              {s}: {counts[s]}
            </Badge>
          ))}
        </div>
      )}
      <DataTable
        columns={columns}
        rows={data?.items ?? []}
        rowKey={(v) => `${v.repo}:${v.advisory_id}:${v.package}:${v.version}`}
        loading={loading}
        error={error}
        onRetry={reload}
        caption="Repository vulnerabilities"
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              value={q}
              onChange={(v) => {
                setQ(v)
                setPage(1)
              }}
              placeholder="Search advisories or packages"
              label="Search vulnerabilities"
            />
            <select
              aria-label="Filter by severity"
              value={severity}
              onChange={(e) => {
                setSeverity(e.target.value)
                setPage(1)
              }}
              className="border-input bg-background h-8 rounded-md border px-2 text-xs"
            >
              <option value="">All severities</option>
              {SEVERITY_OPTIONS.map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
          </div>
        }
        empty={<EmptyState title={q || severity ? 'No vulnerabilities match these filters' : 'No known vulnerabilities reported'} />}
        pager={
          data &&
          ((position) => (
            <Pagination
              page={data.page}
              pageSize={data.page_size}
              pages={data.pages}
              total={data.total}
              onPage={setPage}
              onPageSize={(n) => {
                setPageSize(n)
                setPage(1)
              }}
              position={position}
            />
          ))
        }
      />
    </>
  )
}
