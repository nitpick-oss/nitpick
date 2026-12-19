import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import Relationships from './relationships'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
afterEach(() => vi.unstubAllGlobals())

describe('relationships page', () => {
  it('shows connected repository nodes and dependency edges', async () => {
    stubFetch({
      'GET /v1/insights/relationships': () =>
        json({
          nodes: [
            { repo: 'acme/web', inbound: 0, outbound: 1 },
            { repo: 'acme/sdk', inbound: 1, outbound: 0 },
          ],
          edges: [
            {
              source_repo: 'acme/web',
              target_repo: 'acme/sdk',
              kind: 'package_dependency',
              ecosystem: 'go',
              package: 'github.com/acme/sdk',
              version: 'v1.2.0',
              updated_at: '2026-12-19T10:00:00Z',
            },
          ],
        }),
    })
    render(
      <MemoryRouter initialEntries={['/insights/relationships']}>
        <Relationships />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Repository relationships' })
    expect(within(table).getByText('github.com/acme/sdk@v1.2.0')).toBeInTheDocument()
    expect(screen.getByText('Connected repositories (2)')).toBeInTheDocument()
  })
})
