import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { DevicePending } from '@/lib/device'
import Device from './device'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok-9', name: 'ana', provider: 'password', roles: ['insights'], components: ['device', 'insights'] } }))
afterEach(() => vi.unstubAllGlobals())

const pending: DevicePending = {
  user_code: 'BCDF-GHJK',
  client_name: 'nitpick login',
  hostname: 'laptop-01',
  grants: [
    { component: 'insights', role: 'write' },
    { component: 'notary', role: 'provisional' },
  ],
  token_days: 90,
}
const LOOKUP = 'GET /v1/device/pending?user_code=BCDF-GHJK'

function open(at = '/device') {
  return render(
    <MemoryRouter initialEntries={[at]}>
      <Device />
    </MemoryRouter>,
  )
}

describe('the device approval page', () => {
  it('prefills the code from the link the terminal prints and shows who is asking and what they would get', async () => {
    stubFetch({ [LOOKUP]: () => json(pending) })
    const user = userEvent.setup()
    open('/device?code=bcdf-ghjk')
    expect(screen.getByLabelText('Code')).toHaveValue('bcdf-ghjk')
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await screen.findByText(/nitpick login on laptop-01 is asking to sign in/)).toBeInTheDocument()
    expect(screen.getByText(/report review findings/)).toBeInTheDocument()
    expect(screen.getByText(/without clearing or replacing/)).toBeInTheDocument()
    expect(screen.getByText(/last 90 days/)).toBeInTheDocument()
  })

  it('sends the decision with the CSRF token and says to go back to the terminal', async () => {
    const api = stubFetch({
      [LOOKUP]: () => json(pending),
      'POST /v1/device/decision': () => json({ status: 'approved' }),
    })
    const user = userEvent.setup()
    open('/device?code=BCDF-GHJK')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(await screen.findByRole('button', { name: 'Approve' }))

    expect(await screen.findByText('Approved')).toBeInTheDocument()
    expect(screen.getByText(/Go back to the terminal/)).toBeInTheDocument()
    const sent = api.of('POST', '/v1/device/decision')
    expect(sent).toHaveLength(1)
    expect(sent[0].body).toEqual({ user_code: 'BCDF-GHJK', approve: true })
    expect(sent[0].headers['X-CSRF-Token']).toBe('tok-9')
  })

  it('denies without granting anything, and says so', async () => {
    const api = stubFetch({
      [LOOKUP]: () => json(pending),
      'POST /v1/device/decision': () => json({ status: 'denied' }),
    })
    const user = userEvent.setup()
    open('/device?code=BCDF-GHJK')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(await screen.findByRole('button', { name: 'Deny' }))

    expect(await screen.findByText('Denied')).toBeInTheDocument()
    expect(screen.getByText(/Nothing was granted/)).toBeInTheDocument()
    expect(api.of('POST', '/v1/device/decision')[0].body).toEqual({ user_code: 'BCDF-GHJK', approve: false })
  })

  it('does not ask the server about a code that cannot be one, so no wrong guess is spent', async () => {
    const api = stubFetch({})
    const user = userEvent.setup()
    open()
    await user.type(screen.getByLabelText('Code'), 'AEIO-UAEI')
    expect(screen.getByRole('button', { name: 'Continue' })).toBeDisabled()
    expect(screen.getByText(/no vowels/)).toBeInTheDocument()
    expect(api.calls).toHaveLength(0)
  })

  it('tells a person their code is not valid and lets them try again', async () => {
    stubFetch({ [LOOKUP]: () => json({ error: 'unknown_code' }, 404) })
    const user = userEvent.setup()
    open('/device?code=BCDF-GHJK')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/not valid, or it has expired/)
    expect(screen.getByLabelText('Code')).toBeInTheDocument()
  })

  it('says when too many wrong codes have locked the approver out', async () => {
    stubFetch({ [LOOKUP]: () => json({ error: 'slow_down' }, 429) })
    const user = userEvent.setup()
    open('/device?code=BCDF-GHJK')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/fifteen minutes/)
  })

  it('reports a request that was answered by someone else, and does not show it as approved', async () => {
    stubFetch({
      [LOOKUP]: () => json(pending),
      'POST /v1/device/decision': () => json({ error: 'already_decided' }, 409),
    })
    const user = userEvent.setup()
    open('/device?code=BCDF-GHJK')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(await screen.findByRole('button', { name: 'Approve' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/already answered/)
    expect(screen.queryByText('Approved')).not.toBeInTheDocument()
  })
})
