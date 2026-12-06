import { describe, expect, it } from 'vitest'
import { ApiError } from '@/lib/api'
import { describeGrant, deviceMessage, readCode } from './device'

describe('readCode', () => {
  it('reads a code as typed, in any case, with or without the hyphen or spaces', () => {
    for (const typed of ['bcdf-ghjk', 'BCDFGHJK', ' bcdf ghjk ', 'BcDf-GhJk']) expect(readCode(typed)).toBe('BCDF-GHJK')
  })

  it('refuses what cannot be a code, so the server is not asked', () => {
    for (const typed of ['', 'BCDF-GHJ', 'BCDF-GHJKL', 'AEIO-UAEI', '0123-4567', 'BCDF-GHJ!', 'not a code']) expect(readCode(typed)).toBeNull()
  })
})

describe('describeGrant', () => {
  it('says in words what each token lets a machine do', () => {
    expect(describeGrant({ component: 'insights', role: 'write' })).toMatch(/report review findings/)
    expect(describeGrant({ component: 'notary', role: 'provisional' })).toMatch(/without clearing or replacing/)
  })

  it('names a grant it has no sentence for, rather than hiding it', () => {
    expect(describeGrant({ component: 'scim', role: 'admin' })).toBe('use scim as admin')
  })
})

describe('deviceMessage', () => {
  it('turns the server codes into sentences a person can act on', () => {
    expect(deviceMessage(new ApiError(404, 'unknown_code'))).toMatch(/not valid, or it has expired/)
    expect(deviceMessage(new ApiError(429, 'slow_down'))).toMatch(/fifteen minutes/)
    expect(deviceMessage(new ApiError(409, 'already_decided'))).toMatch(/already answered/)
  })

  it('does not show a store fault as the person\'s mistake', () => {
    expect(deviceMessage(new ApiError(500, 'server_error'))).toMatch(/could not answer/)
    expect(deviceMessage(new ApiError(403, 'forbidden'))).toMatch(/does not hold the role/)
    expect(deviceMessage(new TypeError('x'))).toMatch(/could not reach/)
  })
})
