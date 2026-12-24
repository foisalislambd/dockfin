import assert from 'node:assert/strict'
import { test } from 'node:test'
import { countPublicBuildKeys, isPublicBuildEnvKey, maskEnvContent, summarizeImport } from './env-import.ts'

test('maskEnvContent hides values, keeps keys and comments', () => {
  const masked = maskEnvContent('# hi\nAPI_KEY=secret123\nEMPTY=\nNEXT_PUBLIC_URL=https://x\n')
  assert.ok(!masked.includes('secret123'))
  assert.ok(!masked.includes('https://x'))
  assert.ok(masked.includes('API_KEY='))
  assert.ok(masked.includes('# hi'))
  assert.ok(masked.includes('EMPTY='))
})

test('public build keys detected', () => {
  assert.equal(isPublicBuildEnvKey('NEXT_PUBLIC_API_URL'), true)
  assert.equal(isPublicBuildEnvKey('VITE_APP_NAME'), true)
  assert.equal(isPublicBuildEnvKey('DATABASE_URL'), false)
  assert.equal(
    countPublicBuildKeys('export NEXT_PUBLIC_A=1\nDATABASE_URL=x\nVITE_B=2\n'),
    2,
  )
})

test('summarizeImport counts', () => {
  const s = summarizeImport({
    dry_run: true, mode: 'overwrite', total: 5, created: 2, updated: 1,
    skipped: 0, unchanged: 1, skipped_locked: 1,
    new_keys: [], changed_keys: [], unchanged_keys: [], locked_keys: [],
  })
  assert.equal(s, '2 new · 1 updated · 0 skipped · 1 unchanged · 1 locked (kept)')
})
