import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import { asSession } from '@/test/session'

afterEach(() => vi.unstubAllGlobals())

async function open(path: string, roles: string[], components: string[]) {
  const { App } = await asSession(roles, components, () => import('./app'))
  return render(
    <MemoryRouter initialEntries={[path]}>
      <App />
    </MemoryRouter>,
  )
}

const admin = () =>
  stubFetch({
    'GET /v1/admin/bindings': () => json({ bindings: [] }),
    'GET /v1/admin/options': () => json({ providers: ['oidc'], roles: ['admin'] }),
    'GET /v1/admin/audit?limit=50': () => json({ events: [], next: 0 }),
  })

describe('the admin pages', () => {
  it('open for an account with the admin role on a server that has the access component', async () => {
    admin()
    await open('/admin/access', ['admin'], ['access'])
    expect(await screen.findByRole('heading', { name: 'Access' })).toBeInTheDocument()
  })

  it('send /admin to the access page', async () => {
    admin()
    await open('/admin', ['admin'], ['access'])
    expect(await screen.findByRole('heading', { name: 'Access' })).toBeInTheDocument()
  })

  it('are not routed for an account without the admin role, which sees nothing at that address', async () => {
    const net = admin()
    await open('/admin/access', ['insights'], ['insights', 'access'])
    expect(await screen.findByText('There is nothing at this address')).toBeInTheDocument()
    expect(net.calls).toHaveLength(0) // the page never loaded, so it asked for nothing
  })

  it('are not routed when the server has no access component, even for the admin role', async () => {
    const net = admin()
    await open('/admin/audit', ['admin'], ['notary'])
    expect(await screen.findByText('There is nothing at this address')).toBeInTheDocument()
    expect(net.calls).toHaveLength(0)
  })

  it('appear in the sidebar under Administration for an administrator, and nowhere else', async () => {
    admin()
    const { unmount } = await open('/admin/access', ['admin'], ['access'])
    expect(await screen.findByText('Administration')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Audit log' })).toHaveAttribute('href', '/admin/audit')
    unmount()
    await open('/', ['insights'], ['insights', 'access'])
    await screen.findAllByText('Insights')
    expect(screen.queryByText('Administration')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Audit log' })).not.toBeInTheDocument()
  })
})
