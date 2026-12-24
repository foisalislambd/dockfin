import { describe, expect, it } from 'vitest'
import { catalogLogoUrl, logoSrcCandidates } from './ServiceLogo'

describe('catalogLogoUrl', () => {
  it('accepts bundled catalog logos', () => {
    expect(catalogLogoUrl('svgs/n8n.png')).toBe('/svgs/n8n.png')
    expect(catalogLogoUrl('grafana.svg')).toBe('/svgs/grafana.svg')
  })

  it('rejects traversal, encoded dot segments, and external URLs', () => {
    expect(catalogLogoUrl('../api/v1/servers')).toBeUndefined()
    expect(catalogLogoUrl('%2e%2e/api/v1/servers')).toBeUndefined()
    expect(catalogLogoUrl('x.svg?y=1')).toBeUndefined()
    expect(catalogLogoUrl('https://evil.example/x.svg')).toBeUndefined()
    expect(catalogLogoUrl('//evil.example/x.svg')).toBeUndefined()
  })
})

describe('logoSrcCandidates', () => {
  it('only allows same-origin bundled asset paths', () => {
    expect(logoSrcCandidates('/svgs/grafana.svg')).toContain('/svgs/grafana.svg')
    expect(logoSrcCandidates('/svgs/%2e%2e/api/v1/servers')).toEqual([])
    expect(logoSrcCandidates('../../api/v1/servers')).toEqual([])
    expect(logoSrcCandidates('data:image/svg+xml;base64,PHN2Zz4=')).toEqual([])
    expect(logoSrcCandidates('https://evil.example/x.svg')).toEqual([])
  })
})
