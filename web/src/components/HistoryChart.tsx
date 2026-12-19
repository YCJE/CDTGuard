import { useId, useMemo, useRef, useState } from 'react'
import type { HistoryPoint } from '../types'
import { formatFullDateTime, formatGB, formatNumber } from '../utils'

export function HistoryChart({ points, quotaGB, height = 248, showThresholds = false, warningGB, stopGB }: {
  points: HistoryPoint[]
  quotaGB?: number
  height?: number
  showThresholds?: boolean
  warningGB?: number
  stopGB?: number
}) {
  const gradientId = useId().replace(/:/g, '')
  const containerRef = useRef<HTMLDivElement>(null)
  const [hover, setHover] = useState<number | null>(null)
  const W = 820
  const H = 260
  const pad = { left: 54, right: 18, top: 18, bottom: 30 }
  const innerW = W - pad.left - pad.right
  const innerH = H - pad.top - pad.bottom

  const model = useMemo(() => {
    const valid = points.filter((p) => !Number.isNaN(new Date(p.at).getTime())).map((p) => ({ ...p, t: new Date(p.at).getTime() }))
    if (valid.length === 0) return null
    const maxData = Math.max(...valid.map((p) => p.used_gb))
    const maxY = Math.max(maxData * 1.12, quotaGB || 0, 0.5)
    const minT = valid[0].t
    const maxT = valid[valid.length - 1].t
    const spanT = Math.max(1, maxT - minT)
    const x = (t: number) => pad.left + ((t - minT) / spanT) * innerW
    const y = (v: number) => pad.top + innerH - (Math.max(0, Math.min(v, maxY)) / maxY) * innerH
    const pts = valid.map((p) => ({ x: x(p.t), y: y(p.used_gb), p }))
    const line = pts.map((pt, i) => `${i === 0 ? 'M' : 'L'}${pt.x.toFixed(1)},${pt.y.toFixed(1)}`).join(' ')
    const area = `${line} L${pts[pts.length - 1].x.toFixed(1)},${(pad.top + innerH).toFixed(1)} L${pts[0].x.toFixed(1)},${(pad.top + innerH).toFixed(1)} Z`
    const spanHours = spanT / 3600000
    const xLabel = (t: number) => {
      const d = new Date(t)
      if (spanHours <= 36) return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
      return d.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' })
    }
    const yTicks = [0, 0.25, 0.5, 0.75, 1].map((ratio) => ({ v: maxY * ratio, y: pad.top + innerH - ratio * innerH }))
    const xTicks = [0, 0.25, 0.5, 0.75, 1].map((ratio) => ({ t: minT + spanT * ratio, x: pad.left + ratio * innerW }))
    return { valid, pts, line, area, x, y, xLabel, yTicks, xTicks, minT, maxT, spanT }
  }, [points, quotaGB, innerH, innerW])

  if (!model) {
    return <div className="chart-empty" style={{ height }}>暂无历史采样数据，等待首次刷新后生成曲线</div>
  }

  const onMove = (event: React.MouseEvent<SVGSVGElement>) => {
    const rect = containerRef.current?.getBoundingClientRect()
    if (!rect) return
    const relX = ((event.clientX - rect.left) / rect.width) * W
    let nearest = 0
    let best = Infinity
    model.pts.forEach((pt, idx) => {
      const d = Math.abs(pt.x - relX)
      if (d < best) {
        best = d
        nearest = idx
      }
    })
    setHover(nearest)
  }

  const hoverPt = hover !== null ? model.pts[hover] : null
  const thresholdLine = (value: number, color: string, text: string, dash: string) => {
    if (!showThresholds || !value) return null
    const y = model.y(value)
    return (
      <g key={text}>
        <line x1={pad.left} x2={W - pad.right} y1={y} y2={y} stroke={color} strokeWidth="1" strokeDasharray={dash} opacity="0.75" />
        <text x={W - pad.right - 2} y={y - 5} textAnchor="end" fontSize="10" fill={color}>{text}</text>
      </g>
    )
  }

  return (
    <div className="chart" ref={containerRef} style={{ height }}>
      <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" onMouseMove={onMove} onMouseLeave={() => setHover(null)} role="img" aria-label="本月流量趋势图">
        <defs>
          <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" stopColor="var(--accent)" stopOpacity="0.28" />
            <stop offset="1" stopColor="var(--accent)" stopOpacity="0.01" />
          </linearGradient>
        </defs>
        {model.yTicks.map((tick) => (
          <g key={`y-${tick.v}`}>
            <line x1={pad.left} x2={W - pad.right} y1={tick.y} y2={tick.y} stroke="var(--chart-grid)" strokeWidth="1" />
            <text x={pad.left - 8} y={tick.y + 4} textAnchor="end" fontSize="10.5" fill="var(--text-faint)">{formatNumber(tick.v, tick.v >= 100 ? 0 : 1)}</text>
          </g>
        ))}
        {model.xTicks.map((tick, idx) => (
          <text key={`x-${idx}`} x={tick.x} y={H - 8} textAnchor={idx === 0 ? 'start' : idx === model.xTicks.length - 1 ? 'end' : 'middle'} fontSize="10.5" fill="var(--text-faint)">{model.xLabel(tick.t)}</text>
        ))}
        {thresholdLine(warningGB || 0, 'var(--warning)', '预警线', '4 4')}
        {thresholdLine(stopGB || 0, 'var(--danger)', '停机线', '2 4')}
        <path d={model.area} fill={`url(#${gradientId})`} />
        <path d={model.line} fill="none" stroke="var(--accent)" strokeWidth="2.2" strokeLinejoin="round" strokeLinecap="round" vectorEffect="non-scaling-stroke" />
        {model.pts.length === 1 && <circle cx={model.pts[0].x} cy={model.pts[0].y} r="3.5" fill="var(--accent)" />}
        {hoverPt && (
          <g>
            <line x1={hoverPt.x} x2={hoverPt.x} y1={pad.top} y2={pad.top + innerH} stroke="var(--text-faint)" strokeWidth="1" strokeDasharray="3 3" />
            <circle cx={hoverPt.x} cy={hoverPt.y} r="4.5" fill="var(--accent)" stroke="var(--panel-solid)" strokeWidth="2" />
          </g>
        )}
      </svg>
      {hoverPt && (
        <div className="chart__tooltip" style={{ left: `${Math.min(86, Math.max(4, (hoverPt.x / W) * 100))}%` }}>
          <span>{formatFullDateTime(hoverPt.p.at)}</span>
          <strong>{formatGB(hoverPt.p.used_gb, 3)}</strong>
          {quotaGB ? <em>{formatNumber((hoverPt.p.used_gb / quotaGB) * 100, 1)}%</em> : null}
        </div>
      )}
    </div>
  )
}
