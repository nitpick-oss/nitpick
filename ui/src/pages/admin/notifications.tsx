import { PencilIcon, PlusIcon, SendIcon, Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { useApi } from '@/hooks/use-api'
import { sendJSON } from '@/lib/api'

type NotificationTarget = {
  id: number
  name: string
  format: string
  url: string
  events: string[]
  repo_filter: string
  enabled: boolean
  secret_set: boolean
  secret_hint?: string
  created_by: string
  created_at: string
  updated_at: string
}

type NotificationDelivery = {
  id: number
  target_id: number
  target_name: string
  event: string
  repo?: string
  status_code: number
  ok: boolean
  error?: string
  duration_ms: number
  delivered_at: string
}

type TargetsResponse = {
  targets: NotificationTarget[]
  formats: string[]
  events: string[]
  has_sealer: boolean
}

type DeliveriesResponse = {
  deliveries: NotificationDelivery[]
}

const EVENT_LABELS: Record<string, string> = {
  'review.high_risk': 'High-risk review',
  'review.incomplete': 'Incomplete review',
  'review.critical_vulnerability': 'Critical vulnerability',
  'gateway.spend_cap': 'Spend cap alert',
  'notification.test': 'Test delivery',
}

export default function AdminNotifications() {
  const targets = useApi<TargetsResponse>('/v1/admin/notifications/targets')
  const deliveries = useApi<DeliveriesResponse>('/v1/admin/notifications/deliveries')

  const [addOpen, setAddOpen] = useState(false)
  const [editing, setEditing] = useState<NotificationTarget | null>(null)
  const [name, setName] = useState('')
  const [format, setFormat] = useState('webhook')
  const [url, setUrl] = useState('')
  const [secret, setSecret] = useState('')
  const [repoFilter, setRepoFilter] = useState('')
  const [selectedEvents, setSelectedEvents] = useState<string[]>(['review.high_risk', 'review.critical_vulnerability'])
  const [saving, setSaving] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [busyID, setBusyID] = useState<number | null>(null)

  const formats = targets.data?.formats ?? ['webhook', 'slack', 'discord', 'teams']
  const events = targets.data?.events ?? Object.keys(EVENT_LABELS).filter((k) => k !== 'notification.test')
  const hasSealer = targets.data?.has_sealer ?? false

  function toggleEvent(ev: string) {
    setSelectedEvents((prev) => (prev.includes(ev) ? prev.filter((x) => x !== ev) : [...prev, ev]))
  }

  function openAdd() {
    setEditing(null)
    setName('')
    setFormat('webhook')
    setUrl('')
    setSecret('')
    setRepoFilter('')
    setSelectedEvents(['review.high_risk', 'review.critical_vulnerability'])
    setFormError(null)
    setAddOpen(true)
  }

  function openEdit(t: NotificationTarget) {
    setEditing(t)
    setName(t.name)
    setFormat(t.format)
    setUrl('')
    setSecret('')
    setRepoFilter(t.repo_filter)
    setSelectedEvents(t.events)
    setFormError(null)
    setAddOpen(true)
  }

  async function saveTarget(e: FormEvent) {
    e.preventDefault()
    setFormError(null)
    if (selectedEvents.length === 0) {
      setFormError('Select at least one event.')
      return
    }
    setSaving(true)
    try {
      const replacement = url.trim()
      const path = '/v1/admin/notifications/targets'
      await sendJSON(editing ? 'PUT' : 'POST', editing ? `${path}/${editing.id}` : path, {
        name: name.trim(),
        format,
        url: replacement && replacement !== editing?.url ? replacement : undefined,
        secret: secret.trim() || undefined,
        repo_filter: repoFilter.trim(),
        events: selectedEvents,
      })
      setAddOpen(false)
      targets.reload()
    } catch (err) {
      setFormError(err instanceof Error ? err.message : 'Could not save webhook target')
    } finally {
      setSaving(false)
    }
  }

  async function toggleEnabled(t: NotificationTarget) {
    setBusyID(t.id)
    setActionError(null)
    try {
      await sendJSON('PUT', `/v1/admin/notifications/targets/${t.id}`, { enabled: !t.enabled })
      targets.reload()
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Could not update webhook target')
    } finally {
      setBusyID(null)
    }
  }

  async function sendTest(t: NotificationTarget) {
    setBusyID(t.id)
    setActionError(null)
    try {
      await sendJSON('POST', `/v1/admin/notifications/targets/${t.id}/test`, {})
      deliveries.reload()
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Test delivery failed')
    } finally {
      setBusyID(null)
    }
  }

  async function removeTarget(t: NotificationTarget) {
    setBusyID(t.id)
    setActionError(null)
    try {
      await sendJSON('DELETE', `/v1/admin/notifications/targets/${t.id}`)
      targets.reload()
      deliveries.reload()
    } catch (err) {
      setActionError(err instanceof Error ? err.message : 'Could not delete webhook target')
    } finally {
      setBusyID(null)
    }
  }

  const targetColumns: Column<NotificationTarget>[] = [
    {
      id: 'name',
      header: 'Target',
      required: true,
      cell: (t) => (
        <div className="min-w-0">
          <div className="font-medium">{t.name}</div>
          <code className="text-muted-foreground block truncate text-xs" title={t.url}>{t.url}</code>
        </div>
      ),
    },
    { id: 'format', header: 'Format', cell: (t) => <Badge variant="secondary" className="font-normal">{t.format}</Badge> },
    {
      id: 'events',
      header: 'Events',
      className: 'hidden md:table-cell',
      cell: (t) => (
        <span className="flex flex-wrap gap-1">
          {t.events.map((ev) => (
            <Badge key={ev} variant="outline" className="font-normal">
              {EVENT_LABELS[ev] ?? ev}
            </Badge>
          ))}
        </span>
      ),
    },
    {
      id: 'repo',
      header: 'Filter',
      className: 'hidden lg:table-cell',
      cell: (t) => (t.repo_filter ? <code className="text-xs">{t.repo_filter}</code> : <span className="text-muted-foreground">All repos</span>),
    },
    {
      id: 'secret',
      header: 'Signing',
      className: 'hidden lg:table-cell',
      cell: (t) =>
        t.secret_set ? <span className="text-xs">HMAC · …{t.secret_hint}</span> : <span className="text-muted-foreground text-xs">Unsigned</span>,
    },
    {
      id: 'enabled',
      header: 'On',
      required: true,
      cell: (t) => (
        <Switch
          checked={t.enabled}
          disabled={busyID === t.id}
          onCheckedChange={() => void toggleEnabled(t)}
          aria-label={`${t.enabled ? 'Disable' : 'Enable'} ${t.name}`}
        />
      ),
    },
    {
      id: 'actions',
      header: '',
      align: 'right',
      cell: (t) => (
        <div className="flex items-center justify-end gap-1.5">
          <Button size="xs" variant="outline" disabled={busyID === t.id} onClick={() => void sendTest(t)}>
            <SendIcon className="mr-1 size-3" />
            Test
          </Button>
          <Button size="icon-sm" variant="ghost" disabled={busyID === t.id} aria-label={`Edit ${t.name}`} onClick={() => openEdit(t)}>
            <PencilIcon className="size-3.5" />
          </Button>
          <Button size="icon-sm" variant="ghost" disabled={busyID === t.id} aria-label={`Delete ${t.name}`} onClick={() => void removeTarget(t)}>
            <Trash2Icon className="size-3.5" />
          </Button>
        </div>
      ),
    },
  ]

  const deliveryColumns: Column<NotificationDelivery>[] = [
    { id: 'at', header: 'When', required: true, cell: (d) => <When at={d.delivered_at} /> },
    { id: 'target', header: 'Target', required: true, cell: (d) => d.target_name },
    { id: 'event', header: 'Event', cell: (d) => <Badge variant="secondary" className="font-normal">{EVENT_LABELS[d.event] ?? d.event}</Badge> },
    { id: 'repo', header: 'Repository', className: 'hidden md:table-cell', cell: (d) => d.repo || <span className="text-muted-foreground">–</span> },
    {
      id: 'status',
      header: 'Outcome',
      required: true,
      cell: (d) => (
        <Badge variant={d.ok ? 'default' : 'destructive'} className="font-normal">
          {d.ok ? `OK (${d.status_code})` : d.status_code ? `HTTP ${d.status_code}` : 'Failed'}
        </Badge>
      ),
    },
    { id: 'duration', header: 'Latency', align: 'right', className: 'hidden sm:table-cell', cell: (d) => `${d.duration_ms} ms` },
    { id: 'error', header: 'Detail', className: 'hidden lg:table-cell', cell: (d) => <span className="text-muted-foreground text-xs">{d.error || '–'}</span> },
  ]

  return (
    <>
      <PageHeader
        title="Notifications"
        description="Outbound webhooks for high-risk reviews, incomplete runs, critical vulnerabilities, and spend-cap alerts. Destinations must use HTTPS on public hosts."
        actions={
          <Button onClick={openAdd}>
            <PlusIcon className="mr-1.5 size-4" />
            Add webhook
          </Button>
        }
      />
      {actionError && (
        <Alert variant="destructive">
          <AlertDescription>{actionError}</AlertDescription>
        </Alert>
      )}
      <DataTable
        columns={targetColumns}
        rows={targets.data?.targets ?? []}
        rowKey={(t) => String(t.id)}
        loading={targets.loading}
        error={targets.error}
        onRetry={targets.reload}
        caption="Notification targets"
        columnsMenu={false}
        empty={
          <EmptyState title="No webhooks configured">
            Add an HTTPS webhook, Slack, Discord, or Microsoft Teams endpoint to receive alerts.
          </EmptyState>
        }
      />

      <Card>
        <CardHeader>
          <CardTitle>Recent deliveries</CardTitle>
          <CardDescription>The last 50 outbound delivery attempts and their HTTP outcomes.</CardDescription>
        </CardHeader>
        <CardContent className="px-0">
          <DataTable
            columns={deliveryColumns}
            rows={deliveries.data?.deliveries ?? []}
            rowKey={(d) => String(d.id)}
            loading={deliveries.loading}
            error={deliveries.error}
            onRetry={deliveries.reload}
            caption="Notification deliveries"
            bare
            columnsMenu={false}
            empty={<EmptyState title="No deliveries yet" />}
          />
        </CardContent>
      </Card>

      <Dialog open={addOpen} onOpenChange={setAddOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{editing ? 'Edit webhook target' : 'Add webhook target'}</DialogTitle>
            <DialogDescription>Configure an HTTPS destination and the events that trigger delivery.</DialogDescription>
          </DialogHeader>
          <form onSubmit={(e) => void saveTarget(e)} className="space-y-4">
            {formError && (
              <Alert variant="destructive">
                <AlertDescription>{formError}</AlertDescription>
              </Alert>
            )}
            <div className="space-y-1.5">
              <Label htmlFor="notify-name">Name</Label>
              <Input id="notify-name" required value={name} onChange={(e) => setName(e.target.value)} placeholder="security-alerts" />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="notify-format">Format</Label>
              <select
                id="notify-format"
                value={format}
                onChange={(e) => setFormat(e.target.value)}
                className="border-input bg-background h-9 w-full rounded-md border px-3 text-sm"
              >
                {formats.map((f) => (
                  <option key={f} value={f}>
                    {f}
                  </option>
                ))}
              </select>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="notify-url">Endpoint URL</Label>
              <Input id="notify-url" type="url" required={!editing} value={url} onChange={(e) => setUrl(e.target.value)} placeholder={editing ? 'Leave blank to keep the current endpoint' : 'https://hooks.slack.com/services/...'} />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="notify-repo">Repository filter (optional)</Label>
              <Input id="notify-repo" value={repoFilter} onChange={(e) => setRepoFilter(e.target.value)} placeholder="acme/* or acme/api" />
            </div>
            {hasSealer && (
              <div className="space-y-1.5">
                <Label htmlFor="notify-secret">HMAC signing secret (optional)</Label>
                <Input id="notify-secret" type="password" value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="new-password" placeholder="whsec_..." />
              </div>
            )}
            <div className="space-y-2">
              <Label>Events</Label>
              <div className="grid gap-2">
                {events.map((ev) => (
                  <label key={ev} className="flex items-center gap-2 text-sm">
                    <Checkbox checked={selectedEvents.includes(ev)} onCheckedChange={() => toggleEvent(ev)} />
                    <span>{EVENT_LABELS[ev] ?? ev}</span>
                  </label>
                ))}
              </div>
            </div>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setAddOpen(false)}>
                Cancel
              </Button>
              <Button type="submit" disabled={saving}>
                {saving ? 'Saving…' : editing ? 'Save webhook' : 'Create webhook'}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </>
  )
}
