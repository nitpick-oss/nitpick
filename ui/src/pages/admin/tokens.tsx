import { CheckIcon, CopyIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination } from '@/components/data-table/pagination'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useApi } from '@/hooks/use-api'
import { useLocalPages } from '@/hooks/use-local-pages'
import { describe, sendJSON } from '@/lib/api'
import { canMake, componentsOf, envLine, rolesFor, standing, toTokenRequest, type TokenDraft } from '@/lib/tokens'
import type { AdminOptions, MachineToken } from '@/lib/types'

type Made = { token: MachineToken; secret: string }

export default function AdminTokens() {
  const list = useApi<{ tokens: MachineToken[] }>('/v1/admin/tokens')
  const options = useApi<AdminOptions>('/v1/admin/options')
  const local = useLocalPages(list.data?.tokens ?? [])
  const [making, setMaking] = useState(false)
  const [shown, setShown] = useState<Made | null>(null)
  const [revoking, setRevoking] = useState<MachineToken | null>(null)
  const components = options.data ? componentsOf(options.data) : []

  const columns: Column<MachineToken>[] = [
    {
      id: 'name',
      header: 'Name',
      required: true,
      cell: (t) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{t.name}</span>
          <div className="text-muted-foreground text-xs">
            {t.component}, ends in <code>{t.hint}</code>
          </div>
        </div>
      ),
    },
    { id: 'role', header: 'Role', required: true, cell: (t) => <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{t.role}</code> },
    {
      id: 'expires',
      header: 'Expires',
      cell: (t) =>
        t.expires_at === null ? (
          <span className="text-muted-foreground text-xs">Never</span>
        ) : standing(t) === 'expired' ? (
          <Badge variant="destructive">Expired</Badge>
        ) : (
          <When at={t.expires_at} />
        ),
    },
    {
      id: 'used',
      header: 'Last used',
      className: 'hidden sm:table-cell',
      cell: (t) => (t.last_used_at === null ? <span className="text-muted-foreground text-xs">Not yet</span> : <When at={t.last_used_at} />),
    },
    {
      id: 'made',
      header: 'Made by',
      className: 'hidden md:table-cell',
      cell: (t) => (
        <div className="text-xs">
          <div className="break-all">{t.created_by || 'the server'}</div>
          {t.owner && t.owner !== `token:${t.name}` && <div className="text-muted-foreground break-all">spends as {t.owner}</div>}
          <When at={t.created_at} />
        </div>
      ),
    },
    {
      id: 'revoke',
      header: '',
      required: true,
      align: 'right',
      cell: (t) => (
        <Button variant="ghost" size="icon-sm" aria-label={`Revoke the ${t.component} token ${t.name}`} onClick={() => setRevoking(t)}>
          <Trash2Icon />
        </Button>
      ),
    },
  ]

  return (
    <>
      <PageHeader
        title="Tokens"
        description="Credentials for machines that post to or read from this server, such as CI. A secret is shown once, when the token is made. Revoking one stops it on the next request."
        actions={
          <Button onClick={() => setMaking(true)} disabled={components.length === 0}>
            <PlusIcon /> Make a token
          </Button>
        }
      />
      <DataTable
        columns={columns}
        rows={local.rows}
        rowKey={(t) => String(t.id)}
        loading={list.loading}
        error={list.error}
        onRetry={list.reload}
        caption="Machine tokens"
        columnsMenu={false}
        pager={list.data && ((position) => <Pagination {...local.controls} position={position} />)}
        empty={
          <EmptyState title="No tokens yet">
            {options.data && components.length === 0
              ? 'No component on this server takes provisioned tokens.'
              : 'Tokens given to the server when it started are not listed here.'}
          </EmptyState>
        }
      />
      {making && options.data && (
        <MakeDialog
          options={options.data}
          onClose={() => setMaking(false)}
          onDone={(made) => {
            setMaking(false)
            setShown(made)
            list.reload()
          }}
        />
      )}
      {shown && <SecretDialog made={shown} onClose={() => setShown(null)} />}
      {revoking && (
        <RevokeDialog
          token={revoking}
          onClose={() => setRevoking(null)}
          onDone={() => {
            setRevoking(null)
            list.reload()
          }}
        />
      )}
    </>
  )
}

function Choice({ label, value, items, onChange }: { label: string; value: string; items: string[]; onChange: (v: string) => void }) {
  return (
    <div className="grid gap-1.5">
      <Label>{label}</Label>
      <Select items={items.map((i) => ({ value: i, label: i }))} value={value} onValueChange={(v) => onChange(v ?? '')}>
        <SelectTrigger className="w-full" aria-label={label}>
          <SelectValue placeholder={`Choose a ${label.toLowerCase()}`} />
        </SelectTrigger>
        <SelectContent>
          {items.map((i) => (
            <SelectItem key={i} value={i}>
              {i}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

function MakeDialog({ options, onClose, onDone }: { options: AdminOptions; onClose: () => void; onDone: (made: Made) => void }) {
  const components = componentsOf(options)
  const first = components.length === 1 ? components[0] : ''
  const [draft, setDraft] = useState<TokenDraft>({ component: first, name: '', role: rolesFor(options, first).length === 1 ? rolesFor(options, first)[0] : '', days: '' })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const roles = rolesFor(options, draft.component)

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (!canMake(draft) || busy) return
    setBusy(true)
    setError(undefined)
    try {
      onDone(await sendJSON<Made>('POST', '/v1/admin/tokens', toTokenRequest(draft)))
    } catch (err) {
      setError(describe(err))
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Make a token</DialogTitle>
            <DialogDescription>The server makes the secret. It is shown once and kept only as a hash.</DialogDescription>
          </DialogHeader>
          <div className="grid grid-cols-2 gap-3">
            <Choice label="Component" value={draft.component} items={components} onChange={(component) => setDraft({ ...draft, component, role: '' })} />
            <Choice label="Role" value={draft.role} items={roles} onChange={(role) => setDraft({ ...draft, role })} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="token-name">Name</Label>
            <Input id="token-name" value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} placeholder="github-actions" autoComplete="off" spellCheck={false} maxLength={100} />
            <p className="text-muted-foreground text-xs">What the token is for. It appears in the audit log, and a name is used once for each component.</p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="token-days">Expires after, in days</Label>
            <Input id="token-days" value={draft.days} onChange={(e) => setDraft({ ...draft, days: e.target.value })} placeholder="Never" inputMode="numeric" autoComplete="off" />
          </div>
          {error && (
            <Alert variant="destructive" role="alert">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={!canMake(draft) || busy}>
              {busy ? 'Making' : 'Make the token'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/** Shows the secret, which the server does not keep and cannot show again. */
function SecretDialog({ made, onClose }: { made: Made; onClose: () => void }) {
  const [copied, setCopied] = useState(false)
  const line = envLine(made.token.component, made.secret)

  async function copy() {
    try {
      await navigator.clipboard.writeText(made.secret)
      setCopied(true)
    } catch {
      // A browser that refuses the clipboard leaves the secret on the page to select.
      setCopied(false)
    }
  }

  return (
    // Closed only by its button: a click beside the dialog must not lose the one sight of the secret.
    <Dialog open onOpenChange={() => undefined}>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>Copy the secret now</DialogTitle>
          <DialogDescription>
            This is the only time it is shown. If it is lost, revoke the token and make another.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3">
          <div className="bg-muted rounded-md p-3">
            <code className="block text-sm break-all select-all" data-testid="secret">
              {made.secret}
            </code>
          </div>
          <p className="text-muted-foreground text-xs">
            For <strong>{made.token.name}</strong> on {made.token.component} as <code>{made.token.role}</code>.{line && ' As a variable:'}
          </p>
          {line && <code className="bg-muted block rounded-md p-2 text-xs break-all select-all">{line}</code>}
          {made.token.component === 'insights' && (
            <p className="text-muted-foreground text-xs">
              MCP endpoint: <code className="bg-muted rounded px-1 py-0.5">{`${window.location.origin}/mcp`}</code>
            </p>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={copy}>
            {copied ? <CheckIcon /> : <CopyIcon />} {copied ? 'Copied' : 'Copy the secret'}
          </Button>
          <Button onClick={onClose}>I have saved it</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function RevokeDialog({ token, onClose, onDone }: { token: MachineToken; onClose: () => void; onDone: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  async function revoke() {
    setBusy(true)
    setError(undefined)
    try {
      await sendJSON('DELETE', `/v1/admin/tokens/${token.id}`)
      onDone()
    } catch (err) {
      setError(describe(err))
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Revoke this token?</DialogTitle>
          <DialogDescription>
            The {token.component} token <strong>{token.name}</strong> (ends in <code>{token.hint}</code>) stops working on its next request. Whatever uses it will be refused until it is given another.
          </DialogDescription>
        </DialogHeader>
        {error && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={revoke} disabled={busy}>
            {busy ? 'Revoking' : 'Revoke'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
