export class APIError extends Error {
  status: number
  code: string
  details?: unknown

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message)
    this.status = status
    this.code = code
    this.details = details
  }
}

type CacheEntry = { etag: string; data: unknown }
const getCache = new Map<string, CacheEntry>()
// Bumped on cache invalidation so in-flight GETs started before a mutation cannot
// re-populate the ETag cache with pre-mutation responses.
let cacheGeneration = 0

export function clearApiCache(prefix?: string) {
  cacheGeneration++
  if (!prefix) {
    getCache.clear()
    return
  }
  for (const key of Array.from(getCache.keys())) {
    if (key.startsWith(prefix)) getCache.delete(key)
  }
}

function readCookie(name: string): string {
  const parts = document.cookie.split(';')
  for (const part of parts) {
    const [rawKey, ...rest] = part.trim().split('=')
    if (rawKey === name) {
      const raw = rest.join('=')
      try {
        return decodeURIComponent(raw)
      } catch {
        return raw
      }
    }
  }
  return ''
}

async function parseError(res: Response): Promise<APIError> {
  let code = 'request_failed'
  let message = `请求失败 (${res.status})`
  try {
    const payload = (await res.json()) as { error?: string; message?: string; details?: unknown }
    if (payload.error) code = payload.error
    if (payload.message) message = payload.message
    return new APIError(res.status, code, message, payload.details)
  } catch {
    return new APIError(res.status, code, message)
  }
}

function handleUnauthorized(path: string, res: Response) {
  if (res.status === 401 && !path.startsWith('/api/v1/auth/') && !path.startsWith('/api/v1/bootstrap')) {
    window.dispatchEvent(new CustomEvent('cdt:unauthorized'))
  }
}

export async function apiGet<T>(path: string, opts: { fresh?: boolean } = {}): Promise<T> {
  const gen = cacheGeneration
  const headers: Record<string, string> = { Accept: 'application/json' }
  const cached = opts.fresh ? undefined : getCache.get(path)
  if (cached) headers['If-None-Match'] = cached.etag
  const res = await fetch(path, { headers, credentials: 'same-origin', cache: 'no-store' })
  if (res.status === 304 && cached && gen === cacheGeneration) {
    return cached.data as T
  }
  if (res.status === 304) {
    // Cache was invalidated while revalidating; refetch unconditionally so the
    // caller never receives pre-mutation data.
    return apiGet<T>(path, { fresh: true })
  }
  if (!res.ok) {
    handleUnauthorized(path, res)
    throw await parseError(res)
  }
  const data = (await res.json()) as T
  const etag = res.headers.get('ETag')
  if (etag && gen === cacheGeneration) getCache.set(path, { etag, data })
  return data
}

export async function apiSend<T>(method: 'POST' | 'PUT' | 'PATCH' | 'DELETE', path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const csrf = readCookie('cg_csrf')
  if (csrf) headers['X-CSRF-Token'] = csrf
  const res = await fetch(path, {
    method,
    headers,
    credentials: 'same-origin',
    cache: 'no-store',
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!res.ok) {
    handleUnauthorized(path, res)
    throw await parseError(res)
  }
  // Any successful mutation invalidates cached ETag entries (overview, detail,
  // billing, etc.) and marks in-flight conditional GETs as stale.
  clearApiCache()
  if (res.status === 204) return undefined as T
  const text = await res.text()
  if (!text) return undefined as T
  return JSON.parse(text) as T
}

export async function apiPost<T>(path: string, body?: unknown): Promise<T> {
  return apiSend<T>('POST', path, body)
}
export async function apiPut<T>(path: string, body?: unknown): Promise<T> {
  return apiSend<T>('PUT', path, body)
}
export async function apiPatch<T>(path: string, body?: unknown): Promise<T> {
  return apiSend<T>('PATCH', path, body)
}
export async function apiDelete<T>(path: string): Promise<T> {
  return apiSend<T>('DELETE', path)
}

export async function waitJob(jobId: string, onProgress?: (job: import('./types').Job) => void, timeoutMs = 150000): Promise<import('./types').Job> {
  const start = Date.now()
  let delay = 350
  for (;;) {
    const job = await apiGet<import('./types').Job>(`/api/v1/jobs/${jobId}`, { fresh: true })
    onProgress?.(job)
    if (job.status === 'completed' || job.status === 'failed') return job
    if (Date.now() - start > timeoutMs) {
      throw new APIError(408, 'job_timeout', '任务执行时间过长，请稍后在事件日志中查看结果')
    }
    await new Promise((resolve) => window.setTimeout(resolve, delay))
    delay = Math.min(1200, delay + 150)
  }
}

export function errorMessage(error: unknown): string {
  if (error instanceof APIError) return error.message
  if (error instanceof Error) return error.message
  return '操作失败，请稍后重试'
}
