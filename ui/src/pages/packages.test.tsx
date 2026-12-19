import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import Packages from './packages'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
afterEach(() => vi.unstubAllGlobals())

describe('packages page', () => {
  it('renders reported packages with ecosystem, version, and direct badge', async () => {
    stubFetch({
      'GET /v1/insights/packages?page=1&page_size=25': () =>
        json({
          items: [
            {
              repo: 'acme/api',
              ecosystem: 'go',
              name: 'github.com/acme/sdk',
              version: 'v1.4.0',
              manifest_path: 'go.mod',
              direct: true,
              updated_at: '2026-12-19T10:00:00Z',
            },
          ],
          total: 1,
          page: 1,
          page_size: 25,
          pages: 1,
          ecosystems: ['go'],
          repos: ['acme/api'],
        }),
    })
    render(
      <MemoryRouter initialEntries={['/insights/packages']}>
        <Packages />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Repository packages' })
    expect(within(table).getByText('github.com/acme/sdk')).toBeInTheDocument()
    expect(within(table).getByText('v1.4.0')).toBeInTheDocument()
    expect(within(table).getByText('direct')).toBeInTheDocument()
  })
})
