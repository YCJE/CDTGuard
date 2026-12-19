import { useId } from 'react'
import { formatPercent } from '../utils'

export function GaugeRing({ percentage, usedGB, quotaGB, tone = 'accent', size = 188, label = '本月已用' }: {
  percentage: number
  usedGB: number
  quotaGB: number
  tone?: 'accent' | 'warn' | 'danger' | 'ok' | 'muted'
  size?: number
  label?: string
}) {
  const gradientId = useId().replace(/:/g, '')
  const clamped = Math.max(0, Math.min(100, percentage || 0))
  const radius = 56
  const circumference = 2 * Math.PI * radius
  const dash = (clamped / 100) * circumference
  const colors: Record<string, [string, string]> = {
    accent: ['#5eead4', '#818cf8'],
    ok: ['#55d68b', '#5eead4'],
    warn: ['#f7c95c', '#ff9f6b'],
    danger: ['#ff7b7b', '#ff5d8f'],
    muted: ['#8aa0ac', '#6b7f8b'],
  }
  const [from, to] = colors[tone] || colors.accent
  return (
    <div className="gauge" style={{ width: size, height: size }}>
      <svg viewBox="0 0 140 140" width={size} height={size}>
        <defs>
          <linearGradient id={gradientId} x1="0" y1="0" x2="1" y2="1">
            <stop offset="0" stopColor={from} />
            <stop offset="1" stopColor={to} />
          </linearGradient>
        </defs>
        <circle cx="70" cy="70" r={radius} fill="none" stroke="var(--gauge-track)" strokeWidth="10" />
        <circle
          cx="70" cy="70" r={radius} fill="none"
          stroke={`url(#${gradientId})`} strokeWidth="10" strokeLinecap="round"
          strokeDasharray={`${dash} ${circumference - dash}`}
          transform="rotate(-90 70 70)"
          style={{ transition: 'stroke-dasharray .6s cubic-bezier(.2,.8,.2,1)' }}
        />
      </svg>
      <div className="gauge__center">
        <span className="gauge__label">{label}</span>
        <strong className="gauge__value">{formatPercent(percentage)}</strong>
        <span className="gauge__sub">{usedGB.toFixed(2)} / {quotaGB.toFixed(0)} GB</span>
      </div>
    </div>
  )
}
