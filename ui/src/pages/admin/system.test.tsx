import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { SystemInfo } from '@/lib/types'
import AdminSystem, { summaryOf, uptimeOf } from './system'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

const info = (over: Partial<SystemInfo> = {}): SystemInfo => ({
  version: '3.7.0', commit: '9de9f72c1a4b8e7d6f5a4b3c2d1e0f9a8b7c6d5e', go_version: 'go1.27.0', platform: 'linux/amd64', stamped: true,
  components: ['access', 'gateway'], providers: ['github'], database: 'postgres', started: '2026-12-12T10:00:00Z', uptime_seconds: 3 * 3600 + 5 * 60,
  limits: { read: '2m0s', write: '2m0s' }, ...over,
})

describe('how long a server has been up', () => {
  it.each([
    [5, '5s'],
    [59, '59s'],
    [60, '1m'],
    [3599, '59m'],
    [3600, '1h 0m'],
    [3 * 3600 + 5 * 60, '3h 5m'],
    [86400, '1d 0h'],
    [2 * 86400 + 7 * 3600, '2d 7h'],
  ])('says %i seconds as %s', (seconds, want) => {
    expect(uptimeOf(seconds)).toBe(want)
  })
})

describe('the system page', () => {
  it('shows the version and commit, what it was built with, how long it has run, and what it hosts', async () => {
    stubFetch({ 'GET /v1/admin/system': () => json(info()) })
    render(<AdminSystem />)
    expect(await screen.findByText('3.7.0')).toBeInTheDocument()
    expect(screen.getByText('release')).toBeInTheDocument()
    expect(screen.getByText('9de9f72c1a4b8e7d6f5a4b3c2d1e0f9a8b7c6d5e')).toBeInTheDocument()
    expect(screen.getByText(/go1\.27\.0 on linux\/amd64/)).toBeInTheDocument()
    expect(screen.getByText(/3h 5m/)).toBeInTheDocument()
    expect(screen.getByText('postgres')).toBeInTheDocument()
    expect(screen.getByText('gateway')).toBeInTheDocument()
    expect(screen.getByText('github')).toBeInTheDocument()
    expect(screen.queryByText('This build was not given a version')).not.toBeInTheDocument()
  })

  it('warns when the build was not given a version, so a development server is not mistaken for a release', async () => {
    stubFetch({ 'GET /v1/admin/system': () => json(info({ version: 'dev', commit: 'unknown', stamped: false })) })
    render(<AdminSystem />)
    expect(await screen.findByText('This build was not given a version')).toBeInTheDocument()
    expect(screen.getByText('development')).toBeInTheDocument()
    expect(screen.getByText('not recorded')).toBeInTheDocument()
    expect(screen.queryByText('release')).not.toBeInTheDocument()
  })

  it('says none for a server that hosts nothing and has no sign-in, rather than showing blanks', async () => {
    stubFetch({ 'GET /v1/admin/system': () => json(info({ components: [], providers: [] })) })
    render(<AdminSystem />)
    await screen.findByText('3.7.0')
    expect(screen.getAllByText('none')).toHaveLength(2)
  })

  it('shows the connection limits and why they matter to a proxy in front', async () => {
    stubFetch({ 'GET /v1/admin/system': () => json(info({ limits: { read: '2m0s', write: '2m0s', idle: '1m0s' } })) })
    render(<AdminSystem />)
    await screen.findByText('3.7.0')
    expect(screen.getByText('idle')).toBeInTheDocument()
    expect(screen.getByText('1m0s')).toBeInTheDocument()
    expect(screen.getByText(/proxy in front of this server needs a timeout/)).toBeInTheDocument()
  })

  it('says the server could not answer, and tries again when asked', async () => {
    let calls = 0
    stubFetch({ 'GET /v1/admin/system': () => (++calls === 1 ? json({ error: 'no' }, 500) : json(info())) })
    const user = userEvent.setup()
    render(<AdminSystem />)
    await user.click(await screen.findByRole('button', { name: /try again|retry/i }))
    expect(await screen.findByText('3.7.0')).toBeInTheDocument()
    expect(calls).toBe(2)
  })

  it('copies a one-line summary with the version, the short commit, the build and the components', async () => {
    stubFetch({ 'GET /v1/admin/system': () => json(info()) })
    const user = userEvent.setup()
    const write = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true })
    render(<AdminSystem />)
    await user.click(await screen.findByRole('button', { name: /copy a summary/i }))
    await waitFor(() => expect(write).toHaveBeenCalledTimes(1))
    expect(write).toHaveBeenCalledWith('nitpick-server 3.7.0 (9de9f72c1a4b) go1.27.0 linux/amd64, postgres, components: access gateway')
    expect(await screen.findByRole('button', { name: /copied/i })).toBeInTheDocument()
  })
})

describe('the summary line', () => {
  it('names the short commit and says none for a server with no components', () => {
    expect(summaryOf(info({ components: [] }))).toBe('nitpick-server 3.7.0 (9de9f72c1a4b) go1.27.0 linux/amd64, postgres, components: none')
  })
})
