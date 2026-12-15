import { describe, expect, it } from 'vitest'
import { ApiError, buildQuery, formatBytes, formatSpeed, proxyImageUrl, unwrapV2Response } from '@/api/client'

describe('V2 API response decoding & helpers', () => {
  it('unwraps bare array and bare object responses directly', () => {
    expect(unwrapV2Response([1, 2, 3])).toEqual([1, 2, 3])
    expect(unwrapV2Response({ id: 42, name: 'Frieren' })).toEqual({ id: 42, name: 'Frieren' })
  })

  it('unwraps V2 envelope responses with success=true', () => {
    expect(unwrapV2Response({ success: true, message: 'ok', data: { total: 5 } })).toEqual({ total: 5 })
  })

  it('throws ApiError on V2 envelope with success=false', () => {
    expect(() => unwrapV2Response({ success: false, message: '权限不足' })).toThrow(ApiError)
    expect(() => unwrapV2Response({ success: false, message: '权限不足' })).toThrow('权限不足')
  })

  it('proxies external and TMDB relative image URLs through local /api/v1/system/img/0', () => {
    const out = proxyImageUrl('https://image.tmdb.org/t/p/w500/abc.jpg')
    expect(out.startsWith('/api/v1/system/img/0?')).toBe(true)
    expect(out).toContain('imgurl=')
    const rel = proxyImageUrl('/eW3F16Namf5EoCmeWaTdkd3ncoH.jpg')
    expect(rel.startsWith('/api/v1/system/img/0?')).toBe(true)
    expect(rel).toContain('image.tmdb.org')
    expect(proxyImageUrl('/local/img.png')).toBe('/local/img.png')
    expect(proxyImageUrl('')).toBe('')
  })

  it('formats byte sizes, speeds, and query strings cleanly', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(1024 * 1024 * 15)).toBe('15.0 MB')
    expect(formatSpeed(1024 * 1024 * 39)).toBe('39.0 MB/s')
    expect(buildQuery({ a: '1', b: '', c: undefined, d: true })).toBe('?a=1&d=true')
  })
})
