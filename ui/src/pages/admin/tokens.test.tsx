import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { MachineToken } from '@/lib/types'
import AdminTokens from './tokens'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok-9', name: 'root', provider: 'password', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

const token = (over: Partial<MachineToken> = {}): MachineToken => ({
  id: 1, component: 'insights', name: 'github-ci', role: 'write', hint: 'aB3x', created_by: 'password:root', created_at: '2026-11-30T12:00:00Z', expires_at: null, last_used_at: null, ...over,
})
const options = { providers: ['password'], roles: ['admin'], token_roles: { insights: ['write', 'read'], notary: ['read'] } }

describe('the tokens page', () => {
  it('lists each token with its component, role, the end of its secret and when it expires or was last used', async () => {
    stubFetch({
      'GET /v1/admin/tokens': () => json({ tokens: [token(), token({ id: 2, name: 'old', role: 'read', hint: 'zz99', expires_at: '2020-01-01T00:00:00Z', last_used_at: '2026-11-30T13:00:00Z' })] }),
      'GET /v1/admin/options': () => json(options),
    })
    render(<AdminTokens />)
    await screen.findByText('old')
    const rows = screen.getAllByRole('row')
    expect(within(rows[1]).getByText('github-ci')).toBeInTheDocument()
    expect(within(rows[1]).getByText('Never')).toBeInTheDocument()
    expect(within(rows[1]).getByText('Not yet')).toBeInTheDocument()
    expect(within(rows[2]).getByText('Expired')).toBeInTheDocument()
    expect(within(rows[2]).getByText('zz99')).toBeInTheDocument()
  })

  it('says whose spend a token counts against when that is a person and not the token itself', async () => {
    stubFetch({
      'GET /v1/admin/tokens': () => json({ tokens: [token({ id: 1, name: 'laptop', owner: 'oidc:ana' }), token({ id: 2, name: 'ci', owner: 'token:ci' }), token({ id: 3, name: 'old' })] }),
      'GET /v1/admin/options': () => json(options),
    })
    render(<AdminTokens />)
    await screen.findByText('laptop')
    const rows = screen.getAllByRole('row')
    expect(within(rows[1]).getByText('spends as oidc:ana')).toBeInTheDocument()
    expect(within(rows[2]).queryByText(/spends as/)).not.toBeInTheDocument()
    expect(within(rows[3]).queryByText(/spends as/)).not.toBeInTheDocument()
  })

  // The server lists every token, so the page slices them. Twenty are shown, and the other
  // three must be one press away from either end of the table.
  it('pages the tokens, with the same pager above the table and below it', async () => {
    const many = Array.from({ length: 23 }, (_, i) => token({ id: i + 1, name: `ci-${String(i + 1).padStart(2, '0')}` }))
    stubFetch({ 'GET /v1/admin/tokens': () => json({ tokens: many }), 'GET /v1/admin/options': () => json(options) })
    const user = userEvent.setup()
    render(<AdminTokens />)
    await screen.findByText('ci-01')
    expect(screen.getAllByRole('row')).toHaveLength(21) // the header and 20
    expect(screen.queryByText('ci-21')).not.toBeInTheDocument()
    expect(screen.getAllByText('Showing 1 to 20 of 23')).toHaveLength(2)

    await user.click(within(screen.getByRole('navigation', { name: 'Pages, above the table' })).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('ci-21')).toBeInTheDocument()
    expect(screen.queryByText('ci-01')).not.toBeInTheDocument()
    await user.click(within(screen.getByRole('navigation', { name: 'Pages, below the table' })).getByRole('button', { name: 'First page' }))
    expect(await screen.findByText('ci-01')).toBeInTheDocument()
  })

  it('says so when there are no tokens', async () => {
    stubFetch({ 'GET /v1/admin/tokens': () => json({ tokens: [] }), 'GET /v1/admin/options': () => json(options) })
    render(<AdminTokens />)
    expect(await screen.findByText('No tokens yet')).toBeInTheDocument()
  })

  it('offers no way to make a token when no component takes one', async () => {
    stubFetch({ 'GET /v1/admin/tokens': () => json({ tokens: [] }), 'GET /v1/admin/options': () => json({ ...options, token_roles: {} }) })
    render(<AdminTokens />)
    await screen.findByText('No tokens yet')
    expect(screen.getByRole('button', { name: /make a token/i })).toBeDisabled()
    expect(screen.getByText(/takes provisioned tokens/i)).toBeInTheDocument()
  })

  it('makes a token with the CSRF token, shows its secret once, and lists again', async () => {
    let listed = 0
    const net = stubFetch({
      'GET /v1/admin/tokens': () => json({ tokens: listed++ === 0 ? [] : [token()] }),
      'GET /v1/admin/options': () => json(options),
      'POST /v1/admin/tokens': () => json({ token: token(), secret: 'npt_SECRETSECRETSECRET' }, 201),
    })
    const user = userEvent.setup()
    render(<AdminTokens />)
    await user.click(await screen.findByRole('button', { name: /make a token/i }))
    const dialog = await screen.findByRole('dialog')
    const make = within(dialog).getByRole('button', { name: 'Make the token' })
    expect(make).toBeDisabled()
    await user.click(within(dialog).getByRole('combobox', { name: 'Component' }))
    await user.click(await screen.findByRole('option', { name: 'insights' }))
    await user.click(within(dialog).getByRole('combobox', { name: 'Role' }))
    await user.click(await screen.findByRole('option', { name: 'write' }))
    expect(make).toBeDisabled() // no name yet
    await user.type(within(dialog).getByLabelText('Name'), '  github-ci ')
    await user.type(within(dialog).getByLabelText(/expires after/i), '90')
    expect(make).toBeEnabled()
    await user.click(make)

    await waitFor(() => expect(net.of('POST', '/v1/admin/tokens')).toHaveLength(1))
    const post = net.of('POST', '/v1/admin/tokens')[0]
    expect(post.body).toEqual({ component: 'insights', name: 'github-ci', role: 'write', expires_in_days: 90 })
    expect(post.headers['X-CSRF-Token']).toBe('tok-9')
    expect(await screen.findByTestId('secret')).toHaveTextContent('npt_SECRETSECRETSECRET')
    expect(screen.getByText('export NITPICK_INSIGHTS_TOKEN=npt_SECRETSECRETSECRET')).toBeInTheDocument()
  })

  it('keeps the secret on screen until the person says they have saved it, and then it is gone', async () => {
    stubFetch({
      'GET /v1/admin/tokens': () => json({ tokens: [] }),
      'GET /v1/admin/options': () => json({ ...options, token_roles: { notary: ['read'] } }),
      'POST /v1/admin/tokens': () => json({ token: token({ component: 'notary', role: 'read' }), secret: 'npt_ONLYONCE' }, 201),
    })
    const user = userEvent.setup()
    render(<AdminTokens />)
    await user.click(await screen.findByRole('button', { name: /make a token/i }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Name'), 'ci') // one component and one role are chosen for them
    await user.click(within(dialog).getByRole('button', { name: 'Make the token' }))
    const secret = await screen.findByTestId('secret')
    await user.keyboard('{Escape}')
    expect(secret).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /i have saved it/i }))
    await waitFor(() => expect(screen.queryByTestId('secret')).not.toBeInTheDocument())
    expect(screen.queryByText('npt_ONLYONCE')).not.toBeInTheDocument()
  })

  it("shows the server's refusal in the dialog and leaves it open with what was typed", async () => {
    stubFetch({
      'GET /v1/admin/tokens': () => json({ tokens: [] }),
      'GET /v1/admin/options': () => json({ ...options, token_roles: { notary: ['read'] } }),
      'POST /v1/admin/tokens': () => json({ error: 'invalid token: a token named "ci" already exists for notary' }, 400),
    })
    const user = userEvent.setup()
    render(<AdminTokens />)
    await user.click(await screen.findByRole('button', { name: /make a token/i }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Name'), 'ci')
    await user.click(within(dialog).getByRole('button', { name: 'Make the token' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('already exists')
    expect(within(dialog).getByLabelText('Name')).toHaveValue('ci')
  })

  it('revokes after asking, with the CSRF token, and lists again', async () => {
    let listed = 0
    const net = stubFetch({
      'GET /v1/admin/tokens': () => json({ tokens: listed++ === 0 ? [token()] : [] }),
      'GET /v1/admin/options': () => json(options),
      'DELETE /v1/admin/tokens/1': () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    render(<AdminTokens />)
    await user.click(await screen.findByRole('button', { name: /revoke the insights token github-ci/i }))
    const dialog = await screen.findByRole('dialog')
    expect(net.of('DELETE', '/v1/admin/tokens')).toHaveLength(0) // asking is not revoking
    await user.click(within(dialog).getByRole('button', { name: 'Revoke' }))
    await waitFor(() => expect(net.of('DELETE', '/v1/admin/tokens/1')).toHaveLength(1))
    expect(net.of('DELETE', '/v1/admin/tokens/1')[0].headers['X-CSRF-Token']).toBe('tok-9')
    expect(await screen.findByText('No tokens yet')).toBeInTheDocument()
  })
})
