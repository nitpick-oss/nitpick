import { CheckIcon } from 'lucide-react'
import { useState } from 'react'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { useApi } from '@/hooks/use-api'
import { describe } from '@/lib/api'
import { listedPriceLabel, PICK_LIMIT, pickModels } from '@/lib/gateway'
import type { ListedModel, ModelListing } from '@/lib/types'

/**
 * Picks one of the models a provider offers, or takes a name typed by hand. The list is a suggestion: a name
 * that is not on it is still accepted, because a provider may offer a model its list does not show, and the
 * server checks the name as it would one typed anywhere else.
 */
export function ModelPicker({ providerId, value, onType, onPick }: { providerId: string; value: string; onType: (id: string) => void; onPick: (m: ListedModel) => void }) {
  const [search, setSearch] = useState('')
  const list = useApi<ModelListing>(providerId ? `/v1/gateway/admin/providers/${providerId}/models` : null)
  const listing = providerId ? list.data : undefined
  const found = listing ? pickModels(listing.models, search) : undefined

  return (
    <div className="space-y-1.5">
      <Label htmlFor="gw-upstream">The provider&apos;s name for it</Label>
      <Input
        id="gw-upstream"
        value={value}
        onChange={(e) => {
          onType(e.target.value)
          setSearch(e.target.value)
        }}
        placeholder={listing && listing.models.length > 0 ? 'Search the list, or type a name' : 'gpt-4o'}
        autoComplete="off"
        spellCheck={false}
      />
      {providerId && list.loading && !listing && <p className="text-muted-foreground text-xs">Asking the provider for its models.</p>}
      {providerId && list.error !== undefined && !listing && <p className="text-muted-foreground text-xs">The list could not be loaded ({describe(list.error)}). Type the provider&apos;s name for the model.</p>}
      {listing && (
        <p className="text-muted-foreground text-xs" role="status">
          {listing.source === 'live' ? `The provider lists ${listing.models.length} models.` : listing.note ? `${listing.note[0].toUpperCase()}${listing.note.slice(1)}.` : 'This is the bundled list.'}
        </p>
      )}
      {found && found.shown.length > 0 && (
        <ul className="max-h-48 overflow-y-auto rounded-md border" aria-label="Models the provider offers">
          {found.shown.map((m) => (
            <li key={m.id}>
              <button
                type="button"
                className="hover:bg-accent focus-visible:bg-accent flex w-full items-center justify-between gap-3 px-2.5 py-1.5 text-left text-sm disabled:cursor-default disabled:opacity-60"
                onClick={() => {
                  onPick(m)
                  setSearch('')
                }}
                disabled={m.added}
                aria-pressed={m.id === value}
              >
                <span className="min-w-0">
                  <span className="block truncate font-medium">{m.id}</span>
                  <span className="text-muted-foreground block truncate text-xs">{[m.name, m.context_length ? `${m.context_length.toLocaleString()} tokens of context` : ''].filter(Boolean).join(', ')}</span>
                </span>
                <span className="flex shrink-0 items-center gap-1.5 text-xs">
                  {m.id === value && <CheckIcon className="size-3.5" aria-label="Chosen" />}
                  {m.added ? <Badge variant="secondary">Added</Badge> : m.price ? <span className="text-muted-foreground">{listedPriceLabel(m)}</span> : <Badge variant="outline">No price</Badge>}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {found && found.matched > PICK_LIMIT && <p className="text-muted-foreground text-xs">{found.matched - PICK_LIMIT} more match. Type more of the name to narrow the list.</p>}
      {found && found.matched === 0 && listing && listing.models.length > 0 && search.trim() !== '' && (
        <p className="text-muted-foreground text-xs">Nothing on the list matches. The name you typed will be used as it is.</p>
      )}
    </div>
  )
}
