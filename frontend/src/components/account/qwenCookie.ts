export const QWEN_WEB_BASE_URL = 'https://chat.qwen.ai'
export const QWEN_WEB_DEFAULT_CHAT_MODE = 'normal'
export const QWEN_WEB_DEFAULT_CHAT_TYPE = 't2t'
export const QWEN_COOKIE_JSON_PLACEHOLDER =
  '[{"name":"...","value":"...","domain":".qwen.ai","path":"/"}]'

export interface QwenCookieEntry {
  name: string
  value: string
  domain?: string
  path?: string
}

export interface ParsedQwenCookieInput {
  cookies: QwenCookieEntry[]
  source: 'json' | 'raw'
}

function getCookieDomain(baseUrl: string): string {
  try {
    return new URL(baseUrl || QWEN_WEB_BASE_URL).hostname || 'chat.qwen.ai'
  } catch {
    return 'chat.qwen.ai'
  }
}

function normalizeCookieEntry(value: unknown, defaultDomain: string): QwenCookieEntry | null {
  if (!value || typeof value !== 'object') return null
  const item = value as Record<string, unknown>
  const name = typeof item.name === 'string' ? item.name.trim() : ''
  const cookieValue = typeof item.value === 'string' ? item.value : ''
  if (!name || !cookieValue) return null

  const entry: QwenCookieEntry = {
    name,
    value: cookieValue,
    domain: typeof item.domain === 'string' && item.domain.trim() ? item.domain.trim() : defaultDomain,
    path: typeof item.path === 'string' && item.path.trim() ? item.path.trim() : '/'
  }
  return entry
}

function parseRawCookieString(input: string, defaultDomain: string): QwenCookieEntry[] {
  const cookies: QwenCookieEntry[] = []
  for (const part of input.split(';')) {
    const segment = part.trim()
    if (!segment) continue

    const separatorIndex = segment.indexOf('=')
    if (separatorIndex <= 0) continue

    const name = segment.slice(0, separatorIndex).trim()
    const value = segment.slice(separatorIndex + 1).trim()
    if (!name || !value) continue

    cookies.push({
      name,
      value,
      domain: defaultDomain,
      path: '/'
    })
  }
  return cookies
}

export function parseQwenCookieInput(input: string, baseUrl = QWEN_WEB_BASE_URL): ParsedQwenCookieInput | null {
  const raw = input.trim()
  if (!raw) return null
  const defaultDomain = getCookieDomain(baseUrl)

  try {
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) {
      return null
    }
    const cookies = parsed
      .map((item) => normalizeCookieEntry(item, defaultDomain))
      .filter((item): item is QwenCookieEntry => item !== null)
    if (cookies.length === 0) return null
    return { cookies, source: 'json' }
  } catch {
    const cookies = parseRawCookieString(raw, defaultDomain)
    if (cookies.length === 0) return null
    return { cookies, source: 'raw' }
  }
}

export function buildQwenWebExtra(): Record<string, unknown> {
  return {
    alibaba_account_type: 'qwen_web',
    impersonate: 'chrome'
  }
}
