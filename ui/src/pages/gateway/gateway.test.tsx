import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { GatewayBudget, GatewayModel, GatewayOptions, GatewayProvider, GatewayRaise, GatewayRequest, GatewayUsage, ListedModel, ModelListing } from '@/lib/types'
import Budgets from './budgets'
import Models from './models'
import Providers from './providers'
import Requests from './requests'
import Usage from './usage'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok-7', name: 'root', provider: 'password', roles: ['admin'], components: ['access', 'gateway'] } }))
afterEach(() => vi.unstubAllGlobals())

const options: GatewayOptions = {
  kinds: [
    { kind: 'openai', suggested_base_url: 'https://api.openai.com/v1', catalog: true, local: false },
    { kind: 'ollama', suggested_base_url: 'http://localhost:11434/v1', catalog: false, local: true },
  ],
  catalog_version: 'v6.16.1',
  current_key: 'abc',
}
const provider = (over: Partial<GatewayProvider> = {}): GatewayProvider => ({
  id: 1, name: 'openai', kind: 'openai', base_url: 'https://api.openai.com/v1', enabled: true, allow_private: false, allow_all_models: false, default_price: null, ceiling_price: null, key_set: true, key_hint: '7f3a', sealed_under: 'abc',
  needs_rotation: false, models: 2, created_by: 'password:root', created_at: '2026-11-30T12:00:00Z', updated_at: '2026-11-30T12:00:00Z', ...over,
})
const card = { input: 2.5, output: 10, cache_read: 1.25, cache_write: 0 }
const model = (over: Partial<GatewayModel> = {}): GatewayModel => ({
  id: 1, provider_id: 1, provider: 'openai', kind: 'openai', alias: 'openai:gpt-4o', upstream_model: 'gpt-4o', enabled: true, provider_enabled: true, price: null, catalog: card,
  effective: { source: 'catalog', card }, max_output_tokens: null, callable: true, created_by: 'x', created_at: '2026-11-30T12:00:00Z', updated_at: '2026-11-30T12:00:00Z', ...over,
})
const budget = (over: Partial<GatewayBudget> = {}): GatewayBudget => ({
  id: 1, scope: 'person', subject: 'oidc:ana', window: 'day', limit_usd: 10, raised_usd: 0, spent_usd: 4, held_usd: 1, resets_at: '2026-12-10T00:00:00Z', created_by: 'x', updated_at: '2026-11-30T12:00:00Z', ...over,
})
const raise = (over: Partial<GatewayRaise> = {}): GatewayRaise => ({
  id: 1, scope: 'person', subject: 'oidc:ana', window: 'day', add_usd: 5, expires_at: '2099-01-01T00:00:00Z', active: true, reason: 'launch', granted_by: 'x', request_id: null, revoked_at: null, created_at: '2026-11-30T12:00:00Z', ...over,
})
const request = (over: Partial<GatewayRequest> = {}): GatewayRequest => ({
  id: 1, subject: 'oidc:carol', window: 'day', wanted_usd: 15, note: 'big migration', status: 'pending', decided_by: '', decision_note: '', raise_id: null, created_at: '2026-11-30T12:00:00Z', decided_at: null, ...over,
})

describe('the providers page', () => {
  it('lists each provider with the end of its key and never the key, and says when a key is under an older master key', async () => {
    stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider(), provider({ id: 2, name: 'local', kind: 'ollama', key_set: false, key_hint: '', allow_private: true, needs_rotation: false, enabled: false }), provider({ id: 3, name: 'old', needs_rotation: true, key_hint: '' })] }),
      'GET /v1/gateway/admin/options': () => json(options),
    })
    render(<Providers />)
    const table = await screen.findByRole('table', { name: 'Providers' })
    expect(within(table).getByText('7f3a')).toBeInTheDocument()
    expect(within(table).getByText('None (private)')).toBeInTheDocument()
    expect(within(table).getByText('Older master key')).toBeInTheDocument()
    expect(within(table).getAllByRole('switch')).toHaveLength(3)
  })

  it('says so when there are no providers', async () => {
    stubFetch({ 'GET /v1/gateway/admin/providers': () => json({ providers: [] }), 'GET /v1/gateway/admin/options': () => json(options) })
    render(<Providers />)
    expect(await screen.findByText('No providers yet')).toBeInTheDocument()
  })

  it('adds a provider with its key in a password field, fills the suggested address, and sends the key once', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'POST /v1/gateway/admin/providers': () => json(provider(), 201),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await screen.findByText('No providers yet')
    await user.click(screen.getByRole('button', { name: /Add a provider/ }))
    await user.click(screen.getByRole('combobox', { name: 'Kind' }))
    await user.click(await screen.findByRole('option', { name: 'openai' }))
    expect(screen.getByLabelText('Address')).toHaveValue('https://api.openai.com/v1')
    expect(screen.getByLabelText('Name')).toHaveValue('openai')
    const key = screen.getByLabelText('API key')
    expect(key).toHaveAttribute('type', 'password')
    expect(screen.getByRole('button', { name: 'Add the provider' })).toBeDisabled()
    await user.type(key, 'fake-key-for-the-test')
    await user.click(screen.getByRole('button', { name: 'Add the provider' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/providers')).toHaveLength(1))
    const sent = net.of('POST', '/v1/gateway/admin/providers')[0]
    expect(sent.body).toEqual({ name: 'openai', kind: 'openai', base_url: 'https://api.openai.com/v1', api_key: 'fake-key-for-the-test', allow_private: false, allow_all_models: false })
    expect(sent.headers['X-CSRF-Token']).toBe('tok-7')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(document.body.textContent).not.toContain('fake-key-for-the-test')
  })

  it('does not replace an address the person typed with the suggestion, and a local kind needs no key', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'POST /v1/gateway/admin/providers': () => json(provider(), 201),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await screen.findByText('No providers yet')
    await user.click(screen.getByRole('button', { name: /Add a provider/ }))
    await user.type(screen.getByLabelText('Address'), 'http://10.0.0.5:8000/v1')
    await user.click(screen.getByRole('combobox', { name: 'Kind' }))
    await user.click(await screen.findByRole('option', { name: 'ollama' }))
    expect(screen.getByLabelText('Address')).toHaveValue('http://10.0.0.5:8000/v1')
    expect(screen.getByRole('switch', { name: 'On a private network' })).toBeChecked()
    await user.click(screen.getByRole('button', { name: 'Add the provider' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/providers')).toHaveLength(1))
    expect(net.of('POST', '/v1/gateway/admin/providers')[0].body).toMatchObject({ kind: 'ollama', api_key: '', allow_private: true })
  })

  it("shows the server's sentence when it refuses, keeps the form open, and sends nothing twice", async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'POST /v1/gateway/admin/providers': () => json({ error: 'the base URL must be an https address such as https://api.example.com/v1' }, 400),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await screen.findByText('No providers yet')
    await user.click(screen.getByRole('button', { name: /Add a provider/ }))
    await user.click(screen.getByRole('combobox', { name: 'Kind' }))
    await user.click(await screen.findByRole('option', { name: 'openai' }))
    await user.clear(screen.getByLabelText('Address'))
    await user.type(screen.getByLabelText('Address'), 'http://nope')
    await user.type(screen.getByLabelText('API key'), 'fake-key-for-the-test')
    await user.click(screen.getByRole('button', { name: 'Add the provider' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('must be an https address')
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(net.of('POST', '/v1/gateway/admin/providers')).toHaveLength(1)
  })

  it('turns a provider off, and replaces a key with a password field', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'PUT /v1/gateway/admin/providers/1': () => json(provider({ enabled: false })),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await user.click(await screen.findByRole('switch', { name: 'Turn off the provider openai' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/providers/1')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/providers/1')[0].body).toEqual({ enabled: false })

    await user.click(screen.getByRole('button', { name: 'Replace the key of openai' }))
    const key = screen.getByLabelText('New API key')
    expect(key).toHaveAttribute('type', 'password')
    expect(screen.getByRole('button', { name: 'Replace the key' })).toBeDisabled()
    await user.type(key, 'sk-new-0123456789abcdef')
    await user.click(screen.getByRole('button', { name: 'Replace the key' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/providers/1')).toHaveLength(2))
    expect(net.of('PUT', '/v1/gateway/admin/providers/1')[1].body).toEqual({ api_key: 'sk-new-0123456789abcdef' })
  })

  it('asks before removing a provider and says what goes with it', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'DELETE /v1/gateway/admin/providers/1': () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await user.click(await screen.findByRole('button', { name: 'Remove the provider openai' }))
    expect(net.of('DELETE', '/v1/gateway')).toHaveLength(0)
    expect(screen.getByRole('dialog')).toHaveTextContent('and its 2 models are removed')
    await user.click(screen.getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(net.of('DELETE', '/v1/gateway/admin/providers/1')).toHaveLength(1))
  })

  it('shows what went wrong when a switch is refused, and does not claim it changed', async () => {
    stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'PUT /v1/gateway/admin/providers/1': () => json({ error: 'there is no such provider' }, 404),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await user.click(await screen.findByRole('switch', { name: 'Turn off the provider openai' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('there is no such provider')
  })

  it('adds a pass-through provider with default and ceiling prices and validates half-filled rates', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'POST /v1/gateway/admin/providers': () => json(provider({ allow_all_models: true }), 201),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await screen.findByText('No providers yet')
    await user.click(screen.getByRole('button', { name: /Add a provider/ }))
    await user.click(screen.getByRole('combobox', { name: 'Kind' }))
    await user.click(await screen.findByRole('option', { name: 'openai' }))
    await user.type(screen.getByLabelText('API key'), 'fake-key-for-the-test')
    await user.click(screen.getByRole('switch', { name: 'Allow all models' }))

    const defGroup = screen.getByRole('group', { name: 'Default price' })
    await user.type(within(defGroup).getByLabelText('Input'), '0.3')
    expect(await screen.findByRole('alert')).toHaveTextContent('both an input and an output rate')
    expect(screen.getByRole('button', { name: 'Add the provider' })).toBeDisabled()
    await user.type(within(defGroup).getByLabelText('Output'), '1.2')

    const ceilGroup = screen.getByRole('group', { name: 'Ceiling price' })
    await user.type(within(ceilGroup).getByLabelText('Input'), '10')
    await user.type(within(ceilGroup).getByLabelText('Output'), '30')

    await user.click(screen.getByRole('button', { name: 'Add the provider' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/providers')).toHaveLength(1))
    expect(net.of('POST', '/v1/gateway/admin/providers')[0].body).toEqual({
      name: 'openai',
      kind: 'openai',
      base_url: 'https://api.openai.com/v1',
      api_key: 'fake-key-for-the-test',
      allow_private: false,
      allow_all_models: true,
      default_price: { input: 0.3, output: 1.2, cache_read: 0, cache_write: 0 },
      ceiling_price: { input: 10, output: 30, cache_read: 0, cache_write: 0 },
    })
  })

  it('requires a new API key when editing a keyed provider origin', async () => {
    const row = provider()
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [row] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'PUT /v1/gateway/admin/providers/1': () => json(row),
    })
    const user = userEvent.setup()
    render(<Providers />)
    await user.click(await screen.findByRole('button', { name: 'Edit openai' }))
    const address = screen.getByLabelText('Address')
    const save = screen.getByRole('button', { name: 'Save' })
    await user.clear(address)
    await user.type(address, 'https://api.openai.com:443/v2')
    expect(screen.queryByLabelText('API key')).not.toBeInTheDocument()
    expect(save).toBeEnabled()
    await user.clear(address)
    await user.type(address, 'https://api.openai.com:8443/v2')
    expect(save).toBeDisabled()
    expect(net.of('PUT', '/v1/gateway/admin/providers/1')).toHaveLength(0)
    const keyInput = screen.getByLabelText('API key')
    expect(keyInput).toHaveAttribute('type', 'password')
    await user.type(keyInput, 'fresh-test-key')
    await user.click(save)
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/providers/1')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/providers/1')[0].body).toMatchObject({
      base_url: 'https://api.openai.com:8443/v2', api_key: 'fresh-test-key',
    })
  })

  it('shows fallback prices on a provider and lets an admin set and clear them', async () => {
    const withPrices = provider({
      id: 4,
      name: 'openrouter',
      kind: 'openrouter',
      allow_all_models: true,
      default_price: { input: 0.3, output: 1.2, cache_read: 0, cache_write: 0 },
      ceiling_price: null,
    })
    const net = stubFetch({
      'GET /v1/gateway/admin/providers': () => json({ providers: [withPrices] }),
      'GET /v1/gateway/admin/options': () => json(options),
      'PUT /v1/gateway/admin/providers/4': () => json(withPrices),
    })
    const user = userEvent.setup()
    render(<Providers />)
    const table = await screen.findByRole('table', { name: 'Providers' })
    expect(within(table).getByText('Default $0.3 in, $1.2 out')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Edit openrouter' }))
    const defGroup = screen.getByRole('group', { name: 'Default price' })
    expect(within(defGroup).getByLabelText('Input')).toHaveValue('0.3')
    expect(within(defGroup).getByLabelText('Output')).toHaveValue('1.2')

    await user.click(within(defGroup).getByRole('button', { name: 'Clear default price' }))
    const ceilGroup = screen.getByRole('group', { name: 'Ceiling price' })
    await user.type(within(ceilGroup).getByLabelText('Input'), '5')
    await user.type(within(ceilGroup).getByLabelText('Output'), '15')

    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/providers/4')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/providers/4')[0].body).toEqual({
      base_url: 'https://api.openai.com/v1',
      allow_private: false,
      allow_all_models: true,
      clear_default_price: true,
      ceiling_price: { input: 5, output: 15, cache_read: 0, cache_write: 0 },
    })
  })
})

describe('the models page', () => {
  it('shows where each price came from, the catalog release, and warns of a model with no price', async () => {
    stubFetch({
      'GET /v1/gateway/admin/models': () =>
        json({
          catalog_version: 'v6.16.1',
          models: [
            model(),
            model({ id: 2, alias: 'openrouter:x/y', provider: 'openrouter', price: { input: 3, output: 15, cache_read: 0, cache_write: 0 }, catalog: null, effective: { source: 'admin', card: { input: 3, output: 15, cache_read: 0, cache_write: 0 } } }),
            model({ id: 3, alias: 'openrouter:z/w', provider: 'openrouter', catalog: null, effective: { source: 'none', card: null }, callable: false }),
          ],
        }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
    })
    render(<Models />)
    const table = await screen.findByRole('table', { name: 'Models' })
    // The price is drawn twice, once under the name for a phone and once in its own column, and the
    // stylesheet shows one. The test sees both because it applies none.
    expect(within(table).getAllByText('Catalog, SDK v6.16.1')).toHaveLength(2)
    expect(within(table).getAllByText('Set by you')).toHaveLength(2)
    expect(within(table).getAllByText('$2.5 in, $10 out')).toHaveLength(2)
    // The badge is drawn twice for the same reason, and the Callable column gives the reason once more.
    expect(within(table).getAllByText('No price')).toHaveLength(3)
    expect(screen.getByRole('alert')).toHaveTextContent('1 model has no price and cannot be called')
    expect(screen.getByText(/SDK v6.16.1 and carries no dates/)).toBeInTheDocument()
  })

  it('has no warning when every model is priced', async () => {
    stubFetch({ 'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [model()] }), 'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }) })
    render(<Models />)
    await screen.findByRole('table', { name: 'Models' })
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('cannot add a model before there is a provider', async () => {
    stubFetch({ 'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }), 'GET /v1/gateway/admin/providers': () => json({ providers: [] }) })
    render(<Models />)
    expect(await screen.findByText('No models yet')).toBeInTheDocument()
    expect(screen.getByText('Add a provider first.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Add a model/ })).toBeDisabled()
  })

  it('adds a model with a price of zero as a price, and a half-filled price is refused before it is sent', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'POST /v1/gateway/admin/models': () => json(model({ id: 9 }), 201),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    await user.type(screen.getByLabelText("The provider's name for it"), 'llama3')
    await user.type(screen.getByLabelText('Input'), '1')
    expect(await screen.findByText('A price needs both an input and an output rate.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Add the model' })).toBeDisabled()
    await user.type(screen.getByLabelText('Output'), '0')
    await user.clear(screen.getByLabelText('Input'))
    await user.type(screen.getByLabelText('Input'), '0')
    expect(screen.getByRole('button', { name: 'Add the model' })).toBeEnabled()
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(net.of('POST', '/v1/gateway/admin/models')[0].body).toEqual({ provider_id: 1, upstream_model: 'llama3', price: { input: 0, output: 0, cache_read: 0, cache_write: 0 } })
  })

  it('says what the answer size is for and the number the server uses when it is blank, and does not call it a limit on answers', async () => {
    stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    const field = screen.getByLabelText('Answer size to reserve, in tokens (optional)')
    expect(field).toBeInTheDocument()
    const hint = screen.getByText(/spend cap reserves room/)
    expect(hint).toHaveTextContent('Blank reserves 32,768.')
    expect(hint).toHaveTextContent('it does not shorten answers')
    expect(screen.queryByText(/Longest answer/)).not.toBeInTheDocument()
  })

  it('needs a provider chosen when there is more than one, and sends the one chosen', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider(), provider({ id: 2, name: 'groq', kind: 'groq' })] }),
      'POST /v1/gateway/admin/models': () => json(model({ id: 9 }), 201),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    await user.type(screen.getByLabelText("The provider's name for it"), 'llama-3')
    expect(screen.getByRole('button', { name: 'Add the model' })).toBeDisabled()
    await user.click(screen.getByRole('combobox', { name: 'Provider' }))
    await user.click(await screen.findByRole('option', { name: 'groq' }))
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(net.of('POST', '/v1/gateway/admin/models')[0].body).toEqual({ provider_id: 2, upstream_model: 'llama-3' })
  })

  it('sends no price at all when the fields are empty, so the catalog applies', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'POST /v1/gateway/admin/models': () => json(model({ id: 9 }), 201),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    await user.type(screen.getByLabelText("The provider's name for it"), 'gpt-4o')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(net.of('POST', '/v1/gateway/admin/models')[0].body).toEqual({ provider_id: 1, upstream_model: 'gpt-4o' })
  })

  it('clears a set price when its fields are emptied, and keeps the catalog price underneath', async () => {
    const set = model({ id: 4, price: { input: 3, output: 15, cache_read: 0, cache_write: 0 }, effective: { source: 'admin', card: { input: 3, output: 15, cache_read: 0, cache_write: 0 } } })
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [set] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'PUT /v1/gateway/admin/models/4': () => json(model()),
    })
    const user = userEvent.setup()
    render(<Models />)
    await user.click(await screen.findByRole('button', { name: 'Edit the model openai:gpt-4o' }))
    expect(screen.getByLabelText('Input')).toHaveValue('3')
    // Emptying two of four fields is a half-filled price, which the form refuses and says why.
    await user.clear(screen.getByLabelText('Input'))
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    await user.click(screen.getByRole('button', { name: /Clear the price/ }))
    expect(screen.getByLabelText('Input')).toHaveValue('')
    expect(screen.queryByRole('button', { name: /Clear the price/ })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/models/4')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/models/4')[0].body).toEqual({ upstream_model: 'gpt-4o', clear_price: true, clear_max_output_tokens: false })
  })

  it('turns a model off and asks before removing one', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [model()] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      'PUT /v1/gateway/admin/models/1': () => json(model({ enabled: false })),
      'DELETE /v1/gateway/admin/models/1': () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    render(<Models />)
    await user.click(await screen.findByRole('switch', { name: 'Turn off the model openai:gpt-4o' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/models/1')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/models/1')[0].body).toEqual({ enabled: false })
    await user.click(screen.getByRole('button', { name: 'Remove the model openai:gpt-4o' }))
    expect(net.of('DELETE', '/v1/gateway')).toHaveLength(0)
    await user.click(screen.getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(net.of('DELETE', '/v1/gateway/admin/models/1')).toHaveLength(1))
  })
})

describe('picking a model from what the provider offers', () => {
  const listed = (id: string, over: Partial<ListedModel> = {}): ListedModel => ({ id, price: null, price_source: 'none', added: false, ...over })
  const reported = { input: 3, output: 15, cache_read: 0, cache_write: 0 }
  const live: ModelListing = {
    source: 'live',
    models: [
      listed('gpt-4o', { price: card, price_source: 'catalog' }),
      listed('anthropic/claude-sonnet-4', { name: 'Anthropic: Claude Sonnet 4', context_length: 200000, price: reported, price_source: 'provider' }),
      listed('mystery-model'),
      listed('gpt-4o-mini', { added: true, price: card, price_source: 'catalog' }),
    ],
  }
  const open = async (listing: ModelListing | 'fails') => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider(), provider({ id: 2, name: 'other' })] }),
      'GET /v1/gateway/admin/providers/1/models': () => (listing === 'fails' ? json({ error: 'the gateway could not do that' }, 500) : json(listing)),
      'POST /v1/gateway/admin/models': () => json(model({ id: 9 }), 201),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    await user.click(screen.getByRole('combobox', { name: 'Provider' }))
    await user.click(await screen.findByRole('option', { name: 'openai' }))
    return { net, user }
  }
  const posted = (net: ReturnType<typeof stubFetch>) => net.of('POST', '/v1/gateway/admin/models')[0]?.body
  /** The entry for exactly this id, since "gpt-4o" is also the start of "gpt-4o-mini". */
  const entry = async (id: string) => {
    const list = await screen.findByRole('list', { name: 'Models the provider offers' })
    const hit = within(list).getAllByRole('button').find((b) => b.querySelector('span > span')?.textContent === id)
    if (!hit) throw new Error(`the list has no entry for ${id}`)
    return hit
  }

  it('lists what the provider offers, says the list is live, and shows each price and the ones already added', async () => {
    await open(live)
    const list = await screen.findByRole('list', { name: 'Models the provider offers' })
    expect(await screen.findByText('The provider lists 4 models.')).toBeInTheDocument()
    expect(within(list).getAllByRole('button')).toHaveLength(4)
    expect(within(list).getByText('$2.5 in, $10 out')).toBeInTheDocument()
    expect(within(list).getByText('$3 in, $15 out, as the provider says')).toBeInTheDocument()
    expect(within(list).getByText('Anthropic: Claude Sonnet 4, 200,000 tokens of context')).toBeInTheDocument()
    expect(within(list).getByText('No price')).toBeInTheDocument()
    expect(within(list).getByRole('button', { name: /gpt-4o-mini/ })).toBeDisabled()
    expect(within(list).getByText('Added')).toBeInTheDocument()
  })

  it('fills the name from the model chosen and sends it with no price when the catalog has one', async () => {
    const { net, user } = await open(live)
    await user.click(await entry('gpt-4o'))
    expect(screen.getByLabelText("The provider's name for it")).toHaveValue('gpt-4o')
    expect(screen.getByLabelText('Input')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'gpt-4o' })
  })

  it('fills the price a provider reports, which is sent as the administrator\'s once it is saved', async () => {
    const { net, user } = await open(live)
    await user.click(await screen.findByRole('button', { name: /anthropic\/claude-sonnet-4/ }))
    expect(screen.getByLabelText('Input')).toHaveValue('3')
    expect(screen.getByLabelText('Output')).toHaveValue('15')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'anthropic/claude-sonnet-4', price: reported })
  })

  it('takes the reported price back out when another model is chosen, so it is not carried to a model it was not for', async () => {
    const { net, user } = await open(live)
    await user.click(await screen.findByRole('button', { name: /anthropic\/claude-sonnet-4/ }))
    expect(screen.getByLabelText('Input')).toHaveValue('3')
    await user.click(await entry('gpt-4o'))
    expect(screen.getByLabelText('Input')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'gpt-4o' })
  })

  it('takes a price the provider reported back out when another provider is chosen, since it was for a model of the first', async () => {
    const { net, user } = await open(live)
    await user.click(await screen.findByRole('button', { name: /anthropic\/claude-sonnet-4/ }))
    expect(screen.getByLabelText('Input')).toHaveValue('3')
    await user.click(screen.getByRole('combobox', { name: 'Provider' }))
    await user.click(await screen.findByRole('option', { name: 'other' }))
    expect(screen.getByLabelText('Input')).toHaveValue('')
    expect(screen.getByLabelText('Output')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 2, upstream_model: 'anthropic/claude-sonnet-4' })
  })

  it('keeps a price the administrator typed when the provider is changed', async () => {
    const { net, user } = await open(live)
    await user.type(screen.getByLabelText('Input'), '7')
    await user.type(screen.getByLabelText('Output'), '21')
    await user.click(screen.getByRole('combobox', { name: 'Provider' }))
    await user.click(await screen.findByRole('option', { name: 'other' }))
    expect(screen.getByLabelText('Input')).toHaveValue('7')
    await user.type(screen.getByLabelText("The provider's name for it"), 'x')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toMatchObject({ provider_id: 2, price: { input: 7, output: 21 } })
  })

  it('is a drawer with the form in a body that scrolls between a header and a footer that stay, so nothing is cut off by the screen', async () => {
    await open(live)
    const drawer = screen.getByRole('dialog')
    expect(drawer).toHaveAttribute('data-slot', 'sheet-content')
    const form = drawer.querySelector('form') as HTMLElement
    expect(form).toHaveClass('flex', 'flex-col', 'min-h-0')
    const body = screen.getByLabelText("The provider's name for it").closest('.overflow-y-auto')
    expect(body).toHaveClass('flex-1', 'min-h-0')
    expect(within(drawer).getByRole('button', { name: 'Add the model' }).closest('[data-slot=sheet-footer]')).not.toBeNull()
  })

  it('lets a long model id and a long price wrap inside the list and never widen it', async () => {
    const long = 'a-provider/an-extremely-long-model-identifier-that-would-otherwise-push-the-whole-form-wider-than-the-drawer'
    await open({ source: 'live', models: [listed(long, { name: 'A long display name, '.repeat(6), price: reported, price_source: 'provider' })] })
    const row = await screen.findByRole('button', { name: new RegExp(long.slice(0, 20)) })
    expect(row).toHaveClass('min-w-0', 'flex-col')
    expect(screen.getByText(long)).toHaveAttribute('title', long)
    expect(screen.getByText(long)).toHaveClass('truncate', 'min-w-0')
    expect(screen.getByText('$3 in, $15 out, as the provider says').className).toContain('[overflow-wrap:anywhere]')
  })

  it('keeps what was typed when the page behind the drawer is clicked, and leaves when nothing was typed', async () => {
    const { user } = await open(live)
    await user.type(screen.getByLabelText("The provider's name for it"), 'gpt-4o')
    await user.click(document.querySelector('[data-slot=sheet-overlay]') as HTMLElement)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByLabelText("The provider's name for it")).toHaveValue('gpt-4o')
  })

  it('closes on an outside click when the form is untouched', async () => {
    stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider(), provider({ id: 2, name: 'other' })] }),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    await user.click(document.querySelector('[data-slot=sheet-overlay]') as HTMLElement)
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('moves through the list with the arrow keys, from the name field in and back out, and picks with Enter', async () => {
    const { user } = await open(live)
    const field = screen.getByLabelText("The provider's name for it")
    await user.click(field)
    await user.keyboard('{ArrowDown}')
    const list = await screen.findByRole('list', { name: 'Models the provider offers' })
    const rows = within(list).getAllByRole('button').filter((b) => !(b as HTMLButtonElement).disabled)
    expect(rows[0]).toHaveFocus()
    await user.keyboard('{ArrowDown}')
    expect(rows[1]).toHaveFocus()
    await user.keyboard('{ArrowUp}{ArrowUp}')
    expect(field).toHaveFocus()
    await user.keyboard('{ArrowDown}{ArrowDown}{Enter}')
    expect(field).toHaveValue(rows[1].querySelector('span > span')?.textContent)
  })

  it('takes the reported price back out when the name is typed over after a pick', async () => {
    const { net, user } = await open(live)
    await user.click(await screen.findByRole('button', { name: /anthropic\/claude-sonnet-4/ }))
    expect(screen.getByLabelText('Input')).toHaveValue('3')
    await user.type(screen.getByLabelText("The provider's name for it"), '-x')
    expect(screen.getByLabelText('Input')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'anthropic/claude-sonnet-4-x' })
  })

  it('keeps a price the administrator changed after a pick when the provider is changed', async () => {
    const { net, user } = await open(live)
    await user.click(await screen.findByRole('button', { name: /anthropic\/claude-sonnet-4/ }))
    const input = screen.getByLabelText('Input')
    await user.clear(input)
    await user.type(input, '4')
    await user.click(screen.getByRole('combobox', { name: 'Provider' }))
    await user.click(await screen.findByRole('option', { name: 'other' }))
    expect(screen.getByLabelText('Input')).toHaveValue('4')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toMatchObject({ provider_id: 2, price: { input: 4 } })
  })

  it('narrows the list as the name is typed, and a name that is not on it is still used as typed', async () => {
    const { net, user } = await open(live)
    const field = screen.getByLabelText("The provider's name for it")
    await user.type(field, 'sonnet')
    const list = await screen.findByRole('list', { name: 'Models the provider offers' })
    expect(within(list).getAllByRole('button')).toHaveLength(1)
    await user.clear(field)
    await user.type(field, 'my-own-finetune')
    expect(screen.getByText('Nothing on the list matches. The name you typed will be used as it is.')).toBeInTheDocument()
    expect(screen.queryByRole('list', { name: 'Models the provider offers' })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'my-own-finetune' })
  })

  it('says when the list is the bundled one and why, and still lets a name be typed', async () => {
    const { net, user } = await open({ source: 'catalog', note: 'the provider refused the key when asked for its models, so this is the bundled list', models: [listed('gpt-4o', { price: card, price_source: 'catalog' })] })
    expect(await screen.findByText('The provider refused the key when asked for its models, so this is the bundled list.')).toBeInTheDocument()
    expect(screen.queryByText(/The provider lists/)).not.toBeInTheDocument()
    await user.type(screen.getByLabelText("The provider's name for it"), 'gpt-9')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'gpt-9' })
  })

  it('says the list is empty and why, rather than leaving a blank, and a name can still be typed', async () => {
    const { user } = await open({ source: 'catalog', note: "the provider has no list of its models to give (it answered 404), so this is the bundled list; the catalog has no models for this kind, so type the provider's name for the model", models: [] })
    expect(await screen.findByText(/type the provider's name for the model/)).toBeInTheDocument()
    expect(screen.queryByRole('list', { name: 'Models the provider offers' })).not.toBeInTheDocument()
    await user.type(screen.getByLabelText("The provider's name for it"), 'x')
    expect(screen.getByRole('button', { name: 'Add the model' })).toBeEnabled()
  })

  it('says the list could not be loaded when the server fails, and a name can still be typed and added', async () => {
    const { net, user } = await open('fails')
    expect(await screen.findByText(/The list could not be loaded \(The server could not answer\. Try again in a moment\.\)/)).toBeInTheDocument()
    await user.type(screen.getByLabelText("The provider's name for it"), 'gpt-4o')
    await user.click(screen.getByRole('button', { name: 'Add the model' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/models')).toHaveLength(1))
    expect(posted(net)).toEqual({ provider_id: 1, upstream_model: 'gpt-4o' })
  })

  it('draws the first fifty and says how many more match', async () => {
    const many: ModelListing = { source: 'live', models: Array.from({ length: 80 }, (_, i) => listed(`model-${String(i).padStart(2, '0')}`)) }
    await open(many)
    const list = await screen.findByRole('list', { name: 'Models the provider offers' })
    expect(within(list).getAllByRole('button')).toHaveLength(50)
    expect(screen.getByText('30 more match. Type more of the name to narrow the list.')).toBeInTheDocument()
  })

  it('asks for no list until a provider is chosen, and for the one chosen when there are two', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider(), provider({ id: 2, name: 'groq', kind: 'groq' })] }),
      'GET /v1/gateway/admin/providers/2/models': () => json({ source: 'live', models: [listed('llama-3.3-70b')] }),
    })
    const user = userEvent.setup()
    render(<Models />)
    await screen.findByText('No models yet')
    await user.click(screen.getByRole('button', { name: /Add a model/ }))
    expect(net.of('GET', '/v1/gateway/admin/providers/')).toHaveLength(0)
    await user.click(screen.getByRole('combobox', { name: 'Provider' }))
    await user.click(await screen.findByRole('option', { name: 'groq' }))
    expect(await screen.findByRole('button', { name: /llama-3.3-70b/ })).toBeInTheDocument()
    expect(net.of('GET', '/v1/gateway/admin/providers/').map((c) => c.url)).toEqual(['/v1/gateway/admin/providers/2/models'])
  })

  it('does not offer the list when an existing model is edited, since its provider is fixed, and asks the server for none', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/models': () => json({ catalog_version: 'v1', models: [model()] }),
      'GET /v1/gateway/admin/providers': () => json({ providers: [provider()] }),
      // A list the picker would draw if it were there, so its absence is the page's doing and not a failed request.
      'GET /v1/gateway/admin/providers/1/models': () => json({ source: 'live', models: [listed('gpt-4o', { price: card, price_source: 'catalog' })] }),
    })
    const user = userEvent.setup()
    render(<Models />)
    await user.click(await screen.findByRole('button', { name: 'Edit the model openai:gpt-4o' }))
    expect(screen.getByLabelText("The provider's name for it")).toHaveValue('gpt-4o')
    expect(screen.queryByRole('list', { name: 'Models the provider offers' })).not.toBeInTheDocument()
    expect(net.of('GET', '/v1/gateway/admin/providers/')).toHaveLength(0)
  })
})

describe('the budgets page', () => {
  const serve = (budgets: GatewayBudget[], raises: GatewayRaise[], extra: Record<string, () => Response> = {}) =>
    stubFetch({ 'GET /v1/gateway/admin/budgets': () => json({ budgets, windows: ['hour', 'day', 'week', 'month'] }), 'GET /v1/gateway/admin/raises': () => json({ raises }), ...extra })

  it('shows what is spent against each cap and what was raised, and says a cap of nothing is no limit', async () => {
    serve([budget({ raised_usd: 5 }), budget({ id: 2, scope: 'server', subject: '', window: 'month', limit_usd: 500, spent_usd: 120, held_usd: 0 }), budget({ id: 3, scope: 'default', subject: '', limit_usd: 3, spent_usd: 0, held_usd: 0 })], [])
    render(<Budgets />)
    const table = await screen.findByRole('table', { name: 'Budgets' })
    expect(within(table).getByText('oidc:ana')).toBeInTheDocument()
    expect(within(table).getByText('$5.00 of $15.00')).toBeInTheDocument()
    expect(within(table).getByText('+ $5.00 raised')).toBeInTheDocument()
    expect(within(table).getByText('Whole server')).toBeInTheDocument()
    expect(within(table).getByText('Everyone without their own')).toBeInTheDocument()
    expect(within(table).getAllByRole('img', { name: /percent used/ })).toHaveLength(3)
  })

  it('says so when there are no budgets and what that means', async () => {
    serve([], [])
    render(<Budgets />)
    expect(await screen.findByText('No budgets, so no limit')).toBeInTheDocument()
  })

  it('sets a person budget, naming the person, and refuses to send one with no person', async () => {
    const net = serve([], [], { 'PUT /v1/gateway/admin/budgets': () => json(budget()) })
    const user = userEvent.setup()
    render(<Budgets />)
    await screen.findByText('No budgets, so no limit')
    await user.click(screen.getByRole('button', { name: /Set a budget/ }))
    await user.type(screen.getByLabelText('Limit, in dollars'), '25')
    expect(await screen.findByText(/Name the person/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    await user.type(screen.getByLabelText('Person'), 'oidc:ana')
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/budgets')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/budgets')[0].body).toEqual({ scope: 'person', subject: 'oidc:ana', window: 'day', limit_usd: 25 })
  })

  it('sends a limit of zero as zero, because zero blocks everything that costs anything', async () => {
    const net = serve([budget()], [], { 'PUT /v1/gateway/admin/budgets': () => json(budget({ limit_usd: 0 })) })
    const user = userEvent.setup()
    render(<Budgets />)
    await user.click(await screen.findByRole('button', { name: /Change the limit of oidc:ana per day/ }))
    expect(screen.getByLabelText('Person')).toBeDisabled()
    await user.clear(screen.getByLabelText('Limit, in dollars'))
    await user.type(screen.getByLabelText('Limit, in dollars'), '0')
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(net.of('PUT', '/v1/gateway/admin/budgets')).toHaveLength(1))
    expect(net.of('PUT', '/v1/gateway/admin/budgets')[0].body).toMatchObject({ limit_usd: 0 })
  })

  it('raises a cap for a number of days and sends the moment it ends', async () => {
    const net = serve([budget()], [], { 'POST /v1/gateway/admin/raises': () => json(raise(), 201) })
    const user = userEvent.setup()
    render(<Budgets />)
    await user.click(await screen.findByRole('button', { name: /Raise oidc:ana per day for a while/ }))
    expect(screen.getByRole('button', { name: 'Raise it' })).toBeDisabled()
    await user.type(screen.getByLabelText('Add, in dollars'), '10')
    await user.click(screen.getByRole('button', { name: 'Raise it' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/raises')).toHaveLength(1))
    const body = net.of('POST', '/v1/gateway/admin/raises')[0].body as { scope: string; subject: string; window: string; add_usd: number; expires_at: string }
    expect(body).toMatchObject({ scope: 'person', subject: 'oidc:ana', window: 'day', add_usd: 10 })
    const ends = Date.parse(body.expires_at)
    expect(ends - Date.now()).toBeGreaterThan(6.9 * 86_400_000)
    expect(ends - Date.now()).toBeLessThan(7.1 * 86_400_000)
  })

  it('refuses a raise of more than a year before it is sent', async () => {
    const net = serve([budget()], [])
    const user = userEvent.setup()
    render(<Budgets />)
    await user.click(await screen.findByRole('button', { name: /Raise oidc:ana per day for a while/ }))
    await user.type(screen.getByLabelText('Add, in dollars'), '10')
    await user.clear(screen.getByLabelText('For how many days'))
    await user.type(screen.getByLabelText('For how many days'), '400')
    expect(await screen.findByText(/lasts from 1 to 366 days/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Raise it' })).toBeDisabled()
    expect(net.of('POST', '/v1/gateway')).toHaveLength(0)
  })

  it('lists raises, marks those that ended or were revoked, and ends one in force after asking', async () => {
    const net = serve([budget()], [raise(), raise({ id: 2, active: false, expires_at: '2020-01-01T00:00:00Z', reason: 'old' }), raise({ id: 3, active: false, revoked_at: '2026-11-01T00:00:00Z', reason: 'undone' })], {
      'DELETE /v1/gateway/admin/raises/1': () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    render(<Budgets />)
    const table = await screen.findByRole('table', { name: 'Raises' })
    expect(within(table).getByText('Ended')).toBeInTheDocument()
    expect(within(table).getByText('Revoked')).toBeInTheDocument()
    expect(within(table).getAllByRole('button', { name: /End the raise/ })).toHaveLength(1)
    await user.click(within(table).getByRole('button', { name: /End the raise of \$5\.00 for oidc:ana now/ }))
    expect(net.of('DELETE', '/v1/gateway')).toHaveLength(0)
    await user.click(screen.getByRole('button', { name: 'End the raise' }))
    await waitFor(() => expect(net.of('DELETE', '/v1/gateway/admin/raises/1')).toHaveLength(1))
  })

  it('offers no raise for the default budget, which is not anyone in particular', async () => {
    serve([budget({ id: 5, scope: 'default', subject: '' })], [])
    render(<Budgets />)
    await screen.findByRole('table', { name: 'Budgets' })
    expect(screen.queryByRole('button', { name: /Raise Everyone without their own/ })).not.toBeInTheDocument()
  })

  it('asks before removing a budget', async () => {
    const net = serve([budget()], [], { 'DELETE /v1/gateway/admin/budgets/1': () => new Response(null, { status: 204 }) })
    const user = userEvent.setup()
    render(<Budgets />)
    await user.click(await screen.findByRole('button', { name: /Remove the budget of oidc:ana per day/ }))
    expect(net.of('DELETE', '/v1/gateway')).toHaveLength(0)
    await user.click(screen.getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(net.of('DELETE', '/v1/gateway/admin/budgets/1')).toHaveLength(1))
  })
})

describe('the requests page', () => {
  it('lists requests with their state, counts those waiting, and offers a decision only on a waiting one', async () => {
    stubFetch({ 'GET /v1/gateway/admin/requests': () => json({ requests: [request(), request({ id: 2, status: 'approved', decided_by: 'oidc:root', subject: 'oidc:ana' }), request({ id: 3, status: 'denied', decided_by: 'oidc:root', decision_note: 'cheaper model', subject: 'oidc:dan' })] }) })
    render(<Requests />)
    const table = await screen.findByRole('table', { name: 'Requests for more' })
    expect(screen.getByText(/1 waiting/)).toBeInTheDocument()
    expect(within(table).getAllByRole('button', { name: /^Approve the request/ })).toHaveLength(1)
    expect(within(table).getAllByRole('button', { name: /^Deny the request/ })).toHaveLength(1)
    expect(within(table).getByText('“cheaper model”')).toBeInTheDocument()
  })

  it('says so when there are none', async () => {
    stubFetch({ 'GET /v1/gateway/admin/requests': () => json({ requests: [] }) })
    render(<Requests />)
    expect(await screen.findByText('No requests')).toBeInTheDocument()
  })

  it('approves with an amount that starts at what was asked, and an end the administrator chooses', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/requests': () => json({ requests: [request()] }),
      'POST /v1/gateway/admin/requests/1/approve': () => json(request({ status: 'approved' })),
    })
    const user = userEvent.setup()
    render(<Requests />)
    await user.click(await screen.findByRole('button', { name: 'Approve the request of oidc:carol' }))
    expect(screen.getByLabelText('Give, in dollars')).toHaveValue('15')
    await user.clear(screen.getByLabelText('Give, in dollars'))
    await user.type(screen.getByLabelText('Give, in dollars'), '8')
    await user.clear(screen.getByLabelText('For how many days'))
    await user.type(screen.getByLabelText('For how many days'), '3')
    await user.type(screen.getByLabelText('Note to them (optional)'), 'just this week')
    await user.click(screen.getByRole('button', { name: 'Approve' }))
    await waitFor(() => expect(net.of('POST', '/v1/gateway/admin/requests/1/approve')).toHaveLength(1))
    const body = net.of('POST', '/v1/gateway/admin/requests/1/approve')[0].body as { add_usd: number; expires_at: string; note: string }
    expect(body.add_usd).toBe(8)
    expect(body.note).toBe('just this week')
    expect(Date.parse(body.expires_at) - Date.now()).toBeGreaterThan(2.9 * 86_400_000)
    expect(Date.parse(body.expires_at) - Date.now()).toBeLessThan(3.1 * 86_400_000)
  })

  it('refuses an approval of nothing before it is sent', async () => {
    const net = stubFetch({ 'GET /v1/gateway/admin/requests': () => json({ requests: [request()] }) })
    const user = userEvent.setup()
    render(<Requests />)
    await user.click(await screen.findByRole('button', { name: 'Approve the request of oidc:carol' }))
    await user.clear(screen.getByLabelText('Give, in dollars'))
    await user.type(screen.getByLabelText('Give, in dollars'), '0')
    expect(screen.getByRole('button', { name: 'Approve' })).toBeDisabled()
    expect(net.of('POST', '/v1/gateway')).toHaveLength(0)
  })

  it('denies with a note and no amount, and shows a conflict if another administrator got there first', async () => {
    const net = stubFetch({
      'GET /v1/gateway/admin/requests': () => json({ requests: [request()] }),
      'POST /v1/gateway/admin/requests/1/deny': () => json({ error: 'already exists: the request was already approved' }, 409),
    })
    const user = userEvent.setup()
    render(<Requests />)
    await user.click(await screen.findByRole('button', { name: 'Deny the request of oidc:carol' }))
    expect(screen.queryByLabelText('Give, in dollars')).not.toBeInTheDocument()
    await user.type(screen.getByLabelText('Note to them (optional)'), 'no')
    await user.click(screen.getByRole('button', { name: 'Deny' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('already approved')
    expect(net.of('POST', '/v1/gateway/admin/requests/1/deny')[0].body).toEqual({ note: 'no' })
  })
})

describe('the usage page', () => {
  const usage: GatewayUsage = {
    from: '2026-11-01T00:00:00Z', to: '2026-12-01T00:00:00Z', total_usd: 314.7, calls: 4120, estimated_calls: 12,
    by_person: [{ key: 'oidc:ana', cost_usd: 142.2, calls: 1800, input_tokens: 21_400_000, output_tokens: 2_900_000 }],
    by_model: [{ key: 'openai:gpt-4o', cost_usd: 210.5, calls: 2400, input_tokens: 1, output_tokens: 2 }],
    by_day: [{ key: '2026-11-30', cost_usd: 30, calls: 5, input_tokens: 1, output_tokens: 1 }],
  }

  it('shows the total, the calls and how many were estimated, and each breakdown', async () => {
    stubFetch({ 'GET /v1/gateway/admin/usage?days=30': () => json(usage) })
    render(<Usage />)
    expect(await screen.findByText('$314.70')).toBeInTheDocument()
    expect(screen.getByText('4,120')).toBeInTheDocument()
    expect(screen.getByText('12')).toBeInTheDocument()
    expect(within(screen.getByRole('table', { name: 'Spend by person' })).getByText('$142.20')).toBeInTheDocument()
    expect(within(screen.getByRole('table', { name: 'Spend by model' })).getByText('openai:gpt-4o')).toBeInTheDocument()
    expect(within(screen.getByRole('table', { name: 'Spend by day' })).getByText('2026-11-30')).toBeInTheDocument()
  })

  it('says nothing was spent, rather than showing empty tables, for a quiet period', async () => {
    stubFetch({ 'GET /v1/gateway/admin/usage?days=30': () => json({ ...usage, total_usd: 0, calls: 0, estimated_calls: 0, by_person: [], by_model: [], by_day: [] }) })
    render(<Usage />)
    expect(await screen.findAllByText('Nothing spent in this period')).toHaveLength(3)
    expect(screen.getByText('$0.00')).toBeInTheDocument()
  })

  it('asks again for the period chosen', async () => {
    const net = stubFetch({ 'GET /v1/gateway/admin/usage?days=30': () => json(usage), 'GET /v1/gateway/admin/usage?days=7': () => json({ ...usage, total_usd: 9 }) })
    const user = userEvent.setup()
    render(<Usage />)
    await screen.findByText('$314.70')
    await user.click(screen.getByRole('combobox', { name: 'Period' }))
    await user.click(await screen.findByRole('option', { name: 'Last 7 days' }))
    expect(await screen.findByText('$9.00')).toBeInTheDocument()
    expect(net.of('GET', '/v1/gateway/admin/usage?days=7')).toHaveLength(1)
  })
})
