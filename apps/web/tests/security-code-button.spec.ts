// @vitest-environment jsdom
import { flushPromises } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as Vue from 'vue'

import { mountPage, stubNuxtGlobals } from './helpers/nuxtStubs'
import SecurityCodeButton from '../src/components/SecurityCodeButton.vue'
import Security from '../src/pages/uc/index.vue'

// SecurityCodeButton failure semantics (audit issue #116): a rejected
// code request must NOT announce success. The button emits a distinct
// 'failed' carrying the server's sentence and starts no cooldown; the
// security page renders that sentence in the form's error slot.

const collaborators = vi.hoisted(() => ({
  apiFetch: vi.fn(),
  setSession: vi.fn(),
}))

const CAP_MESSAGE = 'Too many verification codes were requested today. Try again tomorrow.'

describe('SecurityCodeButton', () => {
  beforeEach(() => {
    collaborators.apiFetch.mockReset()
    stubNuxtGlobals(Vue, {
      useApi: () => ({ apiFetch: collaborators.apiFetch }),
    })
  })

  it('emits failed with the server sentence — never sent — on a rejected request', async () => {
    collaborators.apiFetch.mockRejectedValue(new Error(CAP_MESSAGE))
    const wrapper = mountPage(SecurityCodeButton, {
      props: { action: '/uc/password/change/code' },
    })

    await wrapper.find('button').trigger('click')
    await flushPromises()

    expect(wrapper.emitted('sent')).toBeUndefined()
    expect(wrapper.emitted('failed')).toEqual([[CAP_MESSAGE]])
    // No cooldown was started: the member can retry at once.
    expect(wrapper.find('button').text()).toContain('Send code')
  })

  it('emits sent and starts the cooldown on success', async () => {
    collaborators.apiFetch.mockResolvedValue({ status: 'code sent' })
    const wrapper = mountPage(SecurityCodeButton, {
      props: { action: '/uc/password/change/code' },
    })

    await wrapper.find('button').trigger('click')
    await flushPromises()

    expect(wrapper.emitted('sent')).toEqual([[]])
    expect(wrapper.emitted('failed')).toBeUndefined()
    expect(wrapper.find('button').text()).toContain('Resend in')
  })
})

describe('security page code failure', () => {
  beforeEach(() => {
    collaborators.apiFetch.mockReset()
    collaborators.setSession.mockReset()
    stubNuxtGlobals(Vue, {
      useApi: () => ({ apiFetch: collaborators.apiFetch }),
      useSession: () => ({ setSession: collaborators.setSession, loggedIn: { value: true } }),
    })
    collaborators.apiFetch.mockImplementation((path: string) => {
      if (path === '/uc/security') {
        return Promise.resolve({ email: 'member@example.com', phone: '', authenticatorBound: false, kycStatus: 'unverified' })
      }
      if (path === '/uc/sessions') {
        return Promise.resolve([])
      }
      if (path === '/uc/password/change/code') {
        return Promise.reject(new Error(CAP_MESSAGE))
      }
      return Promise.reject(new Error(`unexpected ${path}`))
    })
  })

  it('renders the server error and no success copy when the code request fails', async () => {
    // Nuxt auto-registers src/components; plain vitest does not, so
    // the real button is registered explicitly for this mount.
    const wrapper = mountPage(Security, {
      global: { components: { SecurityCodeButton } },
    })
    await flushPromises()
    await Vue.nextTick()

    const codeButtons = wrapper.findAll('button').filter((b) => b.text() === 'Send code')
    expect(codeButtons.length).toBeGreaterThan(0)
    await codeButtons[0].trigger('click')
    await flushPromises()
    await Vue.nextTick()

    expect(wrapper.text()).toContain(CAP_MESSAGE)
    expect(wrapper.text()).not.toContain('The code was sent to your email.')
  })
})
