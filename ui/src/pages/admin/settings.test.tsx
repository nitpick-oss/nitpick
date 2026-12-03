import { render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { SettingRow } from '@/lib/types'
import AdminSettings from './settings'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

const row = (over: Partial<SettingRow>): SettingRow => ({ key: 'session.idle', kind: 'duration', source: 'default', set: true, secret: false, overridden: false, value: '30m', ...over })

describe('the settings page', () => {
  it('shows each value, where it came from, and a secret only as set', async () => {
    stubFetch({
      'GET /v1/admin/settings': () =>
        json({
          settings: [
            row({}),
            row({ key: 'auth.oidc.client_secret', kind: 'secret', source: 'file', secret: true, value: 'file:/run/secrets/leak' }),
            row({ key: 'auth.oidc.issuer', kind: 'url', source: '', set: false, value: undefined }),
            row({ key: 'auth.oidc.scopes', kind: 'list', source: 'file', overridden: true, value: ['openid', 'email'] }),
          ],
          unknown_stored: ['future.key'],
        }),
    })
    render(<AdminSettings />)
    await screen.findByText('session.idle')
    const rows = screen.getAllByRole('row')
    expect(within(rows[1]).getByText('30m')).toBeInTheDocument()
    expect(within(rows[1]).getByText('the default')).toBeInTheDocument()
    expect(within(rows[2]).getByText('set')).toBeInTheDocument()
    expect(screen.queryByText(/run\/secrets/)).not.toBeInTheDocument()
    expect(within(rows[2]).getByText('the configuration file')).toBeInTheDocument()
    expect(within(rows[3]).getByText('not set')).toBeInTheDocument()
    expect(within(rows[3]).getByText('nothing')).toBeInTheDocument()
    expect(within(rows[4]).getByText('openid, email')).toBeInTheDocument()
    expect(within(rows[4]).getByText(/hides a different value/)).toBeInTheDocument()
    expect(screen.getByText(/future\.key/)).toBeInTheDocument()
  })

  it('says so when the server was started without settings', async () => {
    stubFetch({ 'GET /v1/admin/settings': () => json({ error: 'this server was started without settings' }, 404) })
    render(<AdminSettings />)
    expect(await screen.findByText(/started without settings/)).toBeInTheDocument()
  })
})
