import { afterEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'

const { checkMixedChannelRiskMock, createAccountMock } = vi.hoisted(() => ({
  checkMixedChannelRiskMock: vi.fn(),
  createAccountMock: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    isSimpleMode: true
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: createAccountMock,
      checkMixedChannelRisk: checkMixedChannelRiskMock,
      generateAuthUrl: vi.fn(),
      exchangeCode: vi.fn(),
      refreshOpenAIToken: vi.fn()
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: {
      list: vi.fn().mockResolvedValue([])
    },
    gemini: {
      generateAuthUrl: vi.fn(),
      exchangeCode: vi.fn(),
      getCapabilities: vi.fn().mockResolvedValue({ ai_studio_oauth_enabled: false })
    },
    antigravity: {
      generateAuthUrl: vi.fn(),
      exchangeCode: vi.fn(),
      refreshAntigravityToken: vi.fn()
    }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue([])
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

import CreateAccountModal from '../CreateAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: {
    show: {
      type: Boolean,
      default: false
    }
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

function mountModal() {
  return mount(CreateAccountModal, {
    props: {
      show: true,
      proxies: [],
      groups: []
    },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        ConfirmDialog: true,
        Select: true,
        Icon: true,
        ProxySelector: true,
        ProxyAdBanner: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        QuotaLimitCard: true,
        OAuthAuthorizationFlow: true
      }
    }
  })
}

describe('CreateAccountModal', () => {
  afterEach(() => {
    document.body.innerHTML = ''
    document.body.classList.remove('modal-open')
  })

  it('switches to Alibaba without entering OAuth step', async () => {
    const wrapper = mountModal()

    const alibabaButton = wrapper.findAll('button').find((button) => button.text().includes('Alibaba'))
    expect(alibabaButton).toBeTruthy()

    await alibabaButton!.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.alibaba.qwenWebTitle')
    expect(wrapper.text()).toContain('admin.accounts.alibaba.cookiesJson')
    expect(wrapper.text()).not.toContain('admin.accounts.oauth.authMethod')
  })

  it('creates Alibaba Qwen Web account with model mapping and no default model', async () => {
    createAccountMock.mockResolvedValueOnce({})
    const wrapper = mountModal()

    const alibabaButton = wrapper.findAll('button').find((button) => button.text().includes('Alibaba'))
    expect(alibabaButton).toBeTruthy()
    await alibabaButton!.trigger('click')
    await flushPromises()

    await wrapper.find('input[data-tour="account-form-name"]').setValue('qwen-web')
    const textarea = wrapper.find('textarea[required]')
    await textarea.setValue('token=secret; other=value')
    await wrapper.find('form#create-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(createAccountMock).toHaveBeenCalledTimes(1)
    const payload = createAccountMock.mock.calls[0]?.[0]
    expect(payload.platform).toBe('alibaba')
    expect(payload.type).toBe('cookie')
    expect(payload.credentials.model_mapping).toMatchObject({
      'qwen3.6-plus': 'qwen3.6-plus',
      'qwen-plus': 'qwen-plus'
    })
    expect(payload.extra).toMatchObject({
      alibaba_account_type: 'qwen_web',
      impersonate: 'chrome'
    })
    expect(payload.extra.default_model).toBeUndefined()
    expect(payload.extra.chat_mode).toBeUndefined()
    expect(payload.extra.chat_type).toBeUndefined()
  })

  it('keeps the real dialog open when switching to Alibaba', async () => {
    const wrapper = mount(CreateAccountModal, {
      props: {
        show: true,
        proxies: [],
        groups: []
      },
      attachTo: document.body,
      global: {
        stubs: {
          ConfirmDialog: true,
          Select: true,
          Icon: true,
          ProxySelector: true,
          ProxyAdBanner: true,
          GroupSelector: true,
          ModelWhitelistSelector: true,
          QuotaLimitCard: true,
          OAuthAuthorizationFlow: true
        }
      }
    })

    expect(document.body.classList.contains('modal-open')).toBe(true)

    const alibabaButton = Array.from(document.body.querySelectorAll('button')).find((button) =>
      button.textContent?.includes('Alibaba')
    )
    expect(alibabaButton).toBeTruthy()

    alibabaButton!.click()
    await flushPromises()

    expect(wrapper.emitted('close')).toBeUndefined()
    expect(document.body.textContent).toContain('admin.accounts.alibaba.qwenWebTitle')
    expect(document.body.textContent).toContain('admin.accounts.alibaba.cookiesJson')
    expect(document.body.classList.contains('modal-open')).toBe(true)

    wrapper.unmount()
  })
})
