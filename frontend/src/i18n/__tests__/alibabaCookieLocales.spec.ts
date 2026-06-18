import { describe, expect, it } from 'vitest'

import en from '../locales/en'
import zh from '../locales/zh'

describe('Alibaba account cookie locale messages', () => {
  const locales = [
    { name: 'zh', messages: zh.admin.accounts.alibaba },
    { name: 'en', messages: en.admin.accounts.alibaba }
  ] as const

  for (const { name, messages } of locales) {
    it(`keeps cookie placeholder messages parser-safe for ${name}`, () => {
      expect(messages.cookiesPlaceholder).toContain('cookies.json')
      expect(messages.cookiesPlaceholder).not.toMatch(/[{}]/)
      expect(messages.cookiesEditPlaceholder).not.toMatch(/[{}]/)
    })
  }
})
