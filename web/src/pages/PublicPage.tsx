import { useEffect, useMemo, useState } from 'react'
import { Activity, ArrowUpRight, Clock3, Globe2, LockKeyhole, Moon, RefreshCw, ShieldCheck, Sun } from 'lucide-react'
import { apiGet, APIError, errorMessage } from '../api'
import { BrandMark, Spinner, StatusPill } from '../components/ui'
import { GaugeRing } from '../components/GaugeRing'
import { HistoryChart } from '../components/HistoryChart'
import { useApp } from '../state'
import type { PublicHistoryResponse, PublicOverview, PublicPool } from '../types'
import { formatGB, formatPercent, statusLabel, statusTone, timeAgo } from '../utils'

function gaugeTone(pool: PublicPool): 'accent' | 'warn' | 'danger' | 'ok' | 'muted' {
  if (pool.percentage >= 100) return 'danger'
  if (pool.percentage >= 85) return 'warn'
  return 'accent'
}

export function PublicPage() {
  const { navigate, theme, toggleTheme, authenticated } = useApp()
  const [overview, setOverview] = useState<PublicOverview | null>(null)
  const [loading, setLoading] = useState(true)
  const [disabled, setDisabled] = useState(false)
  const [loadError, setLoadError] = useState('')
  const [selectedPoolID, setSelectedPoolID] = useState('')
  const [history, setHistory] = useState<PublicHistoryResponse | null>(null)

  const load = async () => {
    try {
      const data = await apiGet<PublicOverview>('/api/public/v1/overview')
      setOverview(data)
      setDisabled(false)
      setLoadError('')
      setSelectedPoolID((current) => {
        if (data.pools.some((p) => p.id === current)) return current
        return data.pools[0]?.id || ''
      })
    } catch (err) {
      if (err instanceof APIError && err.status === 404) {
        setDisabled(true)
      } else {
        // Keep any previously loaded snapshot visible, but surface the failure
        // instead of misleadingly claiming no pools are configured.
        setLoadError(errorMessage(err))
      }
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    void load()
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') void load()
    }, 30000)
    return () => window.clearInterval(timer)
  }, [])

  useEffect(() => {
    if (!selectedPoolID) {
      setHistory(null)
      return
    }
    let cancelled = false
    apiGet<PublicHistoryResponse>(`/api/public/v1/history?pool=${encodeURIComponent(selectedPoolID)}`)
      .then((data) => { if (!cancelled) setHistory(data) })
      .catch(() => { if (!cancelled) setHistory(null) })
    return () => { cancelled = true }
  }, [selectedPoolID, overview?.updated_at])

  const single = useMemo(() => overview?.pools.length === 1 && overview.pools[0].instances.length === 1, [overview])
  const selectedPool = overview?.pools.find((p) => p.id === selectedPoolID) || overview?.pools[0]

  if (loading) {
    return (
      <div className="public-page public-page--center">
        <Spinner size={26} label="加载状态页…" />
      </div>
    )
  }

  if (disabled) {
    return (
      <div className="public-page public-page--center">
        <div className="public-disabled">
          <BrandMark size={44} />
          <h1>公开状态页未开启</h1>
          <p>管理员尚未开放访客查看。登录后可查看完整控制台。</p>
          <button type="button" className="btn btn--primary" onClick={() => navigate(authenticated ? '/overview' : '/login')}>
            <LockKeyhole size={16} />{authenticated ? '进入控制台' : '管理员登录'}
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="public-page">
      <div className="public-page__aura" aria-hidden="true" />
      <header className="public-header">
        <div className="brand-lockup">
          <BrandMark size={36} />
          <div><b>CDT GUARD</b><span>PUBLIC STATUS</span></div>
        </div>
        <div className="public-header__actions">
          <button type="button" className="icon-btn" onClick={toggleTheme} aria-label="切换主题">{theme === 'dark' ? <Sun size={17} /> : <Moon size={17} />}</button>
          {authenticated ? (
            <button type="button" className="btn btn--soft btn--sm" onClick={() => navigate('/overview')}>进入控制台 <ArrowUpRight size={15} /></button>
          ) : (
            <button type="button" className="btn btn--ghost btn--sm" onClick={() => navigate('/login')}><LockKeyhole size={14} />管理员登录</button>
          )}
        </div>
      </header>

      <main className="public-main">
        {loadError && !overview ? (
          <section className="public-empty">
            <Globe2 size={34} />
            <h2>无法加载公开状态</h2>
            <p>{loadError}（若访问过于频繁，请稍后再试。）</p>
            <button type="button" className="btn btn--soft" onClick={() => void load()}><RefreshCw size={15} />重试</button>
          </section>
        ) : !overview || overview.pools.length === 0 ? (
          <section className="public-empty">
            <Globe2 size={34} />
            <h2>暂无公开的实例状态</h2>
            <p>管理员还没有配置流量池。稍后刷新查看。</p>
            <button type="button" className="btn btn--soft" onClick={() => void load()}><RefreshCw size={15} />刷新</button>
          </section>
        ) : single ? (
          <SinglePublic pool={overview.pools[0]} history={history} />
        ) : (
          <>
            <section className="public-hero">
              <div>
                <span className="eyebrow">ALIYUN CDT OVERVIEW</span>
                <h1>流量池运行状态</h1>
                <p>访客可查看公开别名、运行状态与本月流量用量；IP、实例 ID 与操作仅管理员可见。</p>
              </div>
              <div className="public-updated"><Clock3 size={15} />最近更新 {timeAgo(overview.updated_at)}</div>
            </section>
            <div className="public-pool-grid">
              {overview.pools.map((pool, index) => (
                <button
                  type="button"
                  key={pool.id}
                  className={`public-pool-card${selectedPool?.id === pool.id ? ' is-selected' : ''}`}
                  onClick={() => setSelectedPoolID(pool.id)}
                >
                  <div className="public-pool-card__head">
                    <span className="pool-index">流量池 {String(index + 1).padStart(2, '0')}</span>
                    <StatusPill tone={gaugeTone(pool) === 'danger' ? 'danger' : gaugeTone(pool) === 'warn' ? 'warn' : 'ok'}>{formatPercent(pool.percentage)}</StatusPill>
                  </div>
                  <div className="public-pool-card__body">
                    <GaugeRing percentage={pool.percentage} usedGB={pool.used_gb} quotaGB={pool.quota_gb} tone={gaugeTone(pool)} size={142} />
                    <div className="public-pool-card__meta">
                      <div><span>已用</span><strong>{formatGB(pool.used_gb)}</strong></div>
                      <div><span>额度</span><strong>{formatGB(pool.quota_gb, 0)}</strong></div>
                      <div><span>更新时间</span><strong>{timeAgo(pool.updated_at)}</strong></div>
                    </div>
                  </div>
                  <div className="public-instance-list">
                    {pool.instances.map((inst) => (
                      <div key={inst.id} className="public-instance-row">
                        <span className="public-instance-row__name">{inst.name}</span>
                        <StatusPill tone={statusTone(inst.status)}>{statusLabel(inst.status)}</StatusPill>
                      </div>
                    ))}
                  </div>
                </button>
              ))}
            </div>
            {history && selectedPool && (
              <section className="panel public-trend">
                <div className="panel__head">
                  <div><span className="eyebrow">MONTHLY TREND</span><h3>流量池本月累计用量</h3></div>
                  <span className="muted">{formatGB(selectedPool.used_gb)} / {formatGB(selectedPool.quota_gb, 0)}</span>
                </div>
                <HistoryChart points={history.points} quotaGB={selectedPool.quota_gb} />
              </section>
            )}
          </>
        )}
        <p className="public-footnote">
          <ShieldCheck size={14} />数据来自阿里云 CDT 接口，统计可能存在延迟；额度与免费规则以阿里云控制台为准。
        </p>
      </main>
      <footer className="public-footer">
        <span><Activity size={14} />CDT Guard · Public Status</span>
        <span>只读公开投影 · 不包含 IP 与账号信息</span>
      </footer>
    </div>
  )
}

function SinglePublic({ pool, history }: { pool: PublicPool; history: PublicHistoryResponse | null }) {
  const inst = pool.instances[0]
  return (
    <>
      <section className="public-single">
        <div className="public-single__intro">
          <span className="eyebrow">THIS MONTH · CDT TRAFFIC</span>
          <h1>{inst.name}</h1>
          <div className="public-single__pills">
            <StatusPill tone={statusTone(inst.status)} pulsing={inst.status === 'Running'}>{statusLabel(inst.status)}</StatusPill>
            <span className="muted-inline"><Clock3 size={14} />更新于 {timeAgo(pool.updated_at)}</span>
          </div>
          <p className="public-single__lead">流量池为账号共享额度，当前实例与同账号同池资源共同消耗。页面只展示本月累计用量、额度与状态。</p>
          <div className="public-single__stats">
            <div><span>本月已用</span><strong>{formatGB(pool.used_gb)}</strong></div>
            <div><span>流量额度</span><strong>{formatGB(pool.quota_gb, 0)}</strong></div>
            <div><span>剩余额度</span><strong>{formatGB(Math.max(0, pool.quota_gb - pool.used_gb))}</strong></div>
          </div>
        </div>
        <div className="public-single__gauge">
          <GaugeRing percentage={pool.percentage} usedGB={pool.used_gb} quotaGB={pool.quota_gb} tone={gaugeTone(pool)} size={232} />
        </div>
      </section>
      {history && (
        <section className="panel public-trend">
          <div className="panel__head">
            <div><span className="eyebrow">MONTHLY TREND</span><h3>本月累计用量趋势</h3></div>
            <span className="muted">{history.points.length} 个采样点</span>
          </div>
          <HistoryChart points={history.points} quotaGB={pool.quota_gb} />
        </section>
      )}
    </>
  )
}
