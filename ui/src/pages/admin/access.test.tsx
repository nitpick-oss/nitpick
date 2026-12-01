import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { Binding } from '@/lib/types'
import AdminAccess from './access'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok-9', name: 'root', provider: 'oidc', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

const binding = (over: Partial<Binding> = {}): Binding => ({
  id: 1, provider: 'oidc', kind: 'group', selector: 'eng', role: 'read', deny: false, created_by: 'oidc:root', created_at: '2026-11-30T12:00:00Z', ...over,
})
const options = { providers: ['oidc'], roles: ['admin', 'read', 'write'] }

describe('the access page', () => {
  it('lists each binding with who it names, its role and whether it grants or denies', async () => {
    stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [binding(), binding({ id: 2, kind: 'user', selector: 'github#12', role: 'write', deny: true })] }),
      'GET /v1/admin/options': () => json(options),
    })
    render(<AdminAccess />)
    await screen.findByText('github#12') // the rows before this are the loading placeholders
    const rows = screen.getAllByRole('row')
    expect(within(rows[1]).getByText('eng')).toBeInTheDocument()
    expect(within(rows[1]).getByText('read')).toBeInTheDocument()
    expect(within(rows[1]).getByText('Grant')).toBeInTheDocument()
    expect(within(rows[2]).getByText('github#12')).toBeInTheDocument()
    expect(within(rows[2]).getByText('Deny')).toBeInTheDocument()
  })

  // The server answers with every binding, so the page slices them. A pager that
  // shows 20 and says there are 23 must leave the other 3 one press away.
  it('shows the first 20 bindings, says how many there are, and turns to the rest at either end', async () => {
    const many = Array.from({ length: 23 }, (_, i) => binding({ id: i + 1, selector: `team-${String(i + 1).padStart(2, '0')}` }))
    stubFetch({ 'GET /v1/admin/bindings': () => json({ bindings: many }), 'GET /v1/admin/options': () => json(options) })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await screen.findByText('team-01')
    expect(screen.getAllByRole('row')).toHaveLength(21) // the header and 20
    expect(screen.queryByText('team-21')).not.toBeInTheDocument()
    expect(screen.getAllByText('Showing 1 to 20 of 23')).toHaveLength(2)

    await user.click(screen.getAllByRole('button', { name: 'Next page' })[1]) // the bottom one
    expect(await screen.findByText('team-21')).toBeInTheDocument()
    expect(screen.queryByText('team-01')).not.toBeInTheDocument()
    expect(screen.getAllByText('Showing 21 to 23 of 23')).toHaveLength(2)
    for (const next of screen.getAllByRole('button', { name: 'Next page' })) expect(next).toBeDisabled()

    await user.click(screen.getAllByRole('button', { name: 'First page' })[0]) // the top one
    expect(await screen.findByText('team-01')).toBeInTheDocument()
  })

  it('starts again from the first page when the size changes', async () => {
    const many = Array.from({ length: 23 }, (_, i) => binding({ id: i + 1, selector: `team-${String(i + 1).padStart(2, '0')}` }))
    stubFetch({ 'GET /v1/admin/bindings': () => json({ bindings: many }), 'GET /v1/admin/options': () => json(options) })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await screen.findByText('team-01')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('team-21')
    await user.click(screen.getAllByRole('combobox')[0])
    await user.click(await screen.findByRole('option', { name: '50' }))
    expect(await screen.findByText('team-01')).toBeInTheDocument()
    expect(screen.getByText('team-23')).toBeInTheDocument()
    expect(screen.getAllByText('Page 1 of 1')).toHaveLength(2)
  })

  it('says so when there are no bindings, and does not draw an empty table as if it were data', async () => {
    stubFetch({ 'GET /v1/admin/bindings': () => json({ bindings: [] }), 'GET /v1/admin/options': () => json(options) })
    render(<AdminAccess />)
    expect(await screen.findByText('No bindings yet')).toBeInTheDocument()
  })

  it('says what went wrong when the list cannot be read, and offers to try again', async () => {
    stubFetch({
      'GET /v1/admin/bindings': () => new Response('{"error":"could not read the bindings"}', { status: 500 }),
      'GET /v1/admin/options': () => json(options),
    })
    render(<AdminAccess />)
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded')
    expect(screen.getByRole('button', { name: /try again/i })).toBeInTheDocument()
  })

  it('adds a binding with the page\'s CSRF token, then lists again', async () => {
    let listed = 0
    const net = stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: listed++ === 0 ? [] : [binding()] }),
      'GET /v1/admin/options': () => json(options),
      'POST /v1/admin/bindings': () => json({ bindings: [binding()] }, 201),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: /add a binding/i }))
    const dialog = await screen.findByRole('dialog')
    const add = within(dialog).getByRole('button', { name: 'Add' })
    expect(add).toBeDisabled()
    await user.type(within(dialog).getByLabelText(/group name/i), '  eng ')
    expect(add).toBeDisabled() // a selector alone is not enough: no role yet
    await user.click(within(dialog).getByRole('checkbox', { name: 'read' }))
    expect(add).toBeEnabled()
    await user.click(add)

    await waitFor(() => expect(net.of('POST', '/v1/admin/bindings')).toHaveLength(1))
    const post = net.of('POST', '/v1/admin/bindings')[0]
    expect(post.body).toEqual({ provider: 'oidc', kind: 'group', selector: 'eng', roles: ['read'], deny: false })
    expect(post.headers['X-CSRF-Token']).toBe('tok-9')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(await screen.findByText('Grant')).toBeInTheDocument()
  })

  it('sends a deny when the switch is on', async () => {
    const net = stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [] }),
      'GET /v1/admin/options': () => json(options),
      'POST /v1/admin/bindings': () => json({ bindings: [] }, 201),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: /add a binding/i }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText(/group name/i), 'contractors')
    await user.click(within(dialog).getByRole('checkbox', { name: 'write' }))
    await user.click(within(dialog).getByRole('switch'))
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(net.of('POST', '/v1/admin/bindings')).toHaveLength(1))
    expect(net.of('POST', '/v1/admin/bindings')[0].body).toMatchObject({ selector: 'contractors', roles: ['write'], deny: true })
  })

  it('shows the server\'s refusal in the dialog and leaves it open with what was typed', async () => {
    stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [] }),
      'GET /v1/admin/options': () => json(options),
      'POST /v1/admin/bindings': () => json({ error: 'a deny binding may not name "admin"' }, 409),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: /add a binding/i }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText(/group name/i), 'eng')
    await user.click(within(dialog).getByRole('checkbox', { name: 'admin' }))
    await user.click(within(dialog).getByRole('switch'))
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('a deny binding may not name "admin"')
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(within(dialog).getByLabelText(/group name/i)).toHaveValue('eng')
    expect(within(dialog).getByRole('button', { name: 'Add' })).toBeEnabled()
  })

  it('has nothing to add to when no provider is configured, and says so', async () => {
    stubFetch({ 'GET /v1/admin/bindings': () => json({ bindings: [] }), 'GET /v1/admin/options': () => json({ providers: [], roles: ['admin'] }) })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: /add a binding/i }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('alert')).toHaveTextContent('No sign-in provider is configured')
    expect(within(dialog).getByRole('button', { name: 'Add' })).toBeDisabled()
  })

  it('asks before removing, removes the one asked about, and lists again', async () => {
    let listed = 0
    const net = stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: listed++ === 0 ? [binding({ id: 7 }), binding({ id: 8, selector: 'ops' })] : [binding({ id: 8, selector: 'ops' })] }),
      'GET /v1/admin/options': () => json(options),
      'DELETE /v1/admin/bindings/7': () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: 'Remove: Give the group eng on oidc the role read' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/Give the group eng on oidc the role read/)).toBeInTheDocument()
    expect(net.of('DELETE', '/v1/admin')).toHaveLength(0) // nothing is sent until it is confirmed
    await user.click(within(dialog).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(net.of('DELETE', '/v1/admin/bindings/7')).toHaveLength(1))
    expect(net.of('DELETE', '/v1/admin/bindings/7')[0].headers['X-CSRF-Token']).toBe('tok-9')
    await waitFor(() => expect(screen.queryByText('eng')).not.toBeInTheDocument())
    expect(screen.getByText('ops')).toBeInTheDocument()
  })

  // Removing the only binding on the last page leaves that page past the end. The table
  // must show the new last page and not an empty one that says there are rows.
  it('moves back to the last page that still exists when removing a binding empties the page it was on', async () => {
    const make = (n: number) => Array.from({ length: n }, (_, i) => binding({ id: i + 1, selector: `team-${String(i + 1).padStart(2, '0')}` }))
    let listed = 0
    stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: make(listed++ === 0 ? 21 : 20) }),
      'GET /v1/admin/options': () => json(options),
      'DELETE /v1/admin/bindings/21': () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await screen.findByText('team-01')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await user.click(await screen.findByRole('button', { name: /^Remove: .*team-21/ }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    expect(await screen.findByText('team-01')).toBeInTheDocument()
    expect(screen.getAllByText('Showing 1 to 20 of 20')).toHaveLength(2)
    expect(screen.getAllByText('Page 1 of 1')).toHaveLength(2)
  })

  it('shows why a removal was refused, such as taking away your own admin role', async () => {
    stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [binding({ id: 7 })] }),
      'GET /v1/admin/options': () => json(options),
      'DELETE /v1/admin/bindings/7': () => json({ error: 'this would remove your own admin role; ask another administrator' }, 409),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: /^Remove:/ }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Remove' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('this would remove your own admin role')
    expect(screen.getByText('eng')).toBeInTheDocument() // still listed
  })

  it('looks up what someone would hold, sending each group', async () => {
    const net = stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [] }),
      'GET /v1/admin/options': () => json(options),
      'GET /v1/admin/effective?provider=oidc&subject=alice&group=eng&group=ops': () => json({ provider: 'oidc', subject: 'alice', groups: ['eng', 'ops'], roles: ['read', 'write'] }),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.type(await screen.findByLabelText('Name at the provider'), ' alice ')
    await user.type(screen.getByLabelText('Groups'), 'eng, ops eng')
    await user.click(screen.getByRole('button', { name: /check/i }))
    const status = await screen.findByRole('status')
    expect(status).toHaveTextContent('alice on oidc holds read write')
    expect(net.of('GET', '/v1/admin/effective')).toHaveLength(1)
  })

  it('says a person who holds nothing holds nothing', async () => {
    stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [] }),
      'GET /v1/admin/options': () => json(options),
      'GET /v1/admin/effective?provider=oidc&subject=nobody': () => json({ provider: 'oidc', subject: 'nobody', groups: [], roles: [] }),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.type(await screen.findByLabelText('Name at the provider'), 'nobody')
    await user.click(screen.getByRole('button', { name: /check/i }))
    expect(await screen.findByRole('status')).toHaveTextContent('nobody on oidc holds no role.')
  })

  it('shows a refused lookup, and no stale answer beside it', async () => {
    stubFetch({
      'GET /v1/admin/bindings': () => json({ bindings: [] }),
      'GET /v1/admin/options': () => json(options),
      'GET /v1/admin/effective?provider=oidc&subject=a': () => json({ provider: 'oidc', subject: 'a', groups: [], roles: ['read'] }),
      'GET /v1/admin/effective?provider=oidc&subject=b': () => json({ error: 'give provider and subject' }, 400),
    })
    const user = userEvent.setup()
    render(<AdminAccess />)
    const subject = await screen.findByLabelText('Name at the provider')
    await user.type(subject, 'a')
    await user.click(screen.getByRole('button', { name: /check/i }))
    expect(await screen.findByRole('status')).toHaveTextContent('holds read')
    await user.clear(subject)
    await user.type(subject, 'b')
    await user.click(screen.getByRole('button', { name: /check/i }))
    expect(await screen.findByRole('alert')).toHaveTextContent('give provider and subject')
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  // A group may use * and a person may not, so the hint under the field must say the one
  // that is true for the kind chosen. Saying "exact" for a group hides a feature; saying
  // "wildcard" for a person promises one the server does not have.
  it('tells a group name from a person\'s name in the hint under the field', async () => {
    stubFetch({ 'GET /v1/admin/bindings': () => json({ bindings: [] }), 'GET /v1/admin/options': () => json(options) })
    const user = userEvent.setup()
    render(<AdminAccess />)
    await user.click(await screen.findByRole('button', { name: /add a binding/i }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/\* stands for any run of characters, as in eng-\*/)).toBeInTheDocument()
    expect(within(dialog).queryByText(/Matched exactly/)).not.toBeInTheDocument()
    await user.click(within(dialog).getByRole('combobox', { name: 'Applies to' }))
    await user.click(await screen.findByRole('option', { name: 'A person' }))
    expect(await within(dialog).findByText(/Matched exactly\. A person is known by/)).toBeInTheDocument()
    expect(within(dialog).queryByText(/stands for any run/)).not.toBeInTheDocument()
    expect(within(dialog).getByLabelText(/name at the provider/i)).toBeInTheDocument()
  })
})
