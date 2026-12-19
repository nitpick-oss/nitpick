import { useState } from 'react'
import { RepoName, When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination } from '@/components/data-table/pagination'
import { SearchInput } from '@/components/data-table/toolbar'
import { useScope } from '@/components/layout/insights-controls'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { useApi } from '@/hooks/use-api'

type PackageRow = {
  repo: string
  ecosystem: string
  name: string
  version: string
  manifest_path: string
  direct: boolean
  updated_at: string
}

type PackagesResponse = {
  items: PackageRow[]
  total: number
  page: number
  page_size: number
  pages: number
  ecosystems: string[]
  repos: string[]
}

export default function Packages() {
  const { repo } = useScope()
  const [ecosystem, setEcosystem] = useState('')
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(25)

  const { data, error, loading, reload } = useApi<PackagesResponse>('/v1/insights/packages', {
    repo: repo || undefined,
    ecosystem: ecosystem || undefined,
    q: q || undefined,
    page,
    page_size: pageSize,
  })

  const columns: Column<PackageRow>[] = [
    { id: 'repo', header: 'Repository', required: true, cell: (p) => <RepoName repo={p.repo} /> },
    { id: 'name', header: 'Package', required: true, cell: (p) => <span className="font-mono text-xs">{p.name}</span> },
    { id: 'ecosystem', header: 'Ecosystem', cell: (p) => <Badge variant="secondary" className="font-normal">{p.ecosystem}</Badge> },
    { id: 'version', header: 'Version', cell: (p) => <span className="font-mono text-xs">{p.version || '–'}</span> },
    {
      id: 'direct',
      header: 'Kind',
      className: 'hidden md:table-cell',
      cell: (p) => <Badge variant="outline" className="font-normal">{p.direct ? 'direct' : 'indirect'}</Badge>,
    },
    { id: 'manifest', header: 'Manifest', className: 'hidden lg:table-cell', cell: (p) => <span className="text-muted-foreground font-mono text-xs">{p.manifest_path || '–'}</span> },
    { id: 'updated', header: 'Updated', className: 'hidden sm:table-cell', cell: (p) => <When at={p.updated_at} /> },
  ]

  const ecosystems = data?.ecosystems ?? []

  return (
    <>
      <PageHeader
        title="Packages"
        description="Declared dependencies extracted from repository manifests in the latest reported snapshots."
      />
      <DataTable
        columns={columns}
        rows={data?.items ?? []}
        rowKey={(p) => `${p.repo}:${p.ecosystem}:${p.name}:${p.version}:${p.manifest_path}`}
        loading={loading}
        error={error}
        onRetry={reload}
        caption="Repository packages"
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              value={q}
              onChange={(v) => {
                setQ(v)
                setPage(1)
              }}
              placeholder="Search packages or manifests"
              label="Search packages"
            />
            {ecosystems.length > 0 && (
              <select
                aria-label="Filter by ecosystem"
                value={ecosystem}
                onChange={(e) => {
                  setEcosystem(e.target.value)
                  setPage(1)
                }}
                className="border-input bg-background h-8 rounded-md border px-2 text-xs"
              >
                <option value="">All ecosystems</option>
                {ecosystems.map((eco) => (
                  <option key={eco} value={eco}>
                    {eco}
                  </option>
                ))}
              </select>
            )}
          </div>
        }
        empty={<EmptyState title={q || ecosystem ? 'No packages match these filters' : 'No dependency snapshots reported yet'} />}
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
