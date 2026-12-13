import { PlusIcon, Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { useApi } from '@/hooks/use-api'
import { describe, sendJSON } from '@/lib/api'
import type { GatewayOptions, GatewayProvider } from '@/lib/types'
import { Choice, Confirm, Failure, RowActions, useAction } from './parts'

export default function GatewayProviders() {
  const list = useApi<{ providers: GatewayProvider[] }>('/v1/gateway/admin/providers')
  const options = useApi<GatewayOptions>('/v1/gateway/admin/options')
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<GatewayProvider | null>(null)
  const [rekeying, setRekeying] = useState<GatewayProvider | null>(null)
  const [failed, setFailed] = useState<string>()

  async function toggle(p: GatewayProvider) {
    setFailed(undefined)
    try {
      await sendJSON('PUT', `/v1/gateway/admin/providers/${p.id}`, { enabled: !p.enabled })
      list.reload()
    } catch (err) {
      setFailed(describe(err))
    }
  }

  const columns: Column<GatewayProvider>[] = [
    {
      id: 'name',
      header: 'Provider',
      required: true,
      cell: (p) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{p.name}</span>
          <div className="text-muted-foreground text-xs">
            {p.kind}
            {p.allow_all_models && <Badge variant="outline" className="ml-1.5">All models</Badge>}
          </div>
          <RowActions>
            <Button variant="outline" size="sm" onClick={() => setRekeying(p)} aria-label={`Replace the key of ${p.name}`}>
              Replace key
            </Button>
            <Button variant="ghost" size="icon-sm" aria-label={`Remove the provider ${p.name}`} onClick={() => setRemoving(p)}>
              <Trash2Icon />
            </Button>
          </RowActions>
        </div>
      ),
    },
    { id: 'url', header: 'Address', className: 'hidden md:table-cell', cell: (p) => <code className="text-xs break-all">{p.base_url}</code> },
    {
      id: 'key',
      header: 'Key',
      cell: (p) =>
        !p.key_set ? (
          <span className="text-muted-foreground text-xs">None{p.allow_private ? ' (private)' : ''}</span>
        ) : (
          <div className="text-xs">
            {p.key_hint ? <>Ends in <code>{p.key_hint}</code></> : 'Set'}
            {p.needs_rotation && <Badge variant="outline" className="ml-1.5">Older master key</Badge>}
          </div>
        ),
    },
    { id: 'models', header: 'Models', className: 'hidden sm:table-cell', align: 'right', cell: (p) => p.models },
    { id: 'added', header: 'Added', className: 'hidden lg:table-cell', cell: (p) => <When at={p.created_at} /> },
    {
      id: 'enabled',
      header: 'On',
      required: true,
      cell: (p) => <Switch checked={p.enabled} onCheckedChange={() => toggle(p)} aria-label={`${p.enabled ? 'Turn off' : 'Turn on'} the provider ${p.name}`} />,
    },
  ]

  return (
    <>
      <PageHeader
        title="Providers"
        description="The model services your people's requests go to. Each key is entered once, sealed in the database, and never shown again."
        actions={
          <Button onClick={() => setAdding(true)} disabled={!options.data}>
            <PlusIcon /> Add a provider
          </Button>
        }
      />
      <Failure message={failed} />
      <DataTable
        columns={columns}
        rows={list.data?.providers ?? []}
        rowKey={(p) => String(p.id)}
        loading={list.loading}
        error={list.error}
        onRetry={list.reload}
        caption="Providers"
        columnsMenu={false}
        empty={<EmptyState title="No providers yet">Add one, then say which of its models may be called on the Models page.</EmptyState>}
      />
      {adding && options.data && (
        <AddDialog
          options={options.data}
          onClose={() => setAdding(false)}
          onDone={() => {
            setAdding(false)
            list.reload()
          }}
        />
      )}
      {rekeying && (
        <KeyDialog
          provider={rekeying}
          onClose={() => setRekeying(null)}
          onDone={() => {
            setRekeying(null)
            list.reload()
          }}
        />
      )}
      {removing && (
        <Confirm
          title="Remove this provider?"
          action="Remove"
          danger
          onClose={() => setRemoving(null)}
          onDone={() => {
            setRemoving(null)
            list.reload()
          }}
          change={() => sendJSON('DELETE', `/v1/gateway/admin/providers/${removing.id}`)}
        >
          <strong>{removing.name}</strong> and its {removing.models} model{removing.models === 1 ? '' : 's'} are removed. Requests for them are refused from the next one.
        </Confirm>
      )}
    </>
  )
}

function AddDialog({ options, onClose, onDone }: { options: GatewayOptions; onClose: () => void; onDone: () => void }) {
  const [kind, setKind] = useState('')
  const [name, setName] = useState('')
  const [baseURL, setBaseURL] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [priv, setPriv] = useState(false)
  const [allowAll, setAllowAll] = useState(false)
  const { busy, error, run } = useAction(onDone)
  const info = options.kinds.find((k) => k.kind === kind)
  const ready = kind !== '' && name.trim() !== '' && baseURL.trim() !== '' && (priv || apiKey.trim() !== '')

  function pick(k: string) {
    setKind(k)
    const next = options.kinds.find((x) => x.kind === k)
    // The suggestion fills an empty field and never replaces what was typed.
    if (next && baseURL.trim() === '') setBaseURL(next.suggested_base_url)
    if (next?.local) setPriv(true)
    if (name.trim() === '') setName(k)
  }

  function submit(e: FormEvent) {
    e.preventDefault()
    if (!ready || busy) return
    void run(() => sendJSON('POST', '/v1/gateway/admin/providers', { name: name.trim(), kind, base_url: baseURL.trim(), api_key: apiKey.trim(), allow_private: priv, allow_all_models: allowAll }))
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Add a provider</DialogTitle>
            <DialogDescription>
              {info && !info.catalog && kind !== '' ? 'This kind has no catalog prices, so each of its models needs a price you set.' : 'The server reaches it through an OpenAI-compatible address.'}
            </DialogDescription>
          </DialogHeader>
          <Choice label="Kind" value={kind} items={options.kinds.map((k) => ({ value: k.kind, label: k.kind }))} onChange={pick} />
          <div className="space-y-1.5">
            <Label htmlFor="gw-name">Name</Label>
            <Input id="gw-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="openai" autoComplete="off" spellCheck={false} maxLength={63} />
            <p className="text-muted-foreground text-xs">Lower case letters, digits and dashes. Models are named from it.</p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="gw-url">Address</Label>
            <Input id="gw-url" value={baseURL} onChange={(e) => setBaseURL(e.target.value)} placeholder="https://api.example.com/v1" autoComplete="off" spellCheck={false} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="gw-key">API key</Label>
            {/* A password field and not autofilled: this is a provider's key and not anyone's sign-in. */}
            <Input id="gw-key" type="password" value={apiKey} onChange={(e) => setApiKey(e.target.value)} autoComplete="new-password" spellCheck={false} />
            <p className="text-muted-foreground text-xs">Sealed when you save it. It cannot be shown again, only replaced.</p>
          </div>
          <div className="flex items-center justify-between gap-3">
            <div>
              <Label htmlFor="gw-private">On a private network</Label>
              <p className="text-muted-foreground text-xs">Allows http and a private address, and no key. For a model server of your own.</p>
            </div>
            <Switch id="gw-private" checked={priv} onCheckedChange={setPriv} />
          </div>
          <div className="flex items-center justify-between gap-3">
            <div>
              <Label htmlFor="gw-all">Allow all models</Label>
              <p className="text-muted-foreground text-xs">
                Callers may name any model as <code>{name.trim() || 'name'}/model</code>. A model with no catalog price is priced from the provider's own listing where it states one (OpenRouter), else it needs a default or ceiling price, set through the API.
              </p>
            </div>
            <Switch id="gw-all" checked={allowAll} onCheckedChange={setAllowAll} />
          </div>
          <Failure message={error} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={!ready || busy}>
              {busy ? 'Adding' : 'Add the provider'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function KeyDialog({ provider, onClose, onDone }: { provider: GatewayProvider; onClose: () => void; onDone: () => void }) {
  const [apiKey, setApiKey] = useState('')
  const { busy, error, run } = useAction(onDone)

  function submit(e: FormEvent) {
    e.preventDefault()
    if (apiKey.trim() === '' || busy) return
    void run(() => sendJSON('PUT', `/v1/gateway/admin/providers/${provider.id}`, { api_key: apiKey.trim() }))
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Replace the key of {provider.name}</DialogTitle>
            <DialogDescription>The old key stops being used from the next request. The new one is sealed and cannot be shown again.</DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <Label htmlFor="gw-newkey">New API key</Label>
            <Input id="gw-newkey" type="password" value={apiKey} onChange={(e) => setApiKey(e.target.value)} autoComplete="new-password" spellCheck={false} />
          </div>
          <Failure message={error} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={apiKey.trim() === '' || busy}>
              {busy ? 'Replacing' : 'Replace the key'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
