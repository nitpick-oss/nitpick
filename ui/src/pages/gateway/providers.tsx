import { providerOriginChanged } from '@/lib/provider-origin'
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
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { useApi } from '@/hooks/use-api'
import { describe, sendJSON } from '@/lib/api'
import { emptyPrice, priceDraftOf, rate, readPrice, type PriceDraft } from '@/lib/gateway'
import type { GatewayOptions, GatewayProvider } from '@/lib/types'
import { Choice, Confirm, Failure, RowActions, useAction } from './parts'

export default function GatewayProviders() {
  const list = useApi<{ providers: GatewayProvider[] }>('/v1/gateway/admin/providers')
  const options = useApi<GatewayOptions>('/v1/gateway/admin/options')
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<GatewayProvider | null>(null)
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
          <FallbackPrices provider={p} />
          <RowActions>
            <Button variant="outline" size="sm" onClick={() => setEditing(p)} aria-label={`Edit ${p.name}`}>
              Edit
            </Button>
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
      {editing && (
        <EditDialog
          provider={editing}
          onClose={() => setEditing(null)}
          onDone={() => {
            setEditing(null)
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

function FallbackPrices({ provider }: { provider: GatewayProvider }) {
  const parts: string[] = []
  if (provider.default_price) {
    parts.push(`Default ${rate(provider.default_price.input)} in, ${rate(provider.default_price.output)} out`)
  }
  if (provider.ceiling_price) {
    parts.push(`Ceiling ${rate(provider.ceiling_price.input)} in, ${rate(provider.ceiling_price.output)} out`)
  }
  if (parts.length === 0 && !provider.allow_all_models) return null
  return (
    <div className="text-muted-foreground mt-0.5 text-xs">
      {parts.length > 0 ? parts.join(' · ') : 'No fallback price'}
    </div>
  )
}

function RateField({ id, label, value, onChange, hint }: { id: string; label: string; value: string; onChange: (v: string) => void; hint?: string }) {
  return (
    <div className="space-y-1.5">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} value={value} onChange={(e) => onChange(e.target.value)} inputMode="decimal" autoComplete="off" placeholder={hint} />
    </div>
  )
}

function PriceFields({
  idPrefix,
  title,
  hint,
  value,
  error,
  onChange,
}: {
  idPrefix: string
  title: string
  hint: string
  value: PriceDraft
  error: string
  onChange: (next: PriceDraft) => void
}) {
  const hasAny = Boolean(value.input || value.output || value.cacheRead || value.cacheWrite)
  return (
    <fieldset className="space-y-2.5 border-0 p-0">
      <legend className="text-sm font-medium">{title}</legend>
      <p className="text-muted-foreground text-xs">{hint}</p>
      <div className="grid grid-cols-2 gap-3">
        <RateField id={`${idPrefix}-in`} label="Input" value={value.input} onChange={(v) => onChange({ ...value, input: v })} />
        <RateField id={`${idPrefix}-out`} label="Output" value={value.output} onChange={(v) => onChange({ ...value, output: v })} />
        <RateField id={`${idPrefix}-cr`} label="Cache read" value={value.cacheRead} onChange={(v) => onChange({ ...value, cacheRead: v })} hint="optional" />
        <RateField id={`${idPrefix}-cw`} label="Cache write" value={value.cacheWrite} onChange={(v) => onChange({ ...value, cacheWrite: v })} hint="optional" />
      </div>
      {error && (
        <p className="text-destructive text-xs" role="alert">
          {error}
        </p>
      )}
      {hasAny && (
        <Button type="button" variant="link" size="sm" className="h-auto justify-start p-0" onClick={() => onChange(emptyPrice)}>
          Clear {title.toLowerCase()}
        </Button>
      )}
    </fieldset>
  )
}

function AddDialog({ options, onClose, onDone }: { options: GatewayOptions; onClose: () => void; onDone: () => void }) {
  const [kind, setKind] = useState('')
  const [name, setName] = useState('')
  const [baseURL, setBaseURL] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [priv, setPriv] = useState(false)
  const [allowAll, setAllowAll] = useState(false)
  const [defaultPrice, setDefaultPrice] = useState<PriceDraft>(emptyPrice)
  const [ceilingPrice, setCeilingPrice] = useState<PriceDraft>(emptyPrice)
  const { busy, error, run } = useAction(onDone)
  const info = options.kinds.find((k) => k.kind === kind)
  const defaultRead = allowAll ? readPrice(defaultPrice) : null
  const ceilingRead = allowAll ? readPrice(ceilingPrice) : null
  const defaultError = typeof defaultRead === 'string' ? defaultRead : ''
  const ceilingError = typeof ceilingRead === 'string' ? ceilingRead : ''
  const ready = kind !== '' && name.trim() !== '' && baseURL.trim() !== '' && (priv || apiKey.trim() !== '') && defaultError === '' && ceilingError === ''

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
    const defCard = typeof defaultRead === 'string' ? null : defaultRead
    const ceilCard = typeof ceilingRead === 'string' ? null : ceilingRead
    void run(() =>
      sendJSON('POST', '/v1/gateway/admin/providers', {
        name: name.trim(),
        kind,
        base_url: baseURL.trim(),
        api_key: apiKey.trim(),
        allow_private: priv,
        allow_all_models: allowAll,
        ...(defCard ? { default_price: defCard } : {}),
        ...(ceilCard ? { ceiling_price: ceilCard } : {}),
      }),
    )
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto">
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
                Callers may name any model as <code>{name.trim() || 'name'}/model</code> or <code>{name.trim() || 'name'}:model</code>. A model with no catalog price uses the provider&apos;s listing where it states one (OpenRouter), else the default or ceiling price.
              </p>
            </div>
            <Switch id="gw-all" checked={allowAll} onCheckedChange={setAllowAll} />
          </div>
          {allowAll && (
            <div className="space-y-4 border-t pt-4">
              <PriceFields
                idPrefix="gw-add-def"
                title="Default price"
                hint="Dollars per million tokens for uncataloged pass-through models. Optional; a provider's reported cost still wins at settlement."
                value={defaultPrice}
                error={defaultError}
                onChange={setDefaultPrice}
              />
              <PriceFields
                idPrefix="gw-add-ceil"
                title="Ceiling price"
                hint="Conservative fallback rate used when neither the catalog nor a default price applies. Optional."
                value={ceilingPrice}
                error={ceilingError}
                onChange={setCeilingPrice}
              />
            </div>
          )}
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

function EditDialog({ provider, onClose, onDone }: { provider: GatewayProvider; onClose: () => void; onDone: () => void }) {
  const [baseURL, setBaseURL] = useState(provider.base_url)
  const [key, setKey] = useState('')
  const needsKey = provider.key_set && providerOriginChanged(provider.base_url, baseURL.trim())
  const [priv, setPriv] = useState(provider.allow_private)
  const [allowAll, setAllowAll] = useState(provider.allow_all_models)
  const [defaultPrice, setDefaultPrice] = useState<PriceDraft>(priceDraftOf(provider.default_price))
  const [ceilingPrice, setCeilingPrice] = useState<PriceDraft>(priceDraftOf(provider.ceiling_price))
  const { busy, error, run } = useAction(onDone)
  const defaultRead = readPrice(defaultPrice)
  const ceilingRead = readPrice(ceilingPrice)
  const defaultError = typeof defaultRead === 'string' ? defaultRead : ''
  const ceilingError = typeof ceilingRead === 'string' ? ceilingRead : ''
  const ready = baseURL.trim() !== '' && (!needsKey || key.trim() !== '') && defaultError === '' && ceilingError === ''

  const dirty =
    baseURL !== provider.base_url ||
    priv !== provider.allow_private ||
    allowAll !== provider.allow_all_models ||
    JSON.stringify(defaultPrice) !== JSON.stringify(priceDraftOf(provider.default_price)) ||
    JSON.stringify(ceilingPrice) !== JSON.stringify(priceDraftOf(provider.ceiling_price))

  function submit(e: FormEvent) {
    e.preventDefault()
    if (!ready || busy) return
    const defCard = typeof defaultRead === 'string' ? null : defaultRead
    const ceilCard = typeof ceilingRead === 'string' ? null : ceilingRead
    void run(() =>
      sendJSON('PUT', `/v1/gateway/admin/providers/${provider.id}`, {
        base_url: baseURL.trim(),
        ...(needsKey ? { api_key: key.trim() } : {}),
        allow_private: priv,
        allow_all_models: allowAll,
        ...(defCard ? { default_price: defCard } : { clear_default_price: provider.default_price !== null }),
        ...(ceilCard ? { ceiling_price: ceilCard } : { clear_ceiling_price: provider.ceiling_price !== null }),
      }),
    )
  }

  return (
    <Sheet
      open
      onOpenChange={(open, details) => {
        if (open || busy) return
        if (dirty && details.reason === 'outside-press') return details.cancel()
        onClose()
      }}
    >
      <SheetContent className="data-[side=right]:w-full data-[side=right]:sm:max-w-lg gap-0 p-0">
        <form onSubmit={submit} className="flex min-h-0 flex-1 flex-col">
          <SheetHeader className="gap-1 border-b p-5 pr-14">
            <SheetTitle className="text-lg">Edit {provider.name}</SheetTitle>
            <SheetDescription>Change its address, pass-through access, or the fallback prices used for uncataloged models.</SheetDescription>
          </SheetHeader>
          <div className="min-h-0 flex-1 space-y-6 overflow-y-auto p-5">
            <div className="space-y-1.5">
              <Label htmlFor="gw-edit-url">Address</Label>
              <Input id="gw-edit-url" value={baseURL} onChange={(e) => {
                if (providerOriginChanged(baseURL.trim(), e.target.value.trim())) setKey('')
                setBaseURL(e.target.value)
              }} placeholder="https://api.example.com/v1" autoComplete="off" spellCheck={false} />
            </div>
            {needsKey && (
              <div className="space-y-1.5">
                <Label htmlFor="gw-edit-key">API key</Label>
                <Input id="gw-edit-key" type="password" required autoComplete="new-password" value={key} onChange={(e) => setKey(e.target.value)} aria-describedby="gw-edit-key-help" />
                <p id="gw-edit-key-help" className="text-muted-foreground text-xs">Enter a new key for this address. The saved key cannot be sent to a different origin.</p>
              </div>
            )}
            <div className="flex items-center justify-between gap-3">
              <div>
                <Label htmlFor="gw-edit-private">On a private network</Label>
                <p className="text-muted-foreground text-xs">Allows http and a private address, and no key. For a model server of your own.</p>
              </div>
              <Switch id="gw-edit-private" checked={priv} onCheckedChange={setPriv} />
            </div>
            <div className="flex items-center justify-between gap-3">
              <div>
                <Label htmlFor="gw-edit-all">Allow all models</Label>
                <p className="text-muted-foreground text-xs">
                  Callers may name any model as <code>{provider.name}/model</code> or <code>{provider.name}:model</code>. Uncataloged models use the default price, then the ceiling price.
                </p>
              </div>
              <Switch id="gw-edit-all" checked={allowAll} onCheckedChange={setAllowAll} />
            </div>
            <div className="space-y-5 border-t pt-4">
              <PriceFields
                idPrefix="gw-edit-def"
                title="Default price"
                hint="Dollars per million tokens for uncataloged pass-through models. Leave blank to clear; a provider's reported cost still wins at settlement."
                value={defaultPrice}
                error={defaultError}
                onChange={setDefaultPrice}
              />
              <PriceFields
                idPrefix="gw-edit-ceil"
                title="Ceiling price"
                hint="Conservative fallback rate used when neither the catalog nor a default price applies. Leave blank to clear."
                value={ceilingPrice}
                error={ceilingError}
                onChange={setCeilingPrice}
              />
            </div>
            <Failure message={error} />
          </div>
          <SheetFooter className="bg-muted/40 flex-row justify-end gap-2 border-t p-4">
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={!ready || busy}>
              {busy ? 'Saving' : 'Save'}
            </Button>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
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
