import { CopyIcon } from 'lucide-react'
import { useState } from 'react'
import { PageHeader } from '@/components/page-header'
import { ErrorState } from '@/components/state'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { useApi } from '@/hooks/use-api'
import type { SystemInfo } from '@/lib/types'

/** How long the server has been up, in the largest two units, so a restart is easy to see. */
export function uptimeOf(seconds: number): string {
  if (seconds < 60) return `${seconds}s`
  const m = Math.floor(seconds / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h ${m % 60}m`
  return `${Math.floor(h / 24)}d ${h % 24}h`
}

/** The line to paste into a release check: the facts that say which build this is. */
export function summaryOf(s: SystemInfo): string {
  return `nitpick-server ${s.version} (${s.commit.slice(0, 12)}) ${s.go_version} ${s.platform}, ${s.database}, components: ${s.components.join(' ') || 'none'}`
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="grid grid-cols-[10rem_1fr] gap-3 border-b py-2.5 last:border-b-0 text-sm">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="break-words">{children}</dd>
    </div>
  )
}

export default function AdminSystem() {
  const { data, loading, error, reload } = useApi<SystemInfo>('/v1/admin/system')
  const [copied, setCopied] = useState(false)

  if (error) return <ErrorState error={error} onRetry={reload} />
  if (loading || !data) return <Skeleton className="h-64 max-w-3xl" aria-label="Loading the system details" />

  async function copy() {
    try {
      await navigator.clipboard.writeText(summaryOf(data!))
      setCopied(true)
    } catch {
      setCopied(false)
    }
  }

  return (
    <>
      <PageHeader title="System" description="What this server is and what it was started with. Compare it with the release you meant to deploy." />
      {!data.stamped && (
        <Alert className="mb-4">
          <AlertTitle>This build was not given a version</AlertTitle>
          <AlertDescription>It reports itself as development. A released image carries its version and the commit it was built from, so this one was built some other way.</AlertDescription>
        </Alert>
      )}
      <dl className="max-w-3xl rounded-md border px-4">
        <Row label="Version">
          <span className="flex flex-wrap items-center gap-2">
            <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{data.version}</code>
            {data.stamped ? <Badge variant="outline">release</Badge> : <Badge variant="destructive">development</Badge>}
          </span>
        </Row>
        <Row label="Commit">{data.commit === 'unknown' ? <span className="text-muted-foreground">not recorded</span> : <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{data.commit}</code>}</Row>
        <Row label="Built with">
          {data.go_version} on {data.platform}
        </Row>
        <Row label="Running for">
          {uptimeOf(data.uptime_seconds)} <span className="text-muted-foreground">(since {new Date(data.started).toLocaleString()})</span>
        </Row>
        <Row label="Database">{data.database}</Row>
        <Row label="Components">
          {data.components.length === 0 ? <span className="text-muted-foreground">none</span> : <span className="flex flex-wrap gap-1.5">{data.components.map((c) => <Badge key={c} variant="secondary">{c}</Badge>)}</span>}
        </Row>
        <Row label="Sign-in providers">{data.providers.length === 0 ? <span className="text-muted-foreground">none</span> : data.providers.join(', ')}</Row>
        <Row label="Connection limits">
          <span className="flex flex-col gap-0.5">
            {Object.entries(data.limits).map(([k, v]) => (
              <span key={k}>
                <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{k}</code> {v}
              </span>
            ))}
          </span>
          <span className="text-muted-foreground mt-1 block text-xs">A proxy in front of this server needs a timeout of its own above the longest call it should carry.</span>
        </Row>
      </dl>
      <div className="mt-4">
        <Button variant="outline" size="sm" onClick={copy}>
          <CopyIcon /> {copied ? 'Copied' : 'Copy a summary'}
        </Button>
      </div>
    </>
  )
}
