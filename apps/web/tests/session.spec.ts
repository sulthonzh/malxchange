import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as Vue from 'vue'

import { useSession, type MemberSummary } from '../src/composables/useSession'

// useSession (audit issue #115) is a Nuxt composable: useCookie,
// useState, and useRuntimeConfig are Nuxt globals. This spec stubs
// exactly those pieces and drives the real composable — pinning the
// Secure session cookie and the one-fetch member restore after a
// reload.

let cookieOptions: Record<string, unknown> | undefined
let tokenRef: Vue.Ref<string | null>
let memberRef: Vue.Ref<MemberSummary | null>
let fetchMock: ReturnType<typeof vi.fn>

const summary: MemberSummary = {
  id: 'm-1',
  email: 'member@example.com',
  status: 'active',
  createdAt: '2026-10-13T00:00:00+00:00',
}

function installStubs(): void {
  cookieOptions = undefined
  tokenRef = Vue.ref<string | null>(null)
  memberRef = Vue.ref<MemberSummary | null>(null)
  vi.stubGlobal('useCookie', (_name: string, options: Record<string, unknown>) => {
    cookieOptions = options
    return tokenRef
  })
  vi.stubGlobal('useState', () => memberRef)
  vi.stubGlobal('computed', Vue.computed)
  vi.stubGlobal('useRuntimeConfig', () => ({
    public: { apiBaseUrl: 'http://api.test/api' },
    apiBaseUrl: '',
  }))
  fetchMock = vi.fn()
  vi.stubGlobal('fetch', fetchMock)
}

beforeEach(() => {
  vi.unstubAllGlobals()
  installStubs()
})

describe('session cookie', () => {
  it('is Secure, lax, and rooted at /', () => {
    useSession()
    expect(cookieOptions).toMatchObject({ secure: true, sameSite: 'lax', path: '/' })
  })
})

describe('restoreMember', () => {
  it('fetches /uc/me once with the token and fills the summary', async () => {
    tokenRef.value = 'tok-1'
    fetchMock.mockResolvedValue({ ok: true, json: async () => summary })

    const session = useSession()
    await session.restoreMember()

    expect(session.member.value).toEqual(summary)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0] as [string, { headers: Record<string, string> }]
    expect(url).toBe('http://api.test/api/uc/me')
    expect(init.headers['access-auth-token']).toBe('tok-1')

    // The summary is present now: a second call must not fetch again.
    await session.restoreMember()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('does not fetch without a token', async () => {
    const session = useSession()
    await session.restoreMember()
    expect(fetchMock).not.toHaveBeenCalled()
    expect(session.member.value).toBeNull()
  })

  it('keeps the fallback silently when the restore fails', async () => {
    tokenRef.value = 'tok-1'
    fetchMock.mockResolvedValue({ ok: false, json: async () => ({}) })

    const session = useSession()
    await session.restoreMember()
    expect(session.member.value).toBeNull()
  })
})
