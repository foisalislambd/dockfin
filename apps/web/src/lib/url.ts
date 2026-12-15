/**
 * Allow only http(s) URLs in user-controlled hrefs.
 * Rejects whitespace/control/backslash tricks (e.g. "https://\t/evil.com",
 * "https:\\evil.com") that browsers normalize into a different origin than
 * the text suggests, and anything without a host.
 */
export function safeExternalHref(url: string | undefined | null): string | undefined {
  const t = (url || '').trim()
  if (!t) return undefined
  if (/[\s\\\u0000-\u001f\u007f]/.test(t)) return undefined
  let parsed: URL
  try {
    parsed = new URL(t)
  } catch {
    return undefined
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return undefined
  if (!parsed.hostname) return undefined
  return t
}

/**
 * Validate a post-login redirect target. Only same-origin absolute paths are
 * allowed; rejects protocol-relative ("//evil.com"), backslash variants
 * ("/\evil.com" — browsers treat "\" as "/" for special schemes), embedded
 * tab/newline tricks ("/\t/evil.com"), and auth pages (redirect loop).
 */
export function safeInternalRedirect(raw: string | undefined | null): string | undefined {
  const t = (raw || '').trim()
  if (!t.startsWith('/')) return undefined
  if (/[\s\\\u0000-\u001f\u007f]/.test(t)) return undefined
  if (t.startsWith('//')) return undefined
  let parsed: URL
  try {
    parsed = new URL(t, 'http://dockfin.invalid')
  } catch {
    return undefined
  }
  if (parsed.origin !== 'http://dockfin.invalid') return undefined
  const path = parsed.pathname
  if (path === '/login' || path === '/register' || path === '/forgot-password' || path === '/reset-password') {
    return undefined
  }
  return `${parsed.pathname}${parsed.search}${parsed.hash}`
}
