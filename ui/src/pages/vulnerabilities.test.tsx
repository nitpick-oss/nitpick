import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import Vulnerabilities from './vulnerabilities'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
afterEach(() => vi.unstubAllGlobals())

describe('vulnerabilities page', () => {
  it('links https advisories safely and refuses non-http schemes', async () => {
    stubFetch({
      'GET /v1/insights/vulnerabilities?page=1&page_size=25': () =>
        json({
          items: [
            {
              repo: 'acme/api',
              advisory_id: 'GHSA-1111',
              package: 'lodash',
              ecosystem: 'npm',
              version: '4.17.20',
              fixed_version: '4.17.21',
              severity: 'critical',
              title: 'Prototype pollution',
              url: 'https://github.com/advisories/GHSA-1111',
              updated_at: '2026-12-19T10:00:00Z',
            },
            {
              repo: 'acme/api',
              advisory_id: 'CVE-2026-9999',
              package: 'sdk',
              ecosystem: 'go',
              version: 'v1.0.0',
              severity: 'warning',
              title: 'Unsafe link test',
              url: 'javascript:alert(1)',
              updated_at: '2026-12-19T10:00:00Z',
            },
          ],
          total: 2,
          page: 1,
          page_size: 25,
          pages: 1,
          by_severity: { critical: 1, warning: 1 },
          repos: ['acme/api'],
        }),
    })
    render(
      <MemoryRouter initialEntries={['/insights/vulnerabilities']}>
        <Vulnerabilities />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Repository vulnerabilities' })
    const safeLink = within(table).getByRole('link', { name: /GHSA-1111/ })
    expect(safeLink).toHaveAttribute('href', 'https://github.com/advisories/GHSA-1111')
    expect(safeLink).toHaveAttribute('rel', 'noopener noreferrer')
    expect(within(table).getByText('CVE-2026-9999')).toBeInTheDocument()
    expect(within(table).queryByRole('link', { name: /CVE-2026-9999/ })).not.toBeInTheDocument()
  })
})
