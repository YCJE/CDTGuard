import { useCallback, useEffect, useRef, useState } from 'react'
import {
  AlertTriangle, ArrowLeft, CalendarClock, Clock3, Eye, IdCard, Power, Play, RefreshCw, Settings2, ShieldAlert,
  ShieldCheck, Trash2, Wallet, Zap,
} from 'lucide-react'
import { apiDelete, apiGet, apiPost, errorMessage, waitJob } from '../api'
import { GaugeRing } from '../components/GaugeRing'
import { HistoryChart } from '../components/HistoryChart'
import { GuardResetModal, InstanceInfoGrid, InstanceSettingsModal, NetworkModal, PoolSettingsModal } from '../components/SettingsModals'
import { Callout, ConfirmDialog, EmptyState, Spinner, StatusPill } from '../components/ui'
import { EventsPreview } from './OverviewPage'
import { useApp } from '../state'
import type { AccountBillingView, BillingView, HistoryResponse, InstanceView, Job, PoolView } from '../types'
import {
  formatDateTime, formatGB, formatMoney, guardModeLabel, protectionLabel, protectionTone,
  regionLabel, scheduleSummary, shortScopeLabel, stopModeLabel, timeAgo,
} from '../utils'

export function InstancePage() {
  const { path, overview, refreshOverview, navigate, toast } = useApp()
  const id = Number(path.match(/^\/instances\/(\d+)/)?.[1] || 0)
  const inst = overview?.instances.find((i) => i.id === id)
  const pool = overview?.pools.find((p) => p.id === inst?.pool_id)
  const [editInst, setEditInst] = useState<InstanceView | null>(null)
  const [editPool, setEditPool] = useState<PoolView | null>(null)
  const [networkOpen, setNetworkOpen] = useState(false)
  const [guardResetOpen, setGuardResetOpen] = useState(false)
  const [range, setRange] = useState<'24h' | 'month'>('month')
  const [history, setHistory] = useState<HistoryResponse | null>(null)
  const [historyLoading, setHistoryLoading] = useState(false)
  const [billing, setBilling] = useState<AccountBillingView | null>(null)
  const [busy, setBusy] = useState('')
  const [confirm, setConfirm] = useState<null | { kind: 'stop' | 'stale-start' | 'delete' }>(null)
  const [confirmBusy, setConfirmBusy] = useState(false)
  const historySeq = useRef(0)

  const loadHistory = useCallback(async () => {
    if (!inst) return
    const seq = ++historySeq.current
    setHistoryLoading(true)
    try {
      const data = await apiGet<HistoryResponse>(`/api/v1/instances/${inst.id}/history?range=${range}`)
      if (historySeq.current === seq) setHistory(data)
    } catch {
      if (historySeq.current === seq) setHistory(null)
    } finally {
      if (historySeq.current === seq) setHistoryLoading(false)
    }
  }, [inst?.id, range])

  useEffect(() => {
    if (!inst) return
    void loadHistory()
  }, [inst?.id, range, pool?.fetched_at, loadHistory])

  useEffect(() => {
    if (!inst) return
    let cancelled = false
    apiGet<BillingView>('/api/v1/billing').then((data) => {
      if (!cancelled) setBilling(data.accounts.find((a) => a.account_id === inst.account_id) || null)
    }).catch(() => undefined)
    return () => { cancelled = true }
  }, [inst?.id, inst?.account_id, pool?.fetched_at])

  if (!overview) {
    return <div className="page-stack"><div className="panel"><div className="chart-empty" style={{ height: 220 }}><Spinner size={22} label="正在加载实例…" /></div></div></div>
  }

  if (!inst || !pool) {
    return (
      <div className="panel">
        <EmptyState icon={<IdCard size={26} />} title="实例不存在或已被删除" description="它可能已从面板移除，或者当前链接已失效。"
          action={<button type="button" className="btn btn--primary" onClick={() => navigate('/overview')}><ArrowLeft size={15} />返回概览</button>} />
      </div>
    )
  }

  const instBilling = billing?.instance_bills.find((b) => b.instance_id === inst.id)
  const latched = pool.protection_status === 'latched'
  const transitioning = inst.status === 'Starting' || inst.status === 'Stopping'

  const run = async (key: string, start: () => Promise<Job>, okMessage: string, after?: () => Promise<void>): Promise<boolean> => {
    setBusy(key)
    try {
      const job = await start()
      const done = await waitJob(job.id)
      if (done.status === 'failed') throw new Error(done.error || '任务执行失败')
      toast(okMessage, 'success')
      await refreshOverview(true)
      await after?.()
      return true
    } catch (err) {
      toast(errorMessage(err), 'error')
      return false
    } finally {
      setBusy('')
    }
  }

  const guardOp = async (op: 'pause' | 'resume' | 'rearm') => {
    setBusy(`guard-${op}`)
    try {
      await apiPost(`/api/v1/pools/${pool.id}/guard/${op}`)
      toast(op === 'pause' ? '已暂停流量保护评估' : op === 'resume' ? '已恢复流量保护评估' : '已重新布防', 'success')
      await refreshOverview(true)
      if (op === 'rearm' || op === 'resume') await run(`refresh-${pool.id}`, () => apiPost<Job>(`/api/v1/pools/${pool.id}/refresh`), '已重新评估流量池')
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setBusy('')
    }
  }

  const doStart = async () => {
    if (latched) return toast('流量池处于熔断锁存状态，请先解除熔断', 'error')
    if (pool.is_stale) { setConfirm({ kind: 'stale-start' }); return }
    await run('start', () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/start`, { allow_stale: false }), '开机指令已发送')
  }

  const executeConfirm = async () => {
    if (!confirm) return
    setConfirmBusy(true)
    try {
      let ok = true
      if (confirm.kind === 'stop') {
        ok = await run('stop', () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/stop`), '关机指令已发送')
      } else if (confirm.kind === 'stale-start') {
        ok = await run('start', () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/start`, { allow_stale: true }), '开机指令已发送')
      } else if (confirm.kind === 'delete') {
        await apiDelete(`/api/v1/instances/${inst.id}`)
        toast('实例已从面板移除，云上实例未受影响', 'success')
        await refreshOverview(true)
        navigate('/overview', { replace: true })
        return
      }
      if (ok) setConfirm(null)
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setConfirmBusy(false)
    }
  }

  const guardTone = latched ? 'danger' : pool.protection_status === 'warning' ? 'warn' : pool.is_stale ? 'muted' : 'accent'

  return (
    <div className="page-stack">
      <div className="detail-top">
        <button type="button" className="btn btn--ghost btn--sm" onClick={() => navigate('/overview')}><ArrowLeft size={15} />返回概览</button>
        <div className="detail-top__actions">
          <button type="button" className="btn btn--ghost btn--sm" onClick={() => setNetworkOpen(true)}><Eye size={15} />查看 IP</button>
          <button type="button" className="btn btn--ghost btn--sm" onClick={() => void run(`refresh-${inst.id}`, () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/refresh`), '状态已刷新', loadHistory)} disabled={busy === `refresh-${inst.id}`}>{busy === `refresh-${inst.id}` ? <Spinner size={14} /> : <RefreshCw size={15} />}刷新</button>
          <button type="button" className="btn btn--soft btn--sm" onClick={() => setEditInst(inst)}><Settings2 size={15} />编辑实例</button>
        </div>
      </div>

      <header className="detail-header">
        <div>
          <span className="eyebrow">INSTANCE DETAIL · {shortScopeLabel(inst.scope)}</span>
          <h1>{inst.name}</h1>
          <div className="detail-header__chips">
            <StatusPill tone={pool.protection_status === 'normal' ? 'ok' : protectionTone(pool.protection_status)}>{protectionLabel(pool.protection_status)}</StatusPill>
            <StatusPill tone={inst.status === 'Running' ? 'ok' : inst.status === 'Stopped' ? 'muted' : 'warn'}>{inst.status === 'Running' ? '运行中' : inst.status === 'Stopped' ? '已停止' : inst.status === 'Starting' ? '启动中' : inst.status === 'Stopping' ? '停止中' : '未知'}</StatusPill>
            <span className="chip">{pool.name}</span>
            <span className="chip">{inst.account_name}</span>
            <span className="chip chip--accent">账号共享池</span>
          </div>
        </div>
        <div className="detail-header__cta">
          {inst.status === 'Running' || inst.status === 'Stopping' ? (
            <button type="button" className="btn btn--danger" onClick={() => setConfirm({ kind: 'stop' })} disabled={Boolean(busy) || transitioning}>{busy === 'stop' ? <Spinner size={15} /> : <Power size={16} />}关机</button>
          ) : (
            <button type="button" className="btn btn--primary" onClick={() => void doStart()} disabled={Boolean(busy) || transitioning || latched} title={latched ? '熔断锁存期间不能开机' : undefined}>{busy === 'start' ? <Spinner size={15} /> : <Play size={16} />}开机</button>
          )}
        </div>
      </header>

      {latched && (
        <Callout tone="danger" title="流量熔断已触发并锁存">
          当前流量池已用 {formatGB(pool.used_gb)}，达到停机线 {formatGB(pool.stop_gb)}；自动开机、定时开机与保活已暂停。
          <div className="callout__actions"><button type="button" className="btn btn--danger btn--sm" onClick={() => setGuardResetOpen(true)}><ShieldAlert size={15} />解除熔断</button></div>
        </Callout>
      )}
      {pool.protection_status === 'overridden' && (
        <Callout tone="warn" title="本月已临时放行">
          本账期剩余时间不再自动熔断。<div className="callout__actions"><button type="button" className="btn btn--soft btn--sm" onClick={() => void guardOp('rearm')}><ShieldCheck size={15} />重新布防</button></div>
        </Callout>
      )}
      {pool.is_stale && <Callout tone="warn" title="流量数据已过期">{pool.last_error ? `最近错误：${pool.last_error}。` : '尚未成功获取当前账期的流量数据。'}自动开机与保活在数据恢复前不会执行。</Callout>}
      {inst.manual_hold && <Callout tone="info" title="人工停机 · 自动任务暂停">自动计划与保活不会拉起该实例；手动开机后会恢复自动任务。</Callout>}
      {inst.last_error && <Callout tone="warn" title="最近一次云 API 错误">{inst.last_error}</Callout>}

      <div className="detail-grid">
        <div className="detail-main">
          <section className="panel traffic-panel traffic-panel--compact">
            <header className="traffic-panel__head">
              <div><div className="eyebrow">SHARED TRAFFIC POOL · {pool.billing_month || '—'}</div><h2>{pool.name}</h2></div>
              <button type="button" className="btn btn--ghost btn--sm" onClick={() => setEditPool(pool)}><Settings2 size={14} />流量池设置</button>
            </header>
            <div className="traffic-panel__main">
              <div className="traffic-panel__gauge"><GaugeRing percentage={pool.percentage} usedGB={pool.used_gb} quotaGB={pool.quota_gb} tone={guardTone} size={192} label="账号流量池" /></div>
              <div className="traffic-panel__metrics">
                <div className="metric-block"><span>剩余额度</span><strong>{formatGB(pool.remaining_gb)}</strong><small>额度 {formatGB(pool.quota_gb, 0)}</small></div>
                <div className="metric-block"><span>预警 / 停机线</span><strong>{formatGB(pool.warning_gb, 1)} / {formatGB(pool.stop_gb, 1)}</strong><small>{guardModeLabel(pool.guard_mode)} · {pool.auto_recover ? '次月自动恢复开' : '次月自动恢复关'}</small></div>
                <div className="metric-block"><span>最近更新</span><strong className={pool.is_stale ? 'text-warn' : ''}>{timeAgo(pool.fetched_at)}</strong><small>{formatDateTime(pool.fetched_at)}</small></div>
              </div>
            </div>
            <div className="traffic-panel__foot">
              <div className="traffic-panel__actions">
                {pool.guard_paused ? (
                  <button type="button" className="btn btn--soft btn--sm" onClick={() => void guardOp('resume')} disabled={busy === 'guard-resume'}><ShieldCheck size={15} />恢复保护</button>
                ) : (
                  <button type="button" className="btn btn--soft btn--sm" onClick={() => void guardOp('pause')} disabled={busy === 'guard-pause'}><ShieldAlert size={15} />暂停保护</button>
                )}
                {latched && <button type="button" className="btn btn--danger btn--sm" onClick={() => setGuardResetOpen(true)}>解除熔断</button>}
              </div>
              <p className="traffic-panel__note">此用量为账号共享池用量，不单独归属于当前实例。</p>
            </div>
          </section>

          <section className="panel chart-panel">
            <div className="panel__head">
              <div><span className="eyebrow">TRAFFIC HISTORY</span><h3>流量池累计用量</h3></div>
              <div className="segmented segmented--small">
                <button type="button" className={range === '24h' ? 'is-active' : ''} onClick={() => setRange('24h')}>近 24 小时</button>
                <button type="button" className={range === 'month' ? 'is-active' : ''} onClick={() => setRange('month')}>本月</button>
              </div>
            </div>
            {historyLoading && !history ? <div className="chart-empty" style={{ height: 248 }}><Spinner label="加载历史…" /></div> : (
              <HistoryChart points={history?.points || []} quotaGB={pool.quota_gb} showThresholds warningGB={pool.warning_gb} stopGB={pool.stop_gb} />
            )}
            <div className="chart-legend"><span><i className="legend-dot legend-dot--accent" />累计用量</span><span><i className="legend-dot legend-dot--warn" />预警线</span><span><i className="legend-dot legend-dot--danger" />停机线</span></div>
          </section>

          <section className="panel">
            <div className="panel__head"><div><span className="eyebrow">INSTANCE INFO</span><h3>实例信息</h3></div></div>
            <InstanceInfoGrid instance={inst} />
          </section>
        </div>

        <aside className="side-stack">
          <section className="panel">
            <div className="panel__head"><div><span className="eyebrow">AUTOMATION</span><h3>自动化与保护</h3></div></div>
            <div className="auto-list">
              <div className="auto-item">
                <span className="auto-item__icon"><CalendarClock size={17} /></span>
                <div><strong>定时开关机</strong><small>{scheduleSummary(inst)}</small></div>
                <StatusPill tone={inst.schedule_enabled ? 'ok' : 'muted'}>{inst.schedule_enabled ? '启用' : '关闭'}</StatusPill>
              </div>
              <div className="auto-item">
                <span className="auto-item__icon"><Zap size={17} /></span>
                <div><strong>抢占式保活</strong><small>{inst.keepalive_enabled ? (inst.keepalive_failures > 0 ? `连续失败 ${inst.keepalive_failures} 次，退避重试中` : '实例意外停止时尝试拉起') : '未启用'}</small></div>
                <StatusPill tone={inst.keepalive_enabled ? (inst.keepalive_failures >= 3 ? 'warn' : 'ok') : 'muted'}>{inst.keepalive_enabled ? '启用' : '关闭'}</StatusPill>
              </div>
              <div className="auto-item">
                <span className="auto-item__icon"><ShieldCheck size={17} /></span>
                <div><strong>熔断自动关机</strong><small>{inst.guard_auto_stop ? `停机模式：${stopModeLabel(inst.stop_mode)}` : '不参与流量池熔断关机'}</small></div>
                <StatusPill tone={inst.guard_auto_stop ? 'ok' : 'muted'}>{inst.guard_auto_stop ? '参与' : '排除'}</StatusPill>
              </div>
              <div className="auto-item">
                <span className="auto-item__icon"><Clock3 size={17} /></span>
                <div><strong>停机 / 人工状态</strong><small>{inst.manual_hold ? '人工停机中，自动任务已暂停' : '自动任务可正常运行'}</small></div>
                <StatusPill tone={inst.manual_hold ? 'warn' : 'muted'}>{inst.manual_hold ? '人工停机' : '正常'}</StatusPill>
              </div>
            </div>
            <button type="button" className="btn btn--soft btn--block" onClick={() => setEditInst(inst)}><Settings2 size={15} />编辑自动化设置</button>
          </section>

          <section className="panel">
            <div className="panel__head"><div><span className="eyebrow">BILLING · {billing?.billing_cycle || '本月'}</span><h3>费用信息</h3></div></div>
            <div className="billing-mini__grid billing-mini__grid--single">
              <div><span><Wallet size={14} />账号余额</span><strong>{formatMoney(billing?.balance, billing?.currency)}</strong></div>
              <div><span><IdCard size={14} />实例本月账单</span><strong>{formatMoney(instBilling?.amount, billing?.currency)}</strong></div>
              <div><span><Wallet size={14} />CDT 本月账单</span><strong>{formatMoney(billing?.cdt_bill, billing?.currency)}</strong></div>
            </div>
            <p className="muted small-note">当月账单仅供参考，最终以阿里云费用中心为准。</p>
          </section>

          <EventsPreview instanceID={inst.id} poolID={inst.pool_id} title="实例事件" limit={5} />

          <section className="panel danger-zone">
            <div><strong>移除管理</strong><small>仅删除面板中的实例配置与历史展示，不会停止或释放阿里云上的实例。</small></div>
            <button type="button" className="btn btn--danger btn--sm" onClick={() => setConfirm({ kind: 'delete' })}><Trash2 size={14} />从面板移除</button>
          </section>
        </aside>
      </div>

      <InstanceSettingsModal open={Boolean(editInst)} instance={editInst} onClose={() => setEditInst(null)} onSaved={() => void refreshOverview(true)} />
      <PoolSettingsModal open={Boolean(editPool)} pool={editPool} onClose={() => setEditPool(null)} onSaved={() => void refreshOverview(true)} />
      <NetworkModal open={networkOpen} instance={inst} onClose={() => setNetworkOpen(false)} />
      <GuardResetModal open={guardResetOpen} pool={pool} onClose={() => setGuardResetOpen(false)} onDone={() => void refreshOverview(true)} />
      <ConfirmDialog
        open={Boolean(confirm)}
        title={confirm?.kind === 'delete' ? `从面板移除实例 ${inst.name}？` : confirm?.kind === 'stale-start' ? '流量数据已过期，仍要开机？' : `确认关闭实例 ${inst.name}？`}
        description={confirm?.kind === 'delete' ? '该实例将不再被监控；如果需要重新管理，必须重新添加。云上 ECS 实例、网络与计费不受影响。' : confirm?.kind === 'stale-start' ? '当前流量数据不是最新状态，自动保护判断可能不准确。' : '将调用阿里云 StopInstance 并进入人工停机状态；自动计划与保活不会将其拉起，直到你手动开机。'}
        confirmLabel={confirm?.kind === 'delete' ? '确认移除' : confirm?.kind === 'stale-start' ? '仍然开机' : '确认关机'}
        tone={confirm?.kind === 'stale-start' ? 'primary' : 'danger'}
        busy={confirmBusy}
        onConfirm={() => void executeConfirm()}
        onCancel={() => { if (!confirmBusy) setConfirm(null) }}
      >
        {confirm?.kind === 'stop' && (
          <div className="confirm-summary">
            <div><span>停机模式</span><strong>{stopModeLabel(inst.stop_mode)}</strong></div>
            <div><span>实例</span><code>{inst.instance_id}</code></div>
            <div><span>地域</span><span>{regionLabel(inst.region_id)}</span></div>
          </div>
        )}
        {confirm?.kind === 'delete' && (
          <div className="confirm-summary">
            <div><span>实例</span><code>{inst.instance_id}</code></div>
            <div><span>公开别名</span><span>{inst.public_alias}</span></div>
            <div><span>流量警告</span><span>移除后不再自动止损</span></div>
          </div>
        )}
        {confirm?.kind === 'stale-start' && <Callout tone="warn"><AlertTriangle size={15} /> 开机指令发送后，后台会继续拉取最新流量；若实际已超过停机线，可能很快再次熔断。</Callout>}
      </ConfirmDialog>
    </div>
  )
}
