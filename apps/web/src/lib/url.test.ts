import assert from 'node:assert/strict'
import { test } from 'node:test'
import { safeExternalHref, safeInternalRedirect } from './url.ts'
import { isSecretEnv, isSecretEnvKey, isSecretEnvValue } from './secrets.ts'
import { appendLogLines, cleanLogLine } from './logs.ts'

test('safeExternalHref allows plain http(s) and rejects scheme tricks', () => {
  assert.equal(safeExternalHref('https://example.com/a?b=1'), 'https://example.com/a?b=1')
  assert.equal(safeExternalHref('http://localhost:3000'), 'http://localhost:3000')
  assert.equal(safeExternalHref('javascript:alert(1)'), undefined)
  assert.equal(safeExternalHref('data:text/html,<script>1</script>'), undefined)
  assert.equal(safeExternalHref('//evil.com'), undefined)
  assert.equal(safeExternalHref('https:\\\\evil.com'), undefined)
  assert.equal(safeExternalHref('https://\t/evil.com'), undefined)
  assert.equal(safeExternalHref('https://exa mple.com'), undefined)
  assert.equal(safeExternalHref('https://'), undefined)
  assert.equal(safeExternalHref(''), undefined)
  assert.equal(safeExternalHref(null), undefined)
})

test('safeInternalRedirect only allows same-origin paths', () => {
  assert.equal(safeInternalRedirect('/dashboard'), '/dashboard')
  assert.equal(safeInternalRedirect('/invite?token=abc'), '/invite?token=abc')
  assert.equal(safeInternalRedirect('//evil.com'), undefined)
  assert.equal(safeInternalRedirect('/\\evil.com'), undefined)
  assert.equal(safeInternalRedirect('/\t/evil.com'), undefined)
  assert.equal(safeInternalRedirect('https://evil.com'), undefined)
  assert.equal(safeInternalRedirect('javascript:alert(1)'), undefined)
  assert.equal(safeInternalRedirect('/login?redirect=/dashboard'), undefined)
  assert.equal(safeInternalRedirect(''), undefined)
})

test('secret env detection covers connection strings and key names', () => {
  assert.equal(isSecretEnvKey('DATABASE_URL'), true)
  assert.equal(isSecretEnvKey('ENCRYPTION_KEY'), true)
  assert.equal(isSecretEnvKey('SIGNING_KEY'), true)
  assert.equal(isSecretEnvKey('PUBLIC_HOST'), false)
  assert.equal(isSecretEnvKey('SERVICE_URL_N8N'), false)
  assert.equal(isSecretEnvValue('postgres://user:pass@db:5432/app'), true)
  assert.equal(isSecretEnvValue('https://example.com'), false)
  assert.equal(isSecretEnvValue('-----BEGIN PRIVATE KEY-----\nabc'), true)
  // Public-looking key whose value embeds credentials is still masked.
  assert.equal(isSecretEnv('SERVICE_URL_APP', 'https://user:pass@app.example.com'), true)
  assert.equal(isSecretEnv('SERVICE_URL_APP', 'https://app.example.com'), false)
})

test('cleanLogLine strips ANSI and control spoofing characters', () => {
  assert.equal(cleanLogLine('\u001b[31merror\u001b[0m ok'), 'error ok')
  assert.equal(cleanLogLine('real\rspoofed'), 'realspoofed')
  assert.equal(cleanLogLine('a\tb'), 'a\tb')
  // Bidi override + zero-width spoofing chars are stripped.
  assert.equal(cleanLogLine('safe\u202eevil\u2066x\u200by'), 'safeevilxy')
  const long = cleanLogLine('x'.repeat(9000))
  assert.equal(long.length < 9000, true)
  assert.equal(long.endsWith('[truncated]'), true)
})

test('appendLogLines caps retained lines', () => {
  assert.deepEqual(appendLogLines(['a'], ['b'], 5), ['a', 'b'])
  assert.deepEqual(appendLogLines(['a', 'b', 'c'], ['d', 'e'], 3), ['c', 'd', 'e'])
  const prev = ['a']
  assert.equal(appendLogLines(prev, []), prev)
})
