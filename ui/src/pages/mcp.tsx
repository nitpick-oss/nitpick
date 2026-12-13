import { CheckIcon, CopyIcon, KeyRoundIcon } from 'lucide-react'
import { useState } from 'react'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState, ErrorState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { Button, LinkButton } from '@/components/ui/button'
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useApi } from '@/hooks/use-api'
import { canAdminister } from '@/lib/session'
import type { MCPInfo, MCPToolInfo } from '@/lib/types'

export type SnippetKind = 'claude' | 'json' | 'curl'

/** Client configuration snippet referencing the token through an environment variable, never inline. */
export function snippetFor(kind: SnippetKind, url: string): string {
  switch (kind) {
    case 'claude':
      return `claude mcp add --transport http nitpick-insights ${url} \\\n  --header "Authorization: Bearer \${NITPICK_INSIGHTS_TOKEN}"`
    case 'json':
      return JSON.stringify(
        {
          mcpServers: {
            'nitpick-insights': {
              url,
              headers: {
                Authorization: 'Bearer ${NITPICK_INSIGHTS_TOKEN}',
              },
            },
          },
        },
        null,
        2,
      )
    case 'curl':
      return `curl -sS ${url} \\\n  -H "Authorization: Bearer \${NITPICK_INSIGHTS_TOKEN}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"jsonrpc":"2.0","id":1,"method":"skills/list"}'`
  }
}

export default function InsightsMCP() {
  const { data, loading, error, reload } = useApi<MCPInfo>('/v1/insights/mcp')
  const [kind, setKind] = useState<SnippetKind>('claude')
  const [copiedKey, setCopiedKey] = useState<'url' | 'snippet' | null>(null)
  const admin = canAdminister()

  if (error && !data) {
    return (
      <>
        <PageHeader title="MCP" />
        <Card>
          <ErrorState error={error} onRetry={reload} />
        </Card>
      </>
    )
  }

  if (loading || !data) {
    return (
      <>
        <PageHeader title="MCP" />
        <Skeleton className="h-64 w-full" aria-label="Loading the MCP endpoint details" />
      </>
    )
  }

  const origin = typeof window !== 'undefined' && window.location.origin ? window.location.origin : ''
  const endpointURL = `${origin}${data.endpoint}`
  const snippet = snippetFor(kind, endpointURL)

  async function copy(target: 'url' | 'snippet', text: string) {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedKey(target)
    } catch {
      setCopiedKey(null)
    }
  }

  const toolColumns: Column<MCPToolInfo>[] = [
    {
      id: 'name',
      header: 'Tool',
      required: true,
      cell: (t) => (
        <div className="min-w-0">
          <code className="bg-muted rounded px-1.5 py-0.5 text-xs font-medium">{t.name}</code>
          <div className="text-muted-foreground mt-0.5 text-xs">{t.title}</div>
        </div>
      ),
    },
    {
      id: 'description',
      header: 'What it does',
      required: true,
      cell: (t) => <span className="text-sm">{t.description}</span>,
    },
    {
      id: 'scope',
      header: 'Access',
      className: 'whitespace-nowrap',
      cell: (t) => (
        <span className="flex flex-wrap gap-1.5">
          <Badge variant={t.requires_write ? 'default' : 'secondary'}>{t.requires_write ? 'Write token' : 'Read token'}</Badge>
          {t.read_only && <Badge variant="outline">read-only</Badge>}
          {t.idempotent && <Badge variant="outline">idempotent</Badge>}
        </span>
      ),
    },
  ]

  return (
    <>
      <PageHeader
        title="MCP"
        description="Connect coding agents to this insights hub over streamable HTTP. Each request authenticates with its own bearer token, and read tokens never see write tools or write skills."
        actions={
          admin ? (
            <LinkButton to="/admin/tokens" variant="outline" size="sm">
              <KeyRoundIcon /> Make a token
            </LinkButton>
          ) : undefined
        }
      />

      <Card>
        <CardHeader>
          <CardTitle>Endpoint</CardTitle>
          <CardDescription>
            Stateless streamable HTTP endpoint advertising <code className="bg-muted rounded px-1 py-0.5 text-xs">{data.extension}</code>.
          </CardDescription>
          <CardAction>
            <Button variant="outline" size="sm" onClick={() => copy('url', endpointURL)}>
              {copiedKey === 'url' ? <CheckIcon /> : <CopyIcon />}
              {copiedKey === 'url' ? 'Copied' : 'Copy URL'}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="space-y-4">
          <code className="bg-muted block rounded-md px-3 py-2 text-sm break-all select-all" data-testid="mcp-endpoint-url">
            {endpointURL}
          </code>

          <div className="flex flex-wrap items-center justify-between gap-2">
            <ToggleGroup
              aria-label="Client configuration format"
              value={[kind]}
              onValueChange={(next) => {
                const picked = next[0] as SnippetKind | undefined
                if (picked) {
                  setKind(picked)
                  setCopiedKey(null)
                }
              }}
            >
              <ToggleGroupItem value="claude">Claude Code</ToggleGroupItem>
              <ToggleGroupItem value="json">JSON</ToggleGroupItem>
              <ToggleGroupItem value="curl">curl</ToggleGroupItem>
            </ToggleGroup>
            <Button variant="outline" size="sm" onClick={() => copy('snippet', snippet)}>
              {copiedKey === 'snippet' ? <CheckIcon /> : <CopyIcon />}
              {copiedKey === 'snippet' ? 'Copied' : 'Copy snippet'}
            </Button>
          </div>

          <pre className="bg-muted overflow-x-auto rounded-md p-3 text-xs leading-relaxed">
            <code data-testid="mcp-snippet">{snippet}</code>
          </pre>
        </CardContent>
      </Card>

      <DataTable
        columns={toolColumns}
        rows={data.tools}
        rowKey={(t) => t.name}
        loading={false}
        caption="Insights MCP tools"
        columnsMenu={false}
        empty={<EmptyState title="No MCP tools registered">This server exposed no insights tools.</EmptyState>}
      />

      <Card>
        <CardHeader>
          <CardTitle>Agent skills</CardTitle>
          <CardDescription>
            Served over <code className="bg-muted rounded px-1 py-0.5 text-xs">skills/list</code>, <code className="bg-muted rounded px-1 py-0.5 text-xs">skills/get</code>, and{' '}
            <code className="bg-muted rounded px-1 py-0.5 text-xs">resources/read</code> with SHA-256 digests.
          </CardDescription>
        </CardHeader>
        <CardContent>
          {data.skills.length === 0 ? (
            <EmptyState title="No skills loaded">This server did not load any insights skills.</EmptyState>
          ) : (
            <div className="grid gap-3 md:grid-cols-2">
              {data.skills.map((sk) => (
                <div key={sk.uri} className="rounded-lg border p-4">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="font-medium">{sk.name}</span>
                    <Badge variant={sk.requires_write ? 'default' : 'secondary'}>{sk.requires_write ? 'Write token' : 'Read token'}</Badge>
                  </div>
                  <p className="text-muted-foreground mt-1.5 text-sm">{sk.description}</p>
                  <div className="mt-3 flex flex-wrap gap-1.5">
                    {sk.resources.map((uri) => (
                      <code key={uri} className="bg-muted rounded px-1.5 py-0.5 text-xs break-all">
                        {uri}
                      </code>
                    ))}
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>
    </>
  )
}
