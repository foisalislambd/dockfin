import type { EnvImportResult } from './api'

/** Mask values in dotenv text for display; keys stay visible. */
export function maskEnvContent(content: string): string {
  return content
    .split('\n')
    .map((line) => {
      const trimmed = line.trim()
      if (!trimmed || trimmed.startsWith('#')) return line
      const eq = line.indexOf('=')
      if (eq < 0) return line
      const value = line.slice(eq + 1)
      if (!value) return line
      return `${line.slice(0, eq + 1)}••••••••`
    })
    .join('\n')
}

export function summarizeImport(r: EnvImportResult): string {
  const parts = [
    `${r.created} new`,
    `${r.updated} updated`,
    `${r.skipped} skipped`,
    `${r.unchanged} unchanged`,
  ]
  if (r.skipped_locked > 0) parts.push(`${r.skipped_locked} locked (kept)`)
  return parts.join(' · ')
}

/** Keys frameworks inline into frontend bundles at build time. */
export function isPublicBuildEnvKey(key: string): boolean {
  return /^(NEXT_PUBLIC_|VITE_|REACT_APP_|PUBLIC_|NUXT_PUBLIC_|GATSBY_)/.test(key)
}

export function countPublicBuildKeys(content: string): number {
  let n = 0
  for (const line of content.split('\n')) {
    const m = line.match(/^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.]*)\s*=/)
    if (m && isPublicBuildEnvKey(m[1])) n++
  }
  return n
}
