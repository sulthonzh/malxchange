// @vitest-environment jsdom
import { flushPromises } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as Vue from 'vue'

import { mountPage, stubNuxtGlobals } from './helpers/nuxtStubs'
import SiteHeader from '../src/components/SiteHeader.vue'
import { useSession, type MemberSummary } from '../src/composables/useSession'

// Hydration after a reload (audit issue #115): the token cookie
// survives, the member summary does not. The header must restore it
// with one /uc/me fetch and show the member's email — not the generic
// 'Member' fallback. The REAL useSession composable is wired in; only
// its Nuxt globals and fetch are stubbed.

let tokenRef: Vue.Ref<string | null>
let memberRef: Vue.Ref<MemberSummary | null>
let fetchMock: ReturnType<typeof vi.fn>

beforeEach(() => {
  vi.unstubAllGlobals()
  tokenRef = Vue.ref<string | null>('tok-1')
  memberRef = Vue.ref<MemberSummary | null>(null)
  vi.stubGlobal('useCookie', () => tokenRef)
  vi.stubGlobal('useState', () => memberRef)
  vi.stubGlobal('useRuntimeConfig', () => ({
    public: { apiBaseUrl: 'http://api.test/api' },
    apiBaseUrl: '',
  }))
  fetchMock = vi.fn().mockResolvedValue({
    ok: true,
    json: async () => ({
      id: 'm-1',
      email: 'member@example.com',
      status: 'active',
      createdAt: '2026-10-13T00:00:00+00:00',
    }),
  })
  vi.stubGlobal('fetch', fetchMock)
  stubNuxtGlobals(Vue, {
    useSession,
    useApi: () => ({ apiFetch: vi.fn(), apiBaseUrl: 'http://api.test/api' }),
  })
})

describe('site header after reload', () => {
  it('shows the member email restored from /uc/me', async () => {
    const wrapper = mountPage(SiteHeader)
    await flushPromises()
    await Vue.nextTick()

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(wrapper.find('.member-trigger').text()).toContain('member@example.com')
  })
})
