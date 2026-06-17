// Mask an API key for display: keep a small prefix/suffix and replace the middle with `*`.
export function maskApiKey(key: string): string {
  const trimmed = key.trim()
  if (!trimmed) return ''
  if (trimmed.length <= 4) return '*'.repeat(trimmed.length)
  if (trimmed.length <= 12) return `${trimmed.slice(0, 4)}${'*'.repeat(trimmed.length - 4)}`
  return `${trimmed.slice(0, 6)}${'*'.repeat(trimmed.length - 10)}${trimmed.slice(-4)}`
}
