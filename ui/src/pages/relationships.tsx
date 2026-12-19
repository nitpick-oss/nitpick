import { ArrowRightIcon } from 'lucide-react'
import { useState } from 'react'
import { RepoName, When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { SearchInput } from '@/components/data-table/toolbar'
import { useScope } from '@/components/layout/insights-controls'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { useApi } from '@/hooks/use-api'

type RelationshipNode = {
  repo: string
  inbound: number
  outbound: number
}

type RelationshipEdge = {
  source_repo: string
  target_repo: string
  kind: string
  ecosystem?: string
  package?: string
  version?: string
  updated_at: string
}

type RelationshipsResponse = {
  nodes: RelationshipNode[]
  edges: RelationshipEdge[]
}

export default function Relationships() {
  const { repo } = useScope()
  const [q, setQ] = useState('')
  const { data, error, loading, reload } = useApi<RelationshipsResponse>('/v1/insights/relationships', {
    repo: repo || undefined,
    q: q || undefined,
  })

  const nodes = data?.nodes ?? []
  const edges = data?.edges ?? []

  const edgeColumns: Column<RelationshipEdge>[] = [
    {
      id: 'edge',
      header: 'Dependency',
      required: true,
      cell: (e) => (
        <span className="inline-flex items-center gap-1.5">
          <RepoName repo={e.source_repo} />
          <ArrowRightIcon className="text-muted-foreground size-3.5" aria-hidden />
          <RepoName repo={e.target_repo} />
        </span>
      ),
    },
    { id: 'kind', header: 'Kind', cell: (e) => <Badge variant="secondary" className="font-normal">{e.kind.replaceAll('_', ' ')}</Badge> },
    {
      id: 'package',
      header: 'Package',
      className: 'hidden md:table-cell',
      cell: (e) =>
        e.package ? (
          <span className="font-mono text-xs">
            {e.package}
            {e.version ? `@${e.version}` : ''}
          </span>
        ) : (
          <span className="text-muted-foreground">–</span>
        ),
    },
    { id: 'ecosystem', header: 'Ecosystem', className: 'hidden lg:table-cell', cell: (e) => e.ecosystem || <span className="text-muted-foreground">–</span> },
    { id: 'updated', header: 'Updated', className: 'hidden sm:table-cell', cell: (e) => <When at={e.updated_at} /> },
  ]

  return (
    <>
      <PageHeader
        title="Relationships"
        description="Cross-repository dependency edges derived from reported package manifests across the hub."
      />
      {nodes.length > 0 && (
        <Card>
          <CardHeader>
            <CardTitle>Connected repositories ({nodes.length})</CardTitle>
            <CardDescription>Repositories ranked by inbound dependents and outbound internal dependencies.</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap gap-2">
            {nodes.map((n) => (
              <Badge key={n.repo} variant="outline" className="font-normal">
                <span className="font-mono">{n.repo}</span>
                <span className="text-muted-foreground ml-1.5">
                  in: {n.inbound} · out: {n.outbound}
                </span>
              </Badge>
            ))}
          </CardContent>
        </Card>
      )}
      <DataTable
        columns={edgeColumns}
        rows={edges}
        rowKey={(e) => `${e.source_repo}->${e.target_repo}:${e.kind}:${e.package ?? ''}`}
        loading={loading}
        error={error}
        onRetry={reload}
        caption="Repository relationships"
        toolbar={<SearchInput value={q} onChange={setQ} placeholder="Search repositories or packages" label="Search relationships" />}
        empty={<EmptyState title={q ? 'No relationships match this search' : 'No cross-repository relationships reported yet'} />}
      />
    </>
  )
}
