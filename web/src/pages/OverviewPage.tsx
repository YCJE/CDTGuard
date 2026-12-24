import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  Activity, AlertTriangle, ArrowRight, CalendarClock, CheckCircle2, ChevronRight, Clock3, Cloud, Coins,
  Eye, Gauge, Layers, Pause, Play, Plus, Power, RefreshCw, Search, Server,
  Settings2, ShieldAlert, ShieldCheck, Wallet, XCircle, Zap,
} from 'lucide-react'
import { apiGet, apiPost, errorMessage, waitJob } from '../api'
import { AccountWizard } from '../components/AccountWizard'
import { GaugeRing } from '../components/GaugeRing'
import { HistoryChart } from '../components/HistoryChart'
import { AddInstanceModal, BatchSettingsModal, GuardResetModal, InstanceSettingsModal, NetworkModal, PoolSettingsModal, stopModeText } from '../components/SettingsModals'
import { Callout, ConfirmDialog, EmptyState, Modal, ProgressBar, Spinner, StatusPill } from '../components/ui'
import { useApp } from '../state'
import type { BatchResult, BillingView, EventItem, HistoryResponse, InstanceView, Job, PoolView } from '../types'
import {
  formatDateTime, formatGB, formatMoney, formatPercent, guardModeLabel, poolFreshness, protectionLabel, protectionTone,
  regionLabel, shortScopeLabel, statusLabel, statusTone, stopModeLabel, timeAgo,
} from '../utils'

type ConfirmState = {
  title: string
  description?: string
  confirmLabel: string
  tone?: 'primary' | 'danger'
  body?: ReactNode
  run: () => Promise<boolean>
} | null

type PendingMap = Record<string, boolean>

function gaugeToneForPool(pool: PoolView): 'accent' | 'warn' | 'danger' | 'ok' | 'muted' {
  if (pool.protection_status === 'latched') return 'danger'
  if (pool.protection_status === 'stale' || pool.protection_status === 'paused' || pool.protection_status === 'disabled') return 'muted'
  if (pool.percentage >= 90 || pool.protection_status === 'warning') return 'warn'
  return 'accent'
}

export function OverviewPage() {
  const { overview, overviewLoading, refreshOverview, toast, navigate } = useApp()
  const [accountWizardOpen, setAccountWizardOpen] = useState(false)
  const [poolEdit, setPoolEdit] = useState<PoolView | null>(null)
  const [instanceEdit, setInstanceEdit] = useState<InstanceView | null>(null)
  const [networkInst, setNetworkInst] = useState<InstanceView | null>(null)
  const [guardResetPool, setGuardResetPool] = useState<PoolView | null>(null)
  const [addInstancePool, setAddInstancePool] = useState<PoolView | null>(null)
  const [batchSettingsOpen, setBatchSettingsOpen] = useState(false)
  const [confirm, setConfirm] = useState<ConfirmState>(null)
  const [confirmBusy, setConfirmBusy] = useState(false)
  const [pending, setPending] = useState<PendingMap>({})
  const [selectedIDs, setSelectedIDs] = useState<Set<number>>(new Set())
  const [batchResult, setBatchResult] = useState<BatchResult | null>(null)

  const instances = overview?.instances || []
  const pools = overview?.pools || []

  useEffect(() => {
    setSelectedIDs((current) => {
      const existing = new Set(instances.map((i) => i.id))
      const next = new Set(Array.from(current).filter((id) => existing.has(id)))
      return next.size === current.size ? current : next
    })
  }, [instances])

  const setPendingKey = (key: string, value: boolean) => {
    setPending((current) => {
      const next = { ...current }
      if (value) next[key] = true
      else delete next[key]
      return next
    })
  }

  const runJob = useCallback(async (key: string, start: () => Promise<Job>, successMessage: (job: Job) => string): Promise<boolean> => {
    setPendingKey(key, true)
    try {
      const job = await start()
      const done = await waitJob(job.id)
      if (done.status === 'failed') throw new Error(done.error || '任务执行失败')
      toast(successMessage(done), 'success')
      await refreshOverview(true)
      return true
    } catch (err) {
      toast(errorMessage(err), 'error')
      return false
    } finally {
      setPendingKey(key, false)
    }
  }, [refreshOverview, toast])

  const confirmAction = async () => {
    if (!confirm) return
    setConfirmBusy(true)
    try {
      const ok = await confirm.run()
      if (ok) setConfirm(null)
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setConfirmBusy(false)
    }
  }

  const refreshPool = (pool: PoolView) => {
    void runJob(`pool-refresh-${pool.id}`, () => apiPost<Job>(`/api/v1/pools/${pool.id}/refresh`), () => '流量与实例状态已刷新')
  }

  const refreshInstance = (inst: InstanceView) => {
    void runJob(`inst-refresh-${inst.id}`, () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/refresh`), () => '实例状态已刷新')
  }

  const startInstance = (inst: InstanceView) => {
    if (inst.pool_protection_status === 'latched') {
      toast('流量池处于熔断锁存状态，请先解除熔断或选择本月放行', 'error')
      return
    }
    const submit = () => runJob(`inst-action-${inst.id}`, () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/start`, { allow_stale: inst.pool_stale }), () => '开机指令已发送，等待实例启动')
    if (inst.pool_stale) {
      setConfirm({
        title: '流量数据已过期，仍要开机？',
        description: '当前流量池的数据不是最新状态，自动判断可能不准确。',
        confirmLabel: '仍然开机',
        tone: 'primary',
        body: <Callout tone="warn">开机指令发送后，后台任务会继续拉取流量数据。若实际已超过停机线，可能很快被再次熔断。</Callout>,
        run: submit,
      })
      return
    }
    void submit()
  }

  const stopInstance = (inst: InstanceView) => {
    setConfirm({
      title: `确认关闭实例 ${inst.name}？`,
      description: '将调用阿里云 StopInstance 并进入“人工停机”状态，自动计划与保活不会将其拉起，直到你手动开机。',
      confirmLabel: '确认关机',
      tone: 'danger',
      body: (
        <div className="confirm-summary">
          <div><span>停机模式</span><strong>{stopModeLabel(inst.stop_mode)}</strong></div>
          <div><span>实例</span><code>{inst.instance_id}</code></div>
          <div><span>地域</span><span>{regionLabel(inst.region_id)}</span></div>
        </div>
      ),
      run: () => runJob(`inst-action-${inst.id}`, () => apiPost<Job>(`/api/v1/instances/${inst.id}/actions/stop`), () => '关机指令已发送，等待实例停止'),
    })
  }

  const guardOperation = async (pool: PoolView, op: 'pause' | 'resume' | 'rearm') => {
    setPendingKey(`guard-${op}-${pool.id}`, true)
    try {
      await apiPost(`/api/v1/pools/${pool.id}/guard/${op}`)
      toast(op === 'pause' ? '已暂停流量保护评估' : op === 'resume' ? '已恢复流量保护评估' : '已重新布防，正在重新评估', 'success')
      await refreshOverview(true)
      if (op === 'rearm' || op === 'resume') void runJob(`pool-refresh-${pool.id}`, () => apiPost<Job>(`/api/v1/pools/${pool.id}/refresh`), () => '已重新评估流量池')
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setPendingKey(`guard-${op}-${pool.id}`, false)
    }
  }

  const runBatch = async (action: 'refresh' | 'start' | 'stop', ids: number[]): Promise<boolean> => {
    if (ids.length === 0) return false
    const key = `batch-${action}`
    setPendingKey(key, true)
    try {
      const body: Record<string, unknown> = { action, instance_ids: ids }
      if (action === 'stop') body.confirm = true
      const job = await apiPost<Job>('/api/v1/batches', body)
      // Large batches (up to 200 instances) can legitimately take several minutes.
      const done = await waitJob(job.id, undefined, 600000)
      if (done.status === 'failed') throw new Error(done.error || '批量任务执行失败')
      let parsed: BatchResult | null = null
      try { parsed = JSON.parse(done.result || '{}') as BatchResult } catch { parsed = null }
      if (parsed) {
        const s = parsed.summary
        const label = action === 'refresh' ? '批量刷新' : action === 'start' ? '批量开机' : '批量关机'
        if (s.failed > 0 || s.skipped > 0) {
          setBatchResult(parsed)
        } else {
          toast(`${label}完成：成功 ${s.completed} 台`, 'success')
        }
      } else {
        toast('批量任务已完成', 'success')
      }
      if (action === 'stop' || action === 'start') setSelectedIDs(new Set())
      await refreshOverview(true)
      return true
    } catch (err) {
      toast(errorMessage(err), 'error')
      return false
    } finally {
      setPendingKey(key, false)
    }
  }

  if (!overview) {
    return (
      <div className="page-stack">
        <div className="panel">
          {overviewLoading
            ? <div className="chart-empty" style={{ height: 220 }}><Spinner size={22} label="正在加载概览…" /></div>
            : (
              <EmptyState
                icon={<RefreshCw size={26} />}
                title="概览尚未加载"
                description="无法读取当前状态，请确认服务运行正常后重试。"
                action={<button type="button" className="btn btn--primary" onClick={() => void refreshOverview(true)}>重新加载</button>}
              />
            )}
        </div>
      </div>
    )
  }

  if (pools.length === 0) {
    return (
      <div className="page-stack">
        <EmptyOnboarding onOpen={() => setAccountWizardOpen(true)} />
        <AccountWizard open={accountWizardOpen} onClose={() => setAccountWizardOpen(false)} onCreated={() => void refreshOverview(true)} />
      </div>
    )
  }

  const selectedInstances = instances.filter((i) => selectedIDs.has(i.id))

  return (
    <div className="page-stack">
      {overview.panel_mode === 'single' ? (
        <SingleDashboard
          pool={pools[0]}
          instances={instances.filter((i) => i.pool_id === pools[0].id)}
          pending={pending}
          onRefreshPool={() => refreshPool(pools[0])}
          onEditPool={() => setPoolEdit(pools[0])}
          onGuardReset={() => setGuardResetPool(pools[0])}
          onGuardOp={(op) => void guardOperation(pools[0], op)}
          onStart={startInstance}
          onStop={stopInstance}
          onRefreshInst={refreshInstance}
          onEditInst={(inst) => setInstanceEdit(inst)}
          onAddInstance={() => setAddInstancePool(pools[0])}
          onShowNetwork={(inst) => setNetworkInst(inst)}
          onOpenDetail={(inst) => navigate(`/instances/${inst.id}`)}
          onGoBilling={() => navigate('/billing')}
        />
      ) : (
        <MultiDashboard
          pools={pools}
          instances={instances}
          selectedIDs={selectedIDs}
          setSelectedIDs={setSelectedIDs}
          pending={pending}
          onAddAccount={() => setAccountWizardOpen(true)}
          onRefreshPool={refreshPool}
          onEditPool={(pool) => setPoolEdit(pool)}
          onAddInstance={(pool) => setAddInstancePool(pool)}
          onGuardReset={(pool) => setGuardResetPool(pool)}
          onGuardOp={(pool, op) => void guardOperation(pool, op)}
          onStart={startInstance}
          onStop={stopInstance}
          onRefreshInst={refreshInstance}
          onEditInst={(inst) => setInstanceEdit(inst)}
          onShowNetwork={(inst) => setNetworkInst(inst)}
          onOpenDetail={(inst) => navigate(`/instances/${inst.id}`)}
          onBatchRefresh={() => void runBatch('refresh', Array.from(selectedIDs))}
          onBatchStart={() => void runBatch('start', Array.from(selectedIDs))}
          onBatchStop={() => {
            const ids = Array.from(selectedIDs)
            setConfirm({
              title: `批量关闭 ${ids.length} 个实例？`,
              description: '所有选中实例将调用阿里云 StopInstance，并进入人工停机状态；自动计划与保活不会将其拉起。',
              confirmLabel: `确认关闭 ${ids.length} 个实例`,
              tone: 'danger',
              body: (
                <div className="batch-confirm-list">
                  {instances.filter((i) => selectedIDs.has(i.id)).map((inst) => (
                    <div key={inst.id}><span>{inst.name}</span><code>{stopModeLabel(inst.stop_mode)}</code></div>
                  ))}
                </div>
              ),
              run: () => runBatch('stop', ids),
            })
          }}
          onBatchSettings={() => setBatchSettingsOpen(true)}
          onClearSelection={() => setSelectedIDs(new Set())}
        />
      )}

      <AccountWizard open={accountWizardOpen} onClose={() => setAccountWizardOpen(false)} onCreated={() => void refreshOverview(true)} />
      <PoolSettingsModal open={Boolean(poolEdit)} pool={poolEdit} onClose={() => setPoolEdit(null)} onSaved={() => void refreshOverview(true)} />
      <InstanceSettingsModal open={Boolean(instanceEdit)} instance={instanceEdit} onClose={() => setInstanceEdit(null)} onSaved={() => void refreshOverview(true)} />
      <NetworkModal open={Boolean(networkInst)} instance={networkInst} onClose={() => setNetworkInst(null)} />
      <GuardResetModal open={Boolean(guardResetPool)} pool={guardResetPool} onClose={() => setGuardResetPool(null)} onDone={() => void refreshOverview(true)} />
      <AddInstanceModal
        open={Boolean(addInstancePool)}
        pool={addInstancePool}
        existingCloudIDs={instances.filter((i) => i.pool_id === addInstancePool?.id).map((i) => i.instance_id)}
        onClose={() => setAddInstancePool(null)}
        onAdded={() => void refreshOverview(true)}
      />
      <BatchSettingsModal open={batchSettingsOpen} instanceIDs={selectedInstances.map((i) => i.id)} onClose={() => setBatchSettingsOpen(false)} onDone={() => { setSelectedIDs(new Set()); void refreshOverview(true) }} />
      <ConfirmDialog
        open={Boolean(confirm)}
        title={confirm?.title || ''}
        description={confirm?.description}
        confirmLabel={confirm?.confirmLabel || '确认'}
        tone={confirm?.tone || 'primary'}
        busy={confirmBusy}
        onConfirm={() => void confirmAction()}
        onCancel={() => { if (!confirmBusy) setConfirm(null) }}
      >
        {confirm?.body}
      </ConfirmDialog>
      <Modal open={Boolean(batchResult)} onClose={() => setBatchResult(null)} title="批量操作结果" subtitle={batchResult ? `成功 ${batchResult.summary.completed} · 跳过 ${batchResult.summary.skipped} · 失败 ${batchResult.summary.failed}` : ''} size="md"
        footer={<button type="button" className="btn btn--primary" onClick={() => setBatchResult(null)}>知道了</button>}>
        <div className="batch-result-list">
          {batchResult?.items.map((item) => (
            <div key={item.instance_id} className={`batch-result-item batch-result-item--${item.status}`}>
              {item.status === 'completed' ? <CheckCircle2 size={17} /> : item.status === 'skipped' ? <Clock3 size={17} /> : <XCircle size={17} />}
              <div><strong>{item.name || `#${item.instance_id}`}</strong><small>{item.message}</small></div>
              <StatusPill tone={item.status === 'completed' ? 'ok' : item.status === 'skipped' ? 'warn' : 'danger'}>{item.status === 'completed' ? '成功' : item.status === 'skipped' ? '跳过' : '失败'}</StatusPill>
            </div>
          ))}
        </div>
      </Modal>
    </div>
  )
}

// ---------- Empty onboarding ----------

function EmptyOnboarding({ onOpen }: { onOpen: () => void }) {
  const { settings, navigate } = useApp()
  return (
    <section className="onboarding-hero panel">
      <div className="onboarding-hero__glow" aria-hidden="true" />
      <div className="onboarding-hero__body">
        <span className="eyebrow">GET STARTED</span>
        <h1>接入你的第一个阿里云账号</h1>
        <p>添加 RAM 用户的 AccessKey，选择要托管的 ECS 实例并设置流量池额度与停机线。凭据会加密保存在本机，面板不会在页面请求中同步调用阿里云。</p>
        <div className="onboarding-steps">
          <div><span>01</span><strong>校验 AccessKey</strong><small>仅授予 CDT 查询、ECS 查询/启停与可选 BSS 只读权限</small></div>
          <div><span>02</span><strong>设置流量池</strong><small>账号共享池额度、预警线、停机线与次月恢复</small></div>
          <div><span>03</span><strong>开始守卫</strong><small>后台异步拉取流量，达到停机线自动关机并锁存</small></div>
        </div>
        <div className="onboarding-actions">
          <button type="button" className="btn btn--primary btn--lg" onClick={onOpen}><Plus size={17} />添加云账号</button>
          <button type="button" className="btn btn--ghost btn--lg" onClick={() => navigate('/settings')}><Settings2 size={16} />{settings?.panel_mode === 'single' ? '查看设置' : '先配置通知与公开页'}</button>
        </div>
      </div>
    </section>
  )
}

// ---------- Single dashboard ----------

function useBillingSummary(accountID: number | undefined, reloadToken?: string) {
  const [billing, setBilling] = useState<BillingView | null>(null)
  useEffect(() => {
    let cancelled = false
    apiGet<BillingView>('/api/v1/billing')
      .then((data) => { if (!cancelled) setBilling(data) })
      .catch(() => { /* billing is optional on dashboard */ })
    return () => { cancelled = true }
  }, [accountID, reloadToken])
  return billing?.accounts.find((a) => a.account_id === accountID)
}

function SingleDashboard({ pool, instances, pending, onRefreshPool, onEditPool, onGuardReset, onGuardOp, onStart, onStop, onRefreshInst, onEditInst, onAddInstance, onShowNetwork, onOpenDetail, onGoBilling }: {
  pool: PoolView
  instances: InstanceView[]
  pending: PendingMap
  onRefreshPool: () => void
  onEditPool: () => void
  onGuardReset: () => void
  onGuardOp: (op: 'pause' | 'resume' | 'rearm') => void
  onStart: (inst: InstanceView) => void
  onStop: (inst: InstanceView) => void
  onRefreshInst: (inst: InstanceView) => void
  onEditInst: (inst: InstanceView) => void
  onAddInstance: () => void
  onShowNetwork: (inst: InstanceView) => void
  onOpenDetail: (inst: InstanceView) => void
  onGoBilling: () => void
}) {
  const inst = instances[0]
  const [range, setRange] = useState<'24h' | 'month'>('month')
  const [history, setHistory] = useState<HistoryResponse | null>(null)
  const [historyLoading, setHistoryLoading] = useState(false)
  const historySeq = useRef(0)
  const billing = useBillingSummary(pool.account_id, pool.fetched_at)
  const fresh = poolFreshness(pool)
  const latched = pool.protection_status === 'latched'
  const transitioning = inst && (inst.status === 'Starting' || inst.status === 'Stopping')
  const refreshing = Boolean(pending[`pool-refresh-${pool.id}`] || (inst && pending[`inst-refresh-${inst.id}`]))
  const actionBusy = inst ? Boolean(pending[`inst-action-${inst.id}`]) : false

  const loadHistory = useCallback(async (instID: number, nextRange: '24h' | 'month') => {
    const seq = ++historySeq.current
    setHistoryLoading(true)
    try {
      const data = await apiGet<HistoryResponse>(`/api/v1/instances/${instID}/history?range=${nextRange}`)
      if (historySeq.current === seq) setHistory(data)
    } catch {
      if (historySeq.current === seq) setHistory(null)
    } finally {
      if (historySeq.current === seq) setHistoryLoading(false)
    }
  }, [])

  useEffect(() => {
    if (!inst) return
    void loadHistory(inst.id, range)
  }, [inst?.id, range, pool.fetched_at, loadHistory])

  if (!inst) {
    return <EmptyState icon={<Server size={26} />} title="流量池下暂无实例" description="请先为流量池绑定至少一个实例。" action={<button type="button" className="btn btn--primary" onClick={onAddInstance}><Plus size={15} />添加实例</button>} />
  }

  return (
    <div className="page-stack">
      {latched && (
        <Callout tone="danger" title="流量熔断已触发并锁存">
          流量池已用 {formatGB(pool.used_gb)}，达到停机线 {formatGB(pool.stop_gb)}。自动开机、定时开机与保活均已暂停；请提高额度/停机线、解除熔断或选择本月临时放行。
          <div className="callout__actions"><button type="button" className="btn btn--danger btn--sm" onClick={onGuardReset}><ShieldAlert size={15} />解除熔断</button></div>
        </Callout>
      )}
      {pool.protection_status === 'overridden' && (
        <Callout tone="warn" title="本月已临时放行">
          本账期剩余时间不会再次自动熔断。若确认恢复保护，请点击“重新布防”。
          <div className="callout__actions"><button type="button" className="btn btn--soft btn--sm" onClick={() => onGuardOp('rearm')}><ShieldCheck size={15} />重新布防</button></div>
        </Callout>
      )}
      {pool.protection_status === 'stale' && (
        <Callout tone="warn" title="流量数据已过期">
          {pool.last_error ? `最近一次拉取失败：${pool.last_error}。` : '尚未成功获取当前账期的流量数据。'}在数据恢复前，自动开机、保活和次月恢复不会执行。
        </Callout>
      )}
      {pool.protection_status === 'paused' && (
        <Callout tone="info" title="流量保护已暂停">
          暂停期间不会触发新的熔断；已有熔断锁存仍会阻止自动开机。<div className="callout__actions"><button type="button" className="btn btn--soft btn--sm" onClick={() => onGuardOp('resume')}>恢复保护</button></div>
        </Callout>
      )}
      {inst.manual_hold && (
        <Callout tone="info" title="实例处于人工停机状态">
          自动计划与保活不会拉起该实例；点击“开机”后自动任务会恢复。
        </Callout>
      )}

      <div className="single-grid">
        <section className="panel traffic-panel">
          <header className="traffic-panel__head">
            <div>
              <div className="eyebrow">ACCOUNT SHARED TRAFFIC POOL · {pool.billing_month || '—'}</div>
              <h1>{pool.name}</h1>
              <div className="traffic-panel__chips">
                <span className="chip">{pool.account_name}</span>
                <span className="chip">{shortScopeLabel(pool.scope)}</span>
                <span className="chip chip--accent">账号共享池</span>
                <StatusPill tone={protectionTone(pool.protection_status)}>{protectionLabel(pool.protection_status)}</StatusPill>
              </div>
            </div>
            <div className="traffic-panel__head-actions">
              <button type="button" className="btn btn--ghost btn--sm" onClick={onRefreshPool} disabled={refreshing}>{refreshing ? <Spinner size={14} /> : <RefreshCw size={15} />}刷新</button>
              <button type="button" className="btn btn--ghost btn--sm" onClick={onEditPool}><Settings2 size={15} />流量池设置</button>
            </div>
          </header>

          <div className="traffic-panel__main">
            <div className="traffic-panel__gauge">
              <GaugeRing percentage={pool.percentage} usedGB={pool.used_gb} quotaGB={pool.quota_gb} tone={gaugeToneForPool(pool)} size={226} label="流量池本月已用" />
            </div>
            <div className="traffic-panel__metrics">
              <div className="metric-block">
                <span>剩余额度</span>
                <strong>{formatGB(pool.remaining_gb)}</strong>
                <small>{pool.percentage >= 100 ? '已超出额度' : `约占额度 ${formatPercent(100 - pool.percentage)}`}</small>
              </div>
              <div className="metric-block">
                <span>预警线 / 停机线</span>
                <strong>{formatGB(pool.warning_gb, 1)} <em>/</em> {formatGB(pool.stop_gb, 1)}</strong>
                <small>{guardModeLabel(pool.guard_mode)} · 预警 {formatPercent(pool.quota_gb ? (pool.warning_gb / pool.quota_gb) * 100 : 0)} · 停机 {formatPercent(pool.quota_gb ? (pool.stop_gb / pool.quota_gb) * 100 : 0)}</small>
              </div>
              <div className="metric-block">
                <span>数据更新时间</span>
                <strong className={fresh.stale ? 'text-warn' : ''}>{timeAgo(pool.fetched_at)}</strong>
                <small>{pool.fetched_at ? formatDateTime(pool.fetched_at) : '尚未成功获取'} · 统计可能存在延迟</small>
              </div>
            </div>
          </div>

          <div className="threshold-track" aria-hidden="true">
            <div className="threshold-track__bar">
              <span className={`threshold-track__fill threshold-track__fill--${gaugeToneForPool(pool)}`} style={{ width: `${Math.min(100, pool.percentage)}%` }} />
              <i className="threshold-mark threshold-mark--warn" style={{ left: `${Math.min(100, pool.quota_gb ? (pool.warning_gb / pool.quota_gb) * 100 : 0)}%` }} title="预警线" />
              <i className="threshold-mark threshold-mark--stop" style={{ left: `${Math.min(100, pool.quota_gb ? (pool.stop_gb / pool.quota_gb) * 100 : 0)}%` }} title="停机线" />
            </div>
            <div className="threshold-track__legend"><span>0</span><span>预警 {formatGB(pool.warning_gb, 1)}</span><span>停机 {formatGB(pool.stop_gb, 1)}</span><span>额度 {formatGB(pool.quota_gb, 0)}</span></div>
          </div>

          <footer className="traffic-panel__foot">
            <div className="traffic-panel__actions">
              {inst.status === 'Running' || inst.status === 'Stopping' ? (
                <button type="button" className="btn btn--danger" onClick={() => onStop(inst)} disabled={actionBusy || transitioning}>{actionBusy ? <Spinner size={15} /> : <Power size={16} />}关机</button>
              ) : (
                <button type="button" className="btn btn--primary" onClick={() => onStart(inst)} disabled={actionBusy || transitioning || latched} title={latched ? '熔断锁存期间不能开机' : undefined}>{actionBusy ? <Spinner size={15} /> : <Play size={16} />}开机</button>
              )}
              {pool.guard_paused ? (
                <button type="button" className="btn btn--soft" onClick={() => onGuardOp('resume')} disabled={Boolean(pending[`guard-resume-${pool.id}`])}><ShieldCheck size={16} />恢复保护</button>
              ) : (
                <button type="button" className="btn btn--soft" onClick={() => onGuardOp('pause')} disabled={Boolean(pending[`guard-pause-${pool.id}`])}><Pause size={16} />暂停保护</button>
              )}
              <button type="button" className="btn btn--ghost" onClick={() => onShowNetwork(inst)}><Eye size={16} />查看 IP</button>
            </div>
            <p className="traffic-panel__note"><ShieldCheck size={14} />流量池为账号共享额度；{pool.auto_recover ? '已开启次月自动恢复。' : '次月自动恢复未开启。'}</p>
          </footer>
        </section>

        <aside className="side-stack">
          <section className="panel instance-mini">
            <div className="panel__head">
              <div><span className="eyebrow">PRIMARY INSTANCE</span><h3>{inst.name}</h3></div>
              <StatusPill tone={statusTone(inst.status)} pulsing={inst.status === 'Running'}>{statusLabel(inst.status)}</StatusPill>
            </div>
            <p className="instance-mini__alias">公开别名：<strong>{inst.public_alias}</strong></p>
            <div className="instance-mini__rows">
              <div><span>实例 ID</span><code>{inst.instance_id}</code></div>
              <div><span>地域</span><span>{regionLabel(inst.region_id)}</span></div>
              <div><span>规则</span><span>{[inst.instance_type, stopModeText(inst)].filter(Boolean).join(' · ')}</span></div>
              <div><span>定时计划</span><span>{inst.schedule_enabled ? (inst.schedule_mode === 'advanced' ? 'Cron 进阶计划' : `${inst.start_time} 开 · ${inst.stop_time} 关`) : '未启用'}</span></div>
              <div><span>抢占式保活</span><span>{inst.keepalive_enabled ? '已启用' : '未启用'}</span></div>
              <div><span>熔断自动关机</span><span>{inst.guard_auto_stop ? '参与' : '已排除'}</span></div>
            </div>
            {inst.last_error && <Callout tone="warn">{inst.last_error}</Callout>}
            <div className="instance-mini__actions">
              <button type="button" className="btn btn--soft btn--sm" onClick={() => onEditInst(inst)}><Settings2 size={14} />实例设置</button>
              <button type="button" className="btn btn--ghost btn--sm" onClick={() => onRefreshInst(inst)} disabled={Boolean(pending[`inst-refresh-${inst.id}`])}>{pending[`inst-refresh-${inst.id}`] ? <Spinner size={14} /> : <RefreshCw size={14} />}刷新状态</button>
              <button type="button" className="btn btn--ghost btn--sm" onClick={() => onOpenDetail(inst)}>完整详情<ChevronRight size={14} /></button>
            </div>
          </section>

          <section className="panel billing-mini">
            <div className="panel__head">
              <div><span className="eyebrow">BILLING · {billing?.billing_cycle || '本月'}</span><h3>费用与账单</h3></div>
              <button type="button" className="btn btn--ghost btn--sm" onClick={onGoBilling}>账单页<ArrowRight size={14} /></button>
            </div>
            {billing ? (
              <div className="billing-mini__grid">
                <div><span><Wallet size={14} />账户余额</span><strong>{formatMoney(billing.balance, billing.currency)}</strong></div>
                <div><span><Coins size={14} />CDT 本月账单</span><strong>{formatMoney(billing.cdt_bill, billing.currency)}</strong></div>
                <div><span><Server size={14} />实例本月账单</span><strong>{formatMoney(billing.total_instance_cost, billing.currency)}</strong></div>
              </div>
            ) : (
              <p className="muted">账单将在后台缓存后展示，也可前往账单页手动刷新。</p>
            )}
            {(billing?.balance_error || billing?.cdt_bill_error || billing?.instance_bill_error) && (
              <p className="billing-mini__error"><AlertTriangle size={14} />部分账单未获取到，请检查 RAM 的 BSS 只读权限。</p>
            )}
          </section>
        </aside>
      </div>

      <div className="two-col-grid">
        <section className="panel chart-panel">
          <div className="panel__head">
            <div><span className="eyebrow">TRAFFIC HISTORY</span><h3>流量池累计用量</h3></div>
            <div className="segmented segmented--small">
              <button type="button" className={range === '24h' ? 'is-active' : ''} onClick={() => setRange('24h')}>近 24 小时</button>
              <button type="button" className={range === 'month' ? 'is-active' : ''} onClick={() => setRange('month')}>本月</button>
            </div>
          </div>
          {historyLoading && !history ? <div className="chart-empty" style={{ height: 248 }}><Spinner label="加载历史数据…" /></div> : (
            <HistoryChart points={history?.points || []} quotaGB={pool.quota_gb} showThresholds warningGB={pool.warning_gb} stopGB={pool.stop_gb} />
          )}
          <div className="chart-legend">
            <span><i className="legend-dot legend-dot--accent" />累计用量</span>
            <span><i className="legend-dot legend-dot--warn" />预警线</span>
            <span><i className="legend-dot legend-dot--danger" />停机线</span>
            <span className="chart-legend__note">{history?.billing_month ? `账期 ${history.billing_month}（北京时间自然月）` : ''}</span>
          </div>
        </section>
        <EventsPreview poolID={pool.id} instanceID={inst.id} title="最近事件" />
      </div>
    </div>
  )
}

// ---------- Multi dashboard ----------

function MultiDashboard({ pools, instances, selectedIDs, setSelectedIDs, pending, onAddAccount, onRefreshPool, onEditPool, onAddInstance, onGuardReset, onGuardOp, onStart, onStop, onRefreshInst, onEditInst, onShowNetwork, onOpenDetail, onBatchRefresh, onBatchStart, onBatchStop, onBatchSettings, onClearSelection }: {
  pools: PoolView[]
  instances: InstanceView[]
  selectedIDs: Set<number>
  setSelectedIDs: (next: Set<number>) => void
  pending: PendingMap
  onAddAccount: () => void
  onRefreshPool: (pool: PoolView) => void
  onEditPool: (pool: PoolView) => void
  onAddInstance: (pool: PoolView) => void
  onGuardReset: (pool: PoolView) => void
  onGuardOp: (pool: PoolView, op: 'pause' | 'resume' | 'rearm') => void
  onStart: (inst: InstanceView) => void
  onStop: (inst: InstanceView) => void
  onRefreshInst: (inst: InstanceView) => void
  onEditInst: (inst: InstanceView) => void
  onShowNetwork: (inst: InstanceView) => void
  onOpenDetail: (inst: InstanceView) => void
  onBatchRefresh: () => void
  onBatchStart: () => void
  onBatchStop: () => void
  onBatchSettings: () => void
  onClearSelection: () => void
}) {
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<'all' | 'running' | 'stopped' | 'alert'>('all')
  const summary = useMemo(() => {
    const running = instances.filter((i) => i.status === 'Running').length
    const stopped = instances.filter((i) => i.status === 'Stopped').length
    const warning = pools.filter((p) => p.protection_status === 'warning').length
    const latched = pools.filter((p) => p.protection_status === 'latched' || p.protection_status === 'overridden').length
    const stale = pools.filter((p) => p.protection_status === 'stale').length
    const used = pools.reduce((sum, p) => sum + p.used_gb, 0)
    const quota = pools.reduce((sum, p) => sum + p.quota_gb, 0)
    return { running, stopped, warning, latched, stale, used, quota, percentage: quota > 0 ? (used / quota) * 100 : 0 }
  }, [pools, instances])

  const groups = useMemo(() => pools.map((pool) => {
    const poolInstances = instances.filter((i) => i.pool_id === pool.id)
    const keyword = query.trim().toLowerCase()
    const poolMatches = !keyword || pool.name.toLowerCase().includes(keyword) || pool.account_name.toLowerCase().includes(keyword)
    const visible = poolInstances.filter((inst) => {
      if (keyword && !poolMatches && !`${inst.name} ${inst.public_alias} ${inst.instance_id} ${inst.region_id}`.toLowerCase().includes(keyword)) return false
      if (filter === 'running' && inst.status !== 'Running') return false
      if (filter === 'stopped' && inst.status !== 'Stopped') return false
      if (filter === 'alert' && !['warning', 'latched', 'overridden', 'stale', 'paused'].includes(pool.protection_status)) return false
      return true
    })
    const keepEmptyGroup = Boolean(keyword) && poolMatches && filter === 'all'
    return { pool, instances: visible, total: poolInstances.length, hidden: visible.length === 0 && !keepEmptyGroup }
  }).filter((g) => !g.hidden), [pools, instances, query, filter])

  const visibleIDs = groups.flatMap((g) => g.instances.map((i) => i.id))
  const allVisibleSelected = visibleIDs.length > 0 && visibleIDs.every((id) => selectedIDs.has(id))
  const toggleSelectAll = () => {
    // Toggle only the currently visible subset so hidden selections made under
    // another filter are not silently wiped out.
    const next = new Set(selectedIDs)
    if (allVisibleSelected) visibleIDs.forEach((id) => next.delete(id))
    else visibleIDs.forEach((id) => next.add(id))
    setSelectedIDs(next)
  }
  const toggleOne = (id: number) => {
    const next = new Set(selectedIDs)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    setSelectedIDs(next)
  }

  return (
    <div className="page-stack">
      <div className="stat-grid stat-grid--5">
        <div className="stat-card"><span className="stat-card__icon"><Layers size={17} /></span><div><span>流量池</span><strong>{pools.length}</strong><small>{pools.filter((p) => p.account_id).length ? `${new Set(pools.map((p) => p.account_id)).size} 个云账号` : '—'}</small></div></div>
        <div className="stat-card"><span className="stat-card__icon stat-card__icon--ok"><Server size={17} /></span><div><span>实例运行</span><strong>{summary.running}<em> / {instances.length}</em></strong><small>已停止 {summary.stopped} 台</small></div></div>
        <div className="stat-card"><span className="stat-card__icon stat-card__icon--warn"><ShieldAlert size={17} /></span><div><span>预警 / 熔断</span><strong>{summary.warning}<em> / {summary.latched}</em></strong><small>{summary.stale ? `${summary.stale} 个流量池数据过期` : '数据均正常更新'}</small></div></div>
        <div className="stat-card"><span className="stat-card__icon"><Gauge size={17} /></span><div><span>流量池合计</span><strong>{formatPercent(summary.percentage)}</strong><small>{formatGB(summary.used)} / {formatGB(summary.quota, 0)}</small></div></div>
        <div className="stat-card stat-card--action"><button type="button" className="btn btn--primary" onClick={onAddAccount}><Plus size={16} />添加云账号</button><small>单账号多池 · 多机批量管理</small></div>
      </div>

      {pools.some((p) => p.protection_status === 'latched') && (
        <Callout tone="danger" title="有流量池处于熔断锁存状态">
          熔断期间相关实例的自动开机、定时开机与保活已暂停，请前往对应流量池解除熔断或提高额度/停机线。
        </Callout>
      )}

      <div className="toolbar">
        <div className="search-box"><Search size={16} /><input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="搜索实例名、别名、实例 ID、地域或流量池…" /></div>
        <div className="segmented segmented--small">
          {([['all', '全部'], ['running', '运行中'], ['stopped', '已停止'], ['alert', '需关注']] as const).map(([key, label]) => (
            <button type="button" key={key} className={filter === key ? 'is-active' : ''} onClick={() => setFilter(key)}>{label}</button>
          ))}
        </div>
        <label className="check-inline"><input type="checkbox" checked={allVisibleSelected} disabled={visibleIDs.length === 0} onChange={toggleSelectAll} /><span>全选当前可见</span></label>
      </div>

      {groups.length === 0 ? (
        <div className="panel"><EmptyState icon={<Search size={24} />} title="没有匹配的实例" description="调整搜索关键词或筛选条件后重试。" action={<button type="button" className="btn btn--soft" onClick={() => { setQuery(''); setFilter('all') }}>清除筛选</button>} /></div>
      ) : groups.map(({ pool, instances: poolInstances, total }) => (
        <section key={pool.id} className="panel pool-group">
          <header className="pool-group__head">
            <div className="pool-group__title">
              <div className="pool-group__avatar"><Cloud size={18} /></div>
              <div>
                <div className="pool-group__name"><h3>{pool.name}</h3><span className="chip">{shortScopeLabel(pool.scope)}</span><span className="chip chip--accent">账号共享池</span><StatusPill tone={protectionTone(pool.protection_status)}>{protectionLabel(pool.protection_status)}</StatusPill></div>
                <p>{pool.account_name} · {pool.billing_month || '—'} 账期 · {total} 个实例 · 数据更新 {timeAgo(pool.fetched_at)}{pool.is_stale ? '（已过期）' : ''}</p>
              </div>
            </div>
            <div className="pool-group__usage">
              <div className="pool-group__usage-text"><span>池用量</span><strong>{formatGB(pool.used_gb)} <em>/ {formatGB(pool.quota_gb, 0)}</em></strong><b>{formatPercent(pool.percentage)}</b></div>
              <ProgressBar value={pool.percentage} tone={pool.percentage >= 90 ? 'danger' : pool.percentage >= 80 ? 'warn' : 'accent'} />
              <small>停机线 {formatGB(pool.stop_gb, 1)} · {guardModeLabel(pool.guard_mode)} · {pool.auto_recover ? '次月恢复开' : '次月恢复关'}</small>
            </div>
            <div className="pool-group__actions">
              <button type="button" className="btn btn--ghost btn--sm" onClick={() => onRefreshPool(pool)} disabled={Boolean(pending[`pool-refresh-${pool.id}`])}>{pending[`pool-refresh-${pool.id}`] ? <Spinner size={14} /> : <RefreshCw size={14} />}刷新</button>
              {pool.protection_status === 'latched' ? (
                <button type="button" className="btn btn--danger btn--sm" onClick={() => onGuardReset(pool)}><ShieldAlert size={14} />解除熔断</button>
              ) : pool.protection_status === 'overridden' ? (
                <button type="button" className="btn btn--soft btn--sm" onClick={() => onGuardOp(pool, 'rearm')}><ShieldCheck size={14} />重新布防</button>
              ) : pool.guard_paused ? (
                <button type="button" className="btn btn--soft btn--sm" onClick={() => onGuardOp(pool, 'resume')}><ShieldCheck size={14} />恢复保护</button>
              ) : (
                <button type="button" className="btn btn--ghost btn--sm" onClick={() => onGuardOp(pool, 'pause')}><Pause size={14} />暂停保护</button>
              )}
              <button type="button" className="btn btn--ghost btn--sm" onClick={() => onEditPool(pool)}><Settings2 size={14} />设置</button>
              <button type="button" className="btn btn--ghost btn--sm" onClick={() => onAddInstance(pool)}><Plus size={14} />添加实例</button>
            </div>
          </header>
          {pool.last_error && <div className="pool-group__error"><AlertTriangle size={14} />最近错误：{pool.last_error}</div>}
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th className="col-check"><input type="checkbox" disabled={poolInstances.length === 0} checked={poolInstances.length > 0 && poolInstances.every((i) => selectedIDs.has(i.id))} onChange={() => {
                    const next = new Set(selectedIDs)
                    const allSelected = poolInstances.every((i) => next.has(i.id))
                    poolInstances.forEach((i) => { if (allSelected) next.delete(i.id); else next.add(i.id) })
                    setSelectedIDs(next)
                  }} aria-label={`选择 ${pool.name} 下全部实例`} /></th>
                  <th>实例</th>
                  <th>状态</th>
                  <th>自动化</th>
                  <th>熔断保护</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {poolInstances.length === 0 ? (
                  <tr><td colSpan={6} className="table-empty">该流量池下没有匹配的实例。{total === 0 ? '可以点击“添加实例”进行绑定。' : ''}</td></tr>
                ) : poolInstances.map((inst) => (
                  <InstanceRow
                    key={inst.id}
                    inst={inst}
                    selected={selectedIDs.has(inst.id)}
                    onToggle={() => toggleOne(inst.id)}
                    pending={pending}
                    onOpen={() => onOpenDetail(inst)}
                    onStart={() => onStart(inst)}
                    onStop={() => onStop(inst)}
                    onRefresh={() => onRefreshInst(inst)}
                    onEdit={() => onEditInst(inst)}
                    onNetwork={() => onShowNetwork(inst)}
                  />
                ))}
              </tbody>
            </table>
          </div>
        </section>
      ))}

      {selectedIDs.size > 0 && (
        <div className="batch-bar" role="region" aria-label="批量操作">
          <div className="batch-bar__count"><strong>{selectedIDs.size}</strong><span>个实例已选择</span></div>
          <div className="batch-bar__actions">
            <button type="button" className="btn btn--ghost btn--sm" onClick={onBatchRefresh} disabled={Boolean(pending['batch-refresh'])}>{pending['batch-refresh'] ? <Spinner size={14} /> : <RefreshCw size={14} />}刷新</button>
            <button type="button" className="btn btn--soft btn--sm" onClick={onBatchStart} disabled={Boolean(pending['batch-start'])}>{pending['batch-start'] ? <Spinner size={14} /> : <Play size={14} />}开机</button>
            <button type="button" className="btn btn--danger btn--sm" onClick={onBatchStop} disabled={Boolean(pending['batch-stop'])}>{pending['batch-stop'] ? <Spinner size={14} /> : <Power size={14} />}关机</button>
            <button type="button" className="btn btn--soft btn--sm" onClick={onBatchSettings}><Settings2 size={14} />批量设置</button>
            <button type="button" className="icon-btn" onClick={onClearSelection} aria-label="清除选择"><XCircle size={18} /></button>
          </div>
        </div>
      )}
    </div>
  )
}

const InstanceRow = function InstanceRow({ inst, selected, onToggle, pending, onOpen, onStart, onStop, onRefresh, onEdit, onNetwork }: {
  inst: InstanceView
  selected: boolean
  onToggle: () => void
  pending: PendingMap
  onOpen: () => void
  onStart: () => void
  onStop: () => void
  onRefresh: () => void
  onEdit: () => void
  onNetwork: () => void
}) {
  const transitioning = inst.status === 'Starting' || inst.status === 'Stopping'
  const latched = inst.pool_protection_status === 'latched'
  const actionBusy = Boolean(pending[`inst-action-${inst.id}`] || pending[`inst-refresh-${inst.id}`])
  const running = inst.status === 'Running'
  return (
    <tr className={selected ? 'is-selected' : ''}>
      <td className="col-check"><input type="checkbox" checked={selected} onChange={onToggle} aria-label={`选择 ${inst.name}`} /></td>
      <td>
        <button type="button" className="instance-cell" onClick={onOpen}>
          <span className={`status-orb status-orb--${statusTone(inst.status)}`} />
          <span className="instance-cell__text">
            <strong>{inst.name}</strong>
            <small>{inst.public_alias && inst.public_alias !== inst.name ? `公开别名：${inst.public_alias} · ` : ''}{inst.instance_id} · {regionLabel(inst.region_id)}</small>
          </span>
        </button>
      </td>
      <td>
        <StatusPill tone={statusTone(inst.status)} pulsing={transitioning}>{statusLabel(inst.status)}</StatusPill>
        {inst.manual_hold && <div className="row-subnote">人工停机 · 自动任务暂停</div>}
        {inst.keepalive_failures > 0 && <div className="row-subnote text-warn">保活连续失败 {inst.keepalive_failures} 次</div>}
      </td>
      <td>
        <div className="badge-row">
          <span className={`mini-badge${inst.schedule_enabled ? ' mini-badge--on' : ''}`} title={inst.schedule_enabled ? '定时计划已启用' : '未启用定时计划'}><CalendarClock size={13} />{inst.schedule_enabled ? (inst.schedule_mode === 'advanced' ? 'Cron' : `${inst.start_time}–${inst.stop_time}`) : '无计划'}</span>
          {inst.keepalive_enabled && <span className="mini-badge mini-badge--on" title="抢占式保活已启用"><Zap size={13} />保活</span>}
        </div>
        <div className="row-subnote">{stopModeLabel(inst.stop_mode)}</div>
      </td>
      <td>
        {inst.guard_auto_stop ? (
          <span className={`guard-text guard-text--${protectionTone(inst.pool_protection_status)}`}><i />{latched ? '已熔断' : '参与自动关机'}</span>
        ) : (
          <span className="guard-text guard-text--muted"><i />不参与自动关机</span>
        )}
        {!inst.cdt_eligible && <div className="row-subnote text-warn">实例不适用 CDT</div>}
      </td>
      <td className="col-actions">
        <div className="row-actions">
          {running || inst.status === 'Stopping' ? (
            <button type="button" className="btn btn--danger btn--sm" onClick={onStop} disabled={actionBusy || transitioning}>{actionBusy ? <Spinner size={13} /> : <Power size={13} />}关机</button>
          ) : (
            <button type="button" className="btn btn--soft btn--sm" onClick={onStart} disabled={actionBusy || transitioning || latched} title={latched ? '熔断锁存期间不可自动或手动开机' : undefined}>{actionBusy ? <Spinner size={13} /> : <Play size={13} />}开机</button>
          )}
          <button type="button" className="icon-btn icon-btn--sm" onClick={onNetwork} title="查看 IP" aria-label="查看 IP"><Eye size={15} /></button>
          <button type="button" className="icon-btn icon-btn--sm" onClick={onRefresh} disabled={actionBusy} title="刷新状态" aria-label="刷新状态"><RefreshCw size={15} /></button>
          <button type="button" className="icon-btn icon-btn--sm" onClick={onEdit} title="编辑设置" aria-label="编辑设置"><Settings2 size={15} /></button>
        </div>
      </td>
    </tr>
  )
}

// ---------- Events preview ----------

export function EventsPreview({ poolID, instanceID, title = '最近事件', limit = 6 }: { poolID?: number; instanceID?: number; title?: string; limit?: number }) {
  const { navigate } = useApp()
  const [events, setEvents] = useState<EventItem[] | null>(null)
  useEffect(() => {
    let cancelled = false
    const params = new URLSearchParams({ limit: String(limit) })
    if (poolID) params.set('pool_id', String(poolID))
    if (instanceID) params.set('instance_id', String(instanceID))
    const url = `/api/v1/events?${params.toString()}`
    const load = (initial: boolean) => {
      apiGet<{ events: EventItem[] }>(url)
        .then((res) => { if (!cancelled) setEvents(res.events || []) })
        .catch(() => { if (!cancelled && initial) setEvents([]) })
    }
    load(true)
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') load(false)
    }, 30000)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [poolID, instanceID, limit])
  return (
    <section className="panel events-preview">
      <div className="panel__head">
        <div><span className="eyebrow">EVENT TIMELINE</span><h3>{title}</h3></div>
        <button type="button" className="btn btn--ghost btn--sm" onClick={() => navigate('/events')}>全部事件<ChevronRight size={14} /></button>
      </div>
      {events === null ? <div className="events-empty"><Spinner label="加载事件…" /></div> : events.length === 0 ? (
        <div className="events-empty"><Activity size={22} /><span>暂无事件。达到预警线、触发熔断或执行自动任务时会记录在这里。</span></div>
      ) : (
        <ul className="event-list">
          {events.map((ev) => (
            <li key={ev.id} className={`event-item event-item--${ev.severity}`}>
              <span className="event-item__dot" />
              <div className="event-item__body">
                <div><strong>{ev.title}</strong><time>{timeAgo(ev.created_at)}</time></div>
                <p>{ev.message}</p>
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
