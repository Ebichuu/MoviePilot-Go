export const TOKEN_STORAGE_KEY = 'mpgo.access_token'
export const USER_STORAGE_KEY = 'mpgo.user'

export interface V2Envelope<T = unknown> {
  success: boolean
  message?: string
  data?: T
}

export class ApiError extends Error {
  status: number
  retryAfter?: number
  mfaRequired?: boolean
  payload?: unknown

  constructor(
    message: string,
    status: number,
    opts?: { retryAfter?: number; mfaRequired?: boolean; payload?: unknown },
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.retryAfter = opts?.retryAfter
    this.mfaRequired = opts?.mfaRequired
    this.payload = opts?.payload
  }
}

export function isV2Envelope(val: unknown): val is V2Envelope {
  return (
    typeof val === 'object' &&
    val !== null &&
    !Array.isArray(val) &&
    'success' in val &&
    typeof (val as Record<string, unknown>).success === 'boolean'
  )
}

/**
 * 统一解包 MoviePilot V2 两种响应格式：
 * 1. 裸对象/裸数组（如 GET /subscribe、GET /site）
 * 2. Response{success, message, data} 信封格式
 */
export function unwrapV2Response<T>(raw: unknown): T {
  if (isV2Envelope(raw)) {
    if (!raw.success) {
      throw new ApiError(raw.message || '操作失败', 400, { payload: raw })
    }
    return (raw.data !== undefined ? raw.data : raw) as T
  }
  return raw as T
}

export function getToken(): string {
  try {
    return localStorage.getItem(TOKEN_STORAGE_KEY) || ''
  } catch {
    return ''
  }
}

export function setToken(token: string): void {
  try {
    if (token) {
      localStorage.setItem(TOKEN_STORAGE_KEY, token)
    } else {
      localStorage.removeItem(TOKEN_STORAGE_KEY)
    }
  } catch {
    // ignore storage errors
  }
}

let unauthorizedHandler: (() => void) | null = null

export function setUnauthorizedHandler(fn: () => void): void {
  unauthorizedHandler = fn
}

export interface RequestOptions {
  method?: string
  body?: unknown
  headers?: Record<string, string>
  query?: Record<string, string | number | boolean | undefined | null>
  rawEnvelope?: boolean
  skipAuth?: boolean
  signal?: AbortSignal
}

export function buildQuery(
  params?: Record<string, string | number | boolean | undefined | null>,
): string {
  if (!params) return ''
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue
    sp.set(k, String(v))
  }
  const s = sp.toString()
  return s ? `?${s}` : ''
}

export async function apiRequest<T = unknown>(
  path: string,
  options: RequestOptions = {},
): Promise<T> {
  const url = `${path.startsWith('/api') || path.startsWith('/ui') ? path : `/api/v1${path}`}${buildQuery(options.query)}`
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...options.headers,
  }
  const token = getToken()
  if (token && !options.skipAuth) {
    headers.Authorization = `Bearer ${token}`
  }

  let body: BodyInit | undefined
  if (options.body instanceof FormData || options.body instanceof URLSearchParams) {
    body = options.body
  } else if (typeof options.body === 'string') {
    body = options.body
  } else if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(options.body)
  }

  const resp = await fetch(url, {
    method: options.method || (body !== undefined ? 'POST' : 'GET'),
    headers,
    body,
    credentials: 'same-origin',
    signal: options.signal,
  })

  const retryAfterHeader = resp.headers.get('Retry-After')
  const retryAfter = retryAfterHeader ? Number.parseInt(retryAfterHeader, 10) : undefined
  const mfaRequired = resp.headers.get('X-MFA-Required') === 'true'

  const contentType = resp.headers.get('Content-Type') || ''
  let data: unknown = null
  if (contentType.includes('application/json')) {
    try {
      data = await resp.json()
    } catch {
      data = null
    }
  } else {
    const text = await resp.text()
    if (text) {
      try {
        data = JSON.parse(text)
      } catch {
        data = text
      }
    }
  }

  if (resp.status === 401 && !options.skipAuth) {
    setToken('')
    unauthorizedHandler?.()
    const msg = extractErrorMessage(data, '登录已过期，请重新登录')
    throw new ApiError(msg, 401, { mfaRequired, payload: data })
  }

  if (!resp.ok) {
    const msg = extractErrorMessage(data, `请求失败 (${resp.status})`)
    throw new ApiError(msg, resp.status, { retryAfter, mfaRequired, payload: data })
  }

  if (options.rawEnvelope) {
    return data as T
  }
  return unwrapV2Response<T>(data)
}

export function extractErrorMessage(data: unknown, fallback: string): string {
  if (!data) return fallback
  if (typeof data === 'string') return data.trim() || fallback
  if (typeof data === 'object') {
    const rec = data as Record<string, unknown>
    for (const key of ['message', 'detail', 'error']) {
      if (typeof rec[key] === 'string' && rec[key]) {
        return rec[key] as string
      }
    }
  }
  return fallback
}

export function apiGet<T = unknown>(
  path: string,
  query?: RequestOptions['query'],
  opts?: Omit<RequestOptions, 'method' | 'query'>,
): Promise<T> {
  return apiRequest<T>(path, { ...opts, method: 'GET', query })
}

export function apiPost<T = unknown>(
  path: string,
  body?: unknown,
  opts?: Omit<RequestOptions, 'method' | 'body'>,
): Promise<T> {
  return apiRequest<T>(path, { ...opts, method: 'POST', body })
}

export function apiPut<T = unknown>(
  path: string,
  body?: unknown,
  opts?: Omit<RequestOptions, 'method' | 'body'>,
): Promise<T> {
  return apiRequest<T>(path, { ...opts, method: 'PUT', body })
}

export function apiDelete<T = unknown>(
  path: string,
  query?: RequestOptions['query'],
  opts?: Omit<RequestOptions, 'method' | 'query'>,
): Promise<T> {
  return apiRequest<T>(path, { ...opts, method: 'DELETE', query })
}

/**
 * 构造本地站内图片代理 URL（严禁直连外部域名导致断网报错或隐私泄露）
 */
export function proxyImageUrl(raw?: string | null): string {
  let s = (raw || '').trim()
  if (!s) return ''
  if (s.startsWith('data:')) return s
  if (s.startsWith('/')) {
    if (/^\/[^/]+\.(jpe?g|png|webp)$/i.test(s)) {
      s = `https://image.tmdb.org/t/p/w500${s}`
    } else {
      return s
    }
  }
  const token = getToken()
  const q = new URLSearchParams({ imgurl: s })
  if (token) q.set('token', token)
  return `/api/v1/system/img/0?${q.toString()}`
}

/**
 * 清理旧版官方 V2 前端注册的 PWA Service Worker 与缓存，避免切换界面串页
 */
export async function cleanupLegacyServiceWorkers(): Promise<void> {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return
  try {
    const regs = await navigator.serviceWorker.getRegistrations()
    await Promise.all(regs.map((r) => r.unregister()))
    if (typeof caches !== 'undefined') {
      const keys = await caches.keys()
      await Promise.all(keys.map((k) => caches.delete(k)))
    }
  } catch {
    // ignore in restricted environments
  }
}

/**
 * 简单格式工具
 */
export function formatBytes(bytes?: number | null): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2)} ${units[idx]}`
}

export function formatSpeed(bytesPerSec?: number | null): string {
  if (!bytesPerSec || bytesPerSec <= 0) return '0 B/s'
  return `${formatBytes(bytesPerSec)}/s`
}
