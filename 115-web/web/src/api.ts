export interface Session {
  authenticated: boolean
  bound: boolean
  qrEnabled: boolean
  webQR: boolean
  username: string
}

export interface Entry {
  id: string
  name: string
  dir: boolean
  size: number
  pickCode: string
  sha1: string
}

export interface Task {
  id: string
  path: string
  size: number
  done: number
  speed: number
  status: 'queued' | 'running' | 'paused' | 'failed' | 'completed' | 'canceled'
  error: string
}

export async function api<T = { ok: boolean }>(path: string, body?: object, signal?: AbortSignal): Promise<T> {
  const res = await fetch(`/api/${path}`, {
    signal,
    cache: 'no-store',
    ...(body === undefined ? {} : {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-115-Web': '1' },
      body: JSON.stringify(body),
    }),
  })
  if (res.status === 401 && !['session', 'login'].includes(path)) {
    window.dispatchEvent(new Event('session-expired'))
  }
  const data = await res.json().catch(() => null)
  if (!res.ok || !data) throw new Error(data?.error || `服务器响应异常（${res.status}）`)
  return data
}

export function message(error: unknown) {
  return error instanceof Error && !(error instanceof TypeError) ? error.message : '无法连接服务器，请检查网络后重试。'
}

export function bytes(value: number) {
  const n = Math.max(0, value || 0)
  const unit = Math.max(0, Math.min(5, Math.floor(Math.log2(n || 1) / 10)))
  return `${Number((n / 1024 ** unit).toFixed(unit ? 2 : 0))} ${['B', 'KB', 'MB', 'GB', 'TB', 'PB'][unit]}`
}
