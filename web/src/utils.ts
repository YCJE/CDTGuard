import type { InstanceView, PoolView, ProtectionStatus, Scope } from './types'

export function formatGB(value: number | undefined | null, digits = 2): string {
  if (value === undefined || value === null || Number.isNaN(value)) return '—'
  if (Math.abs(value) >= 100) return `${value.toFixed(value >= 1000 ? 0 : 1)} GB`
  return `${value.toFixed(digits)} GB`
}

export function formatNumber(value: number | undefined | null, digits = 2): string {
  if (value === undefined || value === null || Number.isNaN(value)) return '—'
  return value.toLocaleString('zh-CN', { maximumFractionDigits: digits, minimumFractionDigits: 0 })
}

export function formatMoney(value: number | undefined | null, currency?: string): string {
  if (value === undefined || value === null || Number.isNaN(value)) return '—'
  const symbol = currency === 'USD' ? '$' : currency === 'CNY' || !currency ? '¥' : `${currency} `
  return `${symbol}${value.toFixed(2)}`
}

export function formatPercent(value: number | undefined | null): string {
  if (value === undefined || value === null || Number.isNaN(value)) return '—'
  return `${value.toFixed(value >= 100 ? 0 : 1)}%`
}

export function formatDateTime(value?: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'
  return date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false })
}

export function formatFullDateTime(value?: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'
  return date.toLocaleString('zh-CN', {
    year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
  })
}

export function timeAgo(value?: string | null): string {
  if (!value) return '尚未更新'
  const ts = new Date(value).getTime()
  if (Number.isNaN(ts)) return '尚未更新'
  const diff = Math.max(0, Date.now() - ts)
  const minutes = Math.floor(diff / 60000)
  if (minutes < 1) return '刚刚'
  if (minutes < 60) return `${minutes} 分钟前`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时前`
  const days = Math.floor(hours / 24)
  return `${days} 天前`
}

export function shortenLabel(value: string, max = 100): string {
  return Array.from(value).slice(0, max).join('')
}

export function scopeLabel(scope: Scope | string): string {
  return scope === 'china' ? '中国内地流量池' : '非中国内地流量池'
}

export function shortScopeLabel(scope: Scope | string): string {
  return scope === 'china' ? '中国内地' : '非中国内地'
}

export function siteLabel(site: string): string {
  return site === 'international' ? '国际站' : '中国站'
}

export function statusLabel(status: string): string {
  switch (status) {
    case 'Running':
      return '运行中'
    case 'Stopped':
      return '已停止'
    case 'Starting':
      return '启动中'
    case 'Stopping':
      return '停止中'
    default:
      return '未知'
  }
}

export function protectionLabel(status: ProtectionStatus | string): string {
  switch (status) {
    case 'normal':
      return '保护正常'
    case 'warning':
      return '流量预警'
    case 'latched':
      return '已熔断锁存'
    case 'overridden':
      return '本月临时放行'
    case 'paused':
      return '已暂停保护'
    case 'stale':
      return '数据过期'
    case 'disabled':
      return '未启用保护'
    default:
      return status || '未知'
  }
}

export function protectionTone(status: ProtectionStatus | string): 'ok' | 'warn' | 'danger' | 'muted' | 'info' {
  switch (status) {
    case 'normal':
      return 'ok'
    case 'warning':
      return 'warn'
    case 'latched':
      return 'danger'
    case 'overridden':
      return 'warn'
    case 'paused':
      return 'muted'
    case 'stale':
      return 'warn'
    default:
      return 'muted'
  }
}

export function statusTone(status: string): 'ok' | 'warn' | 'danger' | 'muted' | 'info' {
  switch (status) {
    case 'Running':
      return 'ok'
    case 'Starting':
    case 'Stopping':
      return 'warn'
    case 'Stopped':
      return 'muted'
    default:
      return 'danger'
  }
}

export function guardModeLabel(mode: string): string {
  if (mode === 'notify_only') return '仅通知'
  if (mode === 'off') return '关闭'
  return '自动停机'
}

export function stopModeLabel(mode: string): string {
  return mode === 'StopCharging' ? '节省停机' : '普通停机'
}

export function scheduleSummary(inst: InstanceView): string {
  if (!inst.schedule_enabled) return '未启用'
  if (inst.schedule_mode === 'advanced') {
    const parts: string[] = []
    if (inst.start_cron) parts.push(`开 ${inst.start_cron}`)
    if (inst.stop_cron) parts.push(`关 ${inst.stop_cron}`)
    return parts.join(' · ') || '未配置'
  }
  return `${inst.start_time} 开 · ${inst.stop_time} 关`
}

export function poolFreshness(pool: PoolView | undefined): { text: string; stale: boolean } {
  if (!pool || !pool.fetched_at) return { text: '尚未获取流量数据', stale: true }
  return { text: `数据更新于 ${timeAgo(pool.fetched_at)}`, stale: pool.is_stale }
}

export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // fall through to legacy path
  }
  try {
    const area = document.createElement('textarea')
    area.value = text
    area.style.position = 'fixed'
    area.style.opacity = '0'
    document.body.appendChild(area)
    area.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(area)
    return ok
  } catch {
    return false
  }
}

export const REGIONS: Array<{ id: string; label: string; scope: Scope }> = [
  { id: 'cn-hangzhou', label: '华东 1（杭州）', scope: 'china' },
  { id: 'cn-shanghai', label: '华东 2（上海）', scope: 'china' },
  { id: 'cn-beijing', label: '华北 2（北京）', scope: 'china' },
  { id: 'cn-shenzhen', label: '华南 1（深圳）', scope: 'china' },
  { id: 'cn-qingdao', label: '华北 1（青岛）', scope: 'china' },
  { id: 'cn-chengdu', label: '西南 1（成都）', scope: 'china' },
  { id: 'cn-hongkong', label: '中国香港', scope: 'international' },
  { id: 'ap-southeast-1', label: '新加坡', scope: 'international' },
  { id: 'ap-southeast-3', label: '马来西亚（吉隆坡）', scope: 'international' },
  { id: 'ap-southeast-5', label: '印度尼西亚（雅加达）', scope: 'international' },
  { id: 'ap-northeast-1', label: '日本（东京）', scope: 'international' },
  { id: 'ap-northeast-2', label: '韩国（首尔）', scope: 'international' },
  { id: 'eu-central-1', label: '德国（法兰克福）', scope: 'international' },
  { id: 'eu-west-1', label: '英国（伦敦）', scope: 'international' },
  { id: 'us-west-1', label: '美国（硅谷）', scope: 'international' },
  { id: 'us-east-1', label: '美国（弗吉尼亚）', scope: 'international' },
  { id: 'me-east-1', label: '阿联酋（迪拜）', scope: 'international' },
]

export function defaultQuotaForScope(scope: Scope): number {
  return scope === 'china' ? 20 : 200
}

export function regionLabel(regionId: string): string {
  return REGIONS.find((r) => r.id === regionId)?.label || regionId
}
