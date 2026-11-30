import { afterEach, describe as suite, expect, it, vi } from 'vitest'
import { ApiError, describe, getJSON, query, sendJSON } from './api'

vi.mock('./session', () => ({ session: { csrf: 'tok-123' } }))

afterEach(() => vi.unstubAllGlobals())

suite('query', () => {
  it('keeps what is set and leaves out what is empty, so a cleared filter is not sent', () => {
    expect(query({ days: 30, repo: '', q: undefined, sort: 'at', page: 0, nothing: null })).toBe('?days=30&sort=at&page=0')
    expect(query({})).toBe('')
  })

  it('escapes what the reader typed', () => {
    expect(query({ q: 'a&b=c d' })).toBe('?q=a%26b%3Dc+d')
  })
})

suite('getJSON', () => {
  const reply = (status: number, body: string) => vi.fn().mockResolvedValue(new Response(body, { status }))

  it('sends the session cookie and asks for JSON', async () => {
    const f = reply(200, '{"ok":true}')
    vi.stubGlobal('fetch', f)
    expect(await getJSON('/v1/x', { days: 7 })).toEqual({ ok: true })
    expect(f).toHaveBeenCalledWith('/v1/x?days=7', expect.objectContaining({ credentials: 'same-origin', headers: { Accept: 'application/json' } }))
  })

  it('sends a person whose session ended to sign in again, and back to where they were', async () => {
    const assign = vi.fn()
    vi.stubGlobal('location', { assign, pathname: '/ui/insights/findings', search: '?days=7' })
    vi.stubGlobal('fetch', reply(401, 'sign in'))
    await expect(getJSON('/v1/x')).rejects.toBeInstanceOf(ApiError)
    expect(assign).toHaveBeenCalledWith('/auth/login?next=%2Fui%2Finsights%2Ffindings%3Fdays%3D7')
  })

  it('carries the status and the server text of a refusal', async () => {
    vi.stubGlobal('fetch', reply(400, 'days must be a whole number from 1 to 365\n'))
    await expect(getJSON('/v1/x')).rejects.toMatchObject({ status: 400, message: 'days must be a whole number from 1 to 365' })
  })

  it('does not turn a failed answer into data', async () => {
    vi.stubGlobal('fetch', reply(500, 'boom'))
    await expect(getJSON('/v1/x')).rejects.toMatchObject({ status: 500 })
  })
})

suite('describe', () => {
  it('says what a person can act on and keeps the server fault to itself', () => {
    expect(describe(new ApiError(403, 'only the authoritative role'))).toMatch(/role/)
    expect(describe(new ApiError(500, 'open /var/secret/dir: boom'))).not.toMatch(/secret/)
    expect(describe(new ApiError(400, 'page_size must be 1 to 100'))).toBe('page_size must be 1 to 100')
    expect(describe(new TypeError('network'))).toMatch(/could not be loaded/)
  })
})

suite('what the server said was wrong', () => {
  const reply = (status: number, body: string) => vi.fn().mockResolvedValue(new Response(body, { status }))

  it('reads the message out of an admin route\'s JSON error', async () => {
    vi.stubGlobal('fetch', reply(409, '{"error":"this would remove your own admin role; ask another administrator"}\n'))
    await expect(getJSON('/v1/admin/x')).rejects.toMatchObject({ status: 409, message: 'this would remove your own admin role; ask another administrator' })
  })

  it('keeps plain text that is not JSON, and JSON that has no error to read', async () => {
    vi.stubGlobal('fetch', reply(400, 'not json at all'))
    await expect(getJSON('/v1/x')).rejects.toMatchObject({ message: 'not json at all' })
    vi.stubGlobal('fetch', reply(400, '{"detail":"x"}'))
    await expect(getJSON('/v1/x')).rejects.toMatchObject({ message: '{"detail":"x"}' })
  })

  it('falls back to the status text when the body is empty', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('', { status: 404, statusText: 'Not Found' })))
    await expect(getJSON('/v1/x')).rejects.toMatchObject({ status: 404, message: 'Not Found' })
  })
})

suite('sendJSON', () => {
  const reply = (status: number, body: string) => vi.fn().mockResolvedValue(new Response(body || null, { status }))

  it('sends the CSRF token the page was given, the session cookie and the body as JSON', async () => {
    const f = reply(201, '{"bindings":[]}')
    vi.stubGlobal('fetch', f)
    expect(await sendJSON('POST', '/v1/admin/bindings', { a: 1 })).toEqual({ bindings: [] })
    expect(f).toHaveBeenCalledWith('/v1/admin/bindings', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { Accept: 'application/json', 'X-CSRF-Token': 'tok-123', 'Content-Type': 'application/json' },
      body: '{"a":1}',
    })
  })

  it('sends no body and no content type for a delete, and returns nothing for a 204', async () => {
    const f = reply(204, '')
    vi.stubGlobal('fetch', f)
    expect(await sendJSON('DELETE', '/v1/admin/bindings/3')).toBeUndefined()
    const init = f.mock.calls[0][1] as RequestInit
    expect(init.body).toBeUndefined()
    expect(init.headers).toEqual({ Accept: 'application/json', 'X-CSRF-Token': 'tok-123' })
  })

  it('throws the server\'s refusal, and never reads a refused answer as data', async () => {
    vi.stubGlobal('fetch', reply(400, '{"error":"give 1 to 20 roles"}'))
    await expect(sendJSON('POST', '/v1/admin/bindings', {})).rejects.toMatchObject({ status: 400, message: 'give 1 to 20 roles' })
  })

  it('sends a person whose session ended to sign in again', async () => {
    const assign = vi.fn()
    vi.stubGlobal('location', { assign, pathname: '/ui/admin/access', search: '' })
    vi.stubGlobal('fetch', reply(401, 'sign in'))
    await expect(sendJSON('POST', '/v1/admin/bindings', {})).rejects.toBeInstanceOf(ApiError)
    expect(assign).toHaveBeenCalledWith('/auth/login?next=%2Fui%2Fadmin%2Faccess')
  })
})
