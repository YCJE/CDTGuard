import { useEffect, useRef, useState } from 'react'
import { CalendarClock, Check, Eye, EyeOff, RefreshCw, ShieldAlert, ShieldCheck } from 'lucide-react'
import { apiGet, apiPatch, apiPost, errorMessage, waitJob } from '../api'
import { useApp } from '../state'
import type { BatchSettings, DiscoveredInstance, InstanceNetwork, InstanceView, PoolView } from '../types'
import { defaultQuotaForScope, formatGB, formatFullDateTime, formatPercent, regionLabel, REGIONS, scopeLabel, shortScopeLabel, shortenLabel, statusLabel, statusTone, stopModeLabel } from '../utils'
import { Callout, CopyButton, Field, Modal, Spinner, StatusPill, Toggle } from './ui'

// ---------- Pool settings ----------

export function PoolSettingsModal({ open, pool, onClose, onSaved }: { open: boolean; pool: PoolView | null; onClose: () => void; onSaved: () => void }) {
  const { toast } = useApp()
  const [name, setName] = useState('')
  const [quotaGB, setQuotaGB] = useState(0)
  const [warningGB, setWarningGB] = useState(0)
  const [stopGB, setStopGB] = useState(0)
  const [guardMode, setGuardMode] = useState<'stop' | 'notify_only' | 'off'>('stop')
  const [autoRecover, setAutoRecover] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!open || !pool) return
    setName(pool.name)
    setQuotaGB(pool.quota_gb)
    setWarningGB(pool.warning_gb)
    setStopGB(pool.stop_gb)
    setGuardMode(pool.guard_mode)
    setAutoRecover(pool.auto_recover)
    setError('')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, pool?.id])

  if (!pool) return null

  const save = async () => {
    setError('')
    if (!name.trim()) return setError('流量池名称不能为空')
    if (quotaGB <= 0 || warningGB <= 0 || stopGB <= 0) return setError('额度、预警线和停机线必须大于 0')
    if (warningGB >= stopGB) return setError('预警线必须小于停机线')
    if (stopGB > quotaGB + 1e-9) return setError('停机线不能高于额度')
    setBusy(true)
    try {
      await apiPatch(`/api/v1/pools/${pool.id}`, {
        name: name.trim(), quota_gb: quotaGB, warning_gb: warningGB, stop_gb: stopGB, guard_mode: guardMode, auto_recover: autoRecover,
      })
      toast('流量池设置已更新', 'success')
      onSaved()
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={() => { if (!busy) onClose() }}
      title="编辑流量池"
      subtitle={`${pool.account_name} · ${scopeLabel(pool.scope)} · 账号共享池`}
      size="lg"
      footer={(
        <>
          <button type="button" className="btn btn--ghost" onClick={onClose} disabled={busy}>取消</button>
          <button type="button" className="btn btn--primary" onClick={() => void save()} disabled={busy}>{busy ? <Spinner size={15} /> : null}保存设置</button>
        </>
      )}
    >
      <div className="form-grid form-grid--2">
        <Field label="流量池名称" className="span-2">
          <input className="input" maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="本月额度（GB）">
          <input className="input" type="number" min={0.1} step="0.1" value={quotaGB} onChange={(e) => setQuotaGB(Number(e.target.value))} />
        </Field>
        <Field label="保护模式">
          <select className="select" value={guardMode} onChange={(e) => setGuardMode(e.target.value as typeof guardMode)}>
            <option value="stop">达到停机线自动关机</option>
            <option value="notify_only">仅通知，不关机</option>
            <option value="off">关闭流量保护</option>
          </select>
        </Field>
        <Field label="预警线（GB）" hint={quotaGB > 0 ? `约 ${formatPercent((warningGB / quotaGB) * 100)}` : undefined}>
          <input className="input" type="number" min={0.01} step="0.1" value={warningGB} onChange={(e) => setWarningGB(Number(e.target.value))} />
        </Field>
        <Field label="停机线（GB）" hint={quotaGB > 0 ? `约 ${formatPercent((stopGB / quotaGB) * 100)}` : undefined}>
          <input className="input" type="number" min={0.01} step="0.1" value={stopGB} onChange={(e) => setStopGB(Number(e.target.value))} />
        </Field>
      </div>
      <div className="form-section form-section--inline">
        <div className="toggle-row">
          <Toggle checked={autoRecover} onChange={setAutoRecover} label="次月自动恢复" />
          <div><strong>次月自动恢复被熔断停机的实例</strong><small>仅恢复因熔断停机的实例，人工停机与保活暂停的实例不受影响；默认关闭。</small></div>
        </div>
      </div>
      <Callout tone="info">
        若当前处于熔断锁存状态，提高额度或停机线使当前用量低于新的停机线后，锁存会自动解除，但不会自动开机。CDT 数据存在延迟，请为停机线预留缓冲。
      </Callout>
      {error && <Callout tone="danger">{error}</Callout>}
    </Modal>
  )
}

// ---------- Instance settings ----------

export function InstanceSettingsModal({ open, instance, onClose, onSaved }: { open: boolean; instance: InstanceView | null; onClose: () => void; onSaved: () => void }) {
  const { toast, settings } = useApp()
  const [name, setName] = useState('')
  const [publicAlias, setPublicAlias] = useState('')
  const [stopMode, setStopMode] = useState<'StopCharging' | 'KeepCharging'>('KeepCharging')
  const [guardAutoStop, setGuardAutoStop] = useState(true)
  const [keepAlive, setKeepAlive] = useState(false)
  const [scheduleEnabled, setScheduleEnabled] = useState(false)
  const [scheduleMode, setScheduleMode] = useState<'simple' | 'advanced'>('simple')
  const [startTime, setStartTime] = useState('08:00')
  const [stopTime, setStopTime] = useState('23:30')
  const [startCron, setStartCron] = useState('')
  const [stopCron, setStopCron] = useState('')
  const [preview, setPreview] = useState<{ label: string; items: string[]; error: string; busy: boolean }>({ label: '', items: [], error: '', busy: false })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!open || !instance) return
    setName(instance.name)
    setPublicAlias(instance.public_alias || instance.name)
    setStopMode(instance.stop_mode)
    // An instance that became CDT-ineligible keeps its toggle disabled; never
    // initialize it as checked or saving unrelated fields would be rejected.
    setGuardAutoStop(instance.guard_auto_stop && instance.cdt_eligible)
    setKeepAlive(instance.keepalive_enabled)
    setScheduleEnabled(instance.schedule_enabled)
    setScheduleMode(instance.schedule_mode || 'simple')
    setStartTime(instance.start_time || '08:00')
    setStopTime(instance.stop_time || '23:30')
    setStartCron(instance.start_cron || '')
    setStopCron(instance.stop_cron || '')
    setPreview({ label: '', items: [], error: '', busy: false })
    setError('')
    // Reset the form only when the modal opens or switches to another instance;
    // live overview polling must not wipe in-progress edits.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, instance?.id])

  if (!instance) return null

  const previewCron = async (label: string, expression: string) => {
    if (!expression.trim()) return setPreview({ label, items: [], error: '请先填写 Cron 表达式', busy: false })
    setPreview({ label, items: [], error: '', busy: true })
    try {
      const res = await apiPost<{ occurrences: string[] }>('/api/v1/schedules/preview', { expression: expression.trim(), timezone: settings?.timezone || 'Asia/Shanghai' })
      setPreview({ label, items: res.occurrences, error: '', busy: false })
    } catch (err) {
      setPreview({ label, items: [], error: errorMessage(err), busy: false })
    }
  }

  const save = async () => {
    setError('')
    if (!name.trim()) return setError('实例名称不能为空')
    if (scheduleEnabled) {
      if (scheduleMode === 'simple') {
        if (!startTime || !stopTime) return setError('请填写开始和停止时间')
        if (startTime === stopTime) return setError('开始时间和停止时间不能相同')
      } else if (!startCron.trim() && !stopCron.trim()) {
        return setError('进阶计划至少需要一个 Cron 表达式')
      }
    }
    setBusy(true)
    try {
      await apiPatch(`/api/v1/instances/${instance.id}`, {
        name: name.trim(), public_alias: (publicAlias.trim() || name.trim()), stop_mode: stopMode, guard_auto_stop: guardAutoStop,
        keepalive_enabled: keepAlive, schedule_enabled: scheduleEnabled, schedule_mode: scheduleMode,
        start_time: startTime, stop_time: stopTime, start_cron: startCron.trim(), stop_cron: stopCron.trim(),
      })
      toast('实例设置已更新', 'success')
      onSaved()
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={() => { if (!busy) onClose() }}
      title="编辑实例设置"
      subtitle={`${instance.name} · ${instance.instance_id} · ${regionLabel(instance.region_id)}`}
      size="lg"
      footer={(
        <>
          <button type="button" className="btn btn--ghost" onClick={onClose} disabled={busy}>取消</button>
          <button type="button" className="btn btn--primary" onClick={() => void save()} disabled={busy}>{busy ? <Spinner size={15} /> : null}保存设置</button>
        </>
      )}
    >
      <div className="form-grid form-grid--2">
        <Field label="实例名称（仅管理端）">
          <input className="input" maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="公开别名" hint="显示在公开状态页，不要包含敏感信息">
          <input className="input" maxLength={100} value={publicAlias} onChange={(e) => setPublicAlias(e.target.value)} placeholder="公开页面显示的名称" />
        </Field>
      </div>

      <div className="form-section">
        <div className="form-section__title"><span><ShieldCheck size={16} /></span><div><h3>停机与熔断</h3><p>决定自动关机和手动关机时使用哪种停机模式。</p></div></div>
        <div className="segmented segmented--wide">
          <button type="button" className={stopMode === 'StopCharging' ? 'is-active' : ''} onClick={() => setStopMode('StopCharging')}>
            <strong>节省停机</strong><small>释放 vCPU/内存/固定公网 IP，计算停止计费</small>
          </button>
          <button type="button" className={stopMode === 'KeepCharging' ? 'is-active' : ''} onClick={() => setStopMode('KeepCharging')}>
            <strong>普通停机</strong><small>仅停止运行，计算继续计费，保留固定公网 IP</small>
          </button>
        </div>
        <div className="toggle-row toggle-row--bordered">
          <Toggle checked={guardAutoStop} onChange={setGuardAutoStop} disabled={!instance.cdt_eligible} label="熔断自动关机" />
          <div>
            <strong>达到流量池停机线时自动关闭此实例</strong>
            <small>{instance.cdt_eligible ? (instance.eligibility_reason || '适用 CDT 流量保护') : '该实例不适用 CDT 计费，无法开启熔断自动关机'}</small>
          </div>
        </div>
      </div>

      <div className="form-section">
        <div className="form-section__title"><span><RefreshCw size={16} /></span><div><h3>抢占式实例保活</h3><p>实例意外停止时自动尝试拉起；熔断锁存、人工停机或数据过期时不会触发。</p></div></div>
        <div className="toggle-row">
          <Toggle checked={keepAlive} onChange={setKeepAlive} label="启用保活" />
          <div><strong>启用保活</strong><small>连续失败会按 1/2/4/8/15 分钟退避并通知；存在计划时仅在计划运行窗口内生效。</small></div>
        </div>
      </div>

      <div className="form-section">
        <div className="form-section__title"><span><CalendarClock size={16} /></span><div><h3>定时开关机</h3><p>时区：{settings?.timezone || 'Asia/Shanghai'}；服务重启后会在 10 分钟窗口内补偿一次。</p></div></div>
        <div className="toggle-row toggle-row--bordered">
          <Toggle checked={scheduleEnabled} onChange={setScheduleEnabled} label="启用计划" />
          <div><strong>启用定时计划</strong><small>熔断锁存期间定时开机会被跳过；定时关机始终允许。</small></div>
        </div>
        {scheduleEnabled && (
          <>
            <div className="segmented segmented--small">
              <button type="button" className={scheduleMode === 'simple' ? 'is-active' : ''} onClick={() => setScheduleMode('simple')}>每日时间</button>
              <button type="button" className={scheduleMode === 'advanced' ? 'is-active' : ''} onClick={() => setScheduleMode('advanced')}>Cron 表达式</button>
            </div>
            {scheduleMode === 'simple' ? (
              <div className="form-grid form-grid--2">
                <Field label="每日开机时间"><input className="input" type="time" value={startTime} onChange={(e) => setStartTime(e.target.value)} /></Field>
                <Field label="每日关机时间" hint="关机早于开机表示跨午夜窗口"><input className="input" type="time" value={stopTime} onChange={(e) => setStopTime(e.target.value)} /></Field>
              </div>
            ) : (
              <div className="form-grid form-grid--2">
                <Field label="开机 Cron（五段式）" hint="留空表示只执行关机；例如 0 8 * * *">
                  <div className="inline-action">
                    <input className="input input--mono" value={startCron} onChange={(e) => setStartCron(e.target.value)} placeholder="0 8 * * *" spellCheck={false} />
                    <button type="button" className="btn btn--soft btn--sm" onClick={() => void previewCron('开机', startCron)} disabled={preview.busy}>预览</button>
                  </div>
                </Field>
                <Field label="关机 Cron（五段式）" hint="留空表示只执行开机；例如 30 23 * * *">
                  <div className="inline-action">
                    <input className="input input--mono" value={stopCron} onChange={(e) => setStopCron(e.target.value)} placeholder="30 23 * * *" spellCheck={false} />
                    <button type="button" className="btn btn--soft btn--sm" onClick={() => void previewCron('关机', stopCron)} disabled={preview.busy}>预览</button>
                  </div>
                </Field>
                {preview.label && (
                  <div className="cron-preview span-2">
                    {preview.error ? <span className="field__error">{preview.error}</span> : (
                      <>
                        <span className="muted">接下来 5 次{preview.label}：</span>
                        {preview.items.map((item) => <code key={item}>{formatFullDateTime(item)}</code>)}
                      </>
                    )}
                  </div>
                )}
              </div>
            )}
          </>
        )}
      </div>
      {error && <Callout tone="danger">{error}</Callout>}
    </Modal>
  )
}

// ---------- Batch settings ----------

export function BatchSettingsModal({ open, instanceIDs, onClose, onDone }: { open: boolean; instanceIDs: number[]; onClose: () => void; onDone: () => void }) {
  const { toast } = useApp()
  const [editStopMode, setEditStopMode] = useState(false)
  const [stopMode, setStopMode] = useState<'StopCharging' | 'KeepCharging'>('StopCharging')
  const [editGuard, setEditGuard] = useState(false)
  const [guardAutoStop, setGuardAutoStop] = useState<'true' | 'false'>('true')
  const [editKeepAlive, setEditKeepAlive] = useState(false)
  const [keepAlive, setKeepAlive] = useState<'true' | 'false'>('false')
  const [editSchedule, setEditSchedule] = useState(false)
  const [scheduleEnabled, setScheduleEnabled] = useState(true)
  const [scheduleMode, setScheduleMode] = useState<'simple' | 'advanced'>('simple')
  const [startTime, setStartTime] = useState('08:00')
  const [stopTime, setStopTime] = useState('23:30')
  const [startCron, setStartCron] = useState('')
  const [stopCron, setStopCron] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (open) {
      setEditStopMode(false); setEditGuard(false); setEditKeepAlive(false); setEditSchedule(false); setError(''); setBusy(false)
    }
  }, [open])

  const save = async () => {
    setError('')
    if (!editStopMode && !editGuard && !editKeepAlive && !editSchedule) return setError('请至少勾选一项要批量修改的设置')
    const settings: BatchSettings = {}
    if (editStopMode) settings.stop_mode = stopMode
    if (editGuard) settings.guard_auto_stop = guardAutoStop === 'true'
    if (editKeepAlive) settings.keepalive_enabled = keepAlive === 'true'
    if (editSchedule) {
      settings.schedule_enabled = scheduleEnabled
      settings.schedule_mode = scheduleMode
      if (scheduleEnabled) {
        if (scheduleMode === 'simple') {
          if (!startTime || !stopTime) return setError('请填写开始和停止时间')
          if (startTime === stopTime) return setError('开始时间和停止时间不能相同')
          settings.start_time = startTime
          settings.stop_time = stopTime
        } else {
          if (!startCron.trim() && !stopCron.trim()) return setError('进阶计划至少需要一个 Cron 表达式')
          settings.start_cron = startCron.trim()
          settings.stop_cron = stopCron.trim()
        }
      }
    }
    setBusy(true)
    try {
      const job = await apiPost<import('../types').Job>('/api/v1/batches', { action: 'update_settings', instance_ids: instanceIDs, settings })
      const done = await waitJob(job.id, undefined, 600000)
      if (done.status === 'failed') throw new Error(done.error || '批量设置失败')
      let summary = '批量设置已完成'
      try {
        const parsed = JSON.parse(done.result || '{}') as { summary?: { completed: number; skipped: number; failed: number } }
        if (parsed.summary) summary = `批量设置：成功 ${parsed.summary.completed}，跳过 ${parsed.summary.skipped}，失败 ${parsed.summary.failed}`
      } catch { /* keep default summary */ }
      toast(summary, 'success')
      onDone()
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={() => { if (!busy) onClose() }}
      title="批量修改实例设置"
      subtitle={`将应用到已选择的 ${instanceIDs.length} 个实例；未勾选的项保持不变。`}
      size="lg"
      footer={(
        <>
          <button type="button" className="btn btn--ghost" onClick={onClose} disabled={busy}>取消</button>
          <button type="button" className="btn btn--primary" onClick={() => void save()} disabled={busy}>{busy ? <Spinner size={15} /> : null}应用批量设置</button>
        </>
      )}
    >
      <div className="batch-setting-row">
        <label className="check-row"><input type="checkbox" checked={editStopMode} onChange={(e) => setEditStopMode(e.target.checked)} /><span><strong>停机模式</strong></span></label>
        {editStopMode && (
          <select className="select" value={stopMode} onChange={(e) => setStopMode(e.target.value as typeof stopMode)}>
            <option value="StopCharging">节省停机（释放计算资源与固定公网 IP）</option>
            <option value="KeepCharging">普通停机（计算继续计费）</option>
          </select>
        )}
      </div>
      <div className="batch-setting-row">
        <label className="check-row"><input type="checkbox" checked={editGuard} onChange={(e) => setEditGuard(e.target.checked)} /><span><strong>熔断自动关机</strong><small>不适用 CDT 的实例会被跳过</small></span></label>
        {editGuard && (
          <select className="select" value={guardAutoStop} onChange={(e) => setGuardAutoStop(e.target.value as typeof guardAutoStop)}>
            <option value="true">开启：达到停机线时自动关机</option>
            <option value="false">关闭：仅监控，不自动关机</option>
          </select>
        )}
      </div>
      <div className="batch-setting-row">
        <label className="check-row"><input type="checkbox" checked={editKeepAlive} onChange={(e) => setEditKeepAlive(e.target.checked)} /><span><strong>抢占式保活</strong></span></label>
        {editKeepAlive && (
          <select className="select" value={keepAlive} onChange={(e) => setKeepAlive(e.target.value as typeof keepAlive)}>
            <option value="true">全部开启</option>
            <option value="false">全部关闭</option>
          </select>
        )}
      </div>
      <div className="batch-setting-row">
        <label className="check-row"><input type="checkbox" checked={editSchedule} onChange={(e) => setEditSchedule(e.target.checked)} /><span><strong>定时开关机</strong></span></label>
        {editSchedule && (
          <div className="batch-setting-fields">
            <div className="toggle-row">
              <Toggle checked={scheduleEnabled} onChange={setScheduleEnabled} label="批量启用计划" />
              <span>{scheduleEnabled ? '为新计划启用定时任务' : '停用所选实例的定时任务'}</span>
            </div>
            {scheduleEnabled && (
              <>
                <div className="segmented segmented--small">
                  <button type="button" className={scheduleMode === 'simple' ? 'is-active' : ''} onClick={() => setScheduleMode('simple')}>每日时间</button>
                  <button type="button" className={scheduleMode === 'advanced' ? 'is-active' : ''} onClick={() => setScheduleMode('advanced')}>Cron 表达式</button>
                </div>
                {scheduleMode === 'simple' ? (
                  <div className="form-grid form-grid--2">
                    <Field label="每日开机"><input className="input" type="time" value={startTime} onChange={(e) => setStartTime(e.target.value)} /></Field>
                    <Field label="每日关机"><input className="input" type="time" value={stopTime} onChange={(e) => setStopTime(e.target.value)} /></Field>
                  </div>
                ) : (
                  <div className="form-grid form-grid--2">
                    <Field label="开机 Cron"><input className="input input--mono" value={startCron} onChange={(e) => setStartCron(e.target.value)} placeholder="0 8 * * *" /></Field>
                    <Field label="关机 Cron"><input className="input input--mono" value={stopCron} onChange={(e) => setStopCron(e.target.value)} placeholder="30 23 * * *" /></Field>
                  </div>
                )}
              </>
            )}
          </div>
        )}
      </div>
      {error && <Callout tone="danger">{error}</Callout>}
    </Modal>
  )
}

// ---------- Create an additional pool for an existing account ----------

export function CreatePoolModal({ open, account, existingScopes, onClose, onCreated }: {
  open: boolean
  account: { id: number; name: string } | null
  existingScopes: string[]
  onClose: () => void
  onCreated: () => void
}) {
  const { toast } = useApp()
  const nextScope: 'china' | 'international' = existingScopes.includes('china') ? 'international' : 'china'
  const [scope, setScope] = useState<'china' | 'international'>('china')
  const [name, setName] = useState('')
  const [quotaGB, setQuotaGB] = useState(20)
  const [warningGB, setWarningGB] = useState(16)
  const [stopGB, setStopGB] = useState(18)
  const [touched, setTouched] = useState(false)
  const [guardMode, setGuardMode] = useState<'stop' | 'notify_only' | 'off'>('stop')
  const [autoRecover, setAutoRecover] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!open || !account) return
    const initial = existingScopes.includes('china') ? 'international' : 'china'
    const defaultQuota = defaultQuotaForScope(initial)
    setScope(initial)
    setName(`${account.name} · ${scopeLabel(initial)}`)
    setQuotaGB(defaultQuota)
    setWarningGB(Number((defaultQuota * 0.8).toFixed(2)))
    setStopGB(Number((defaultQuota * 0.9).toFixed(2)))
    setTouched(false)
    setGuardMode('stop')
    setAutoRecover(false)
    setError('')
    setBusy(false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, account?.id])

  if (!account) return null
  const changeScope = (next: 'china' | 'international') => {
    setScope(next)
    const defaultQuota = defaultQuotaForScope(next)
    setQuotaGB(defaultQuota)
    if (!touched) {
      setWarningGB(Number((defaultQuota * 0.8).toFixed(2)))
      setStopGB(Number((defaultQuota * 0.9).toFixed(2)))
    }
    setName(`${account.name} · ${scopeLabel(next)}`)
  }
  const changeQuota = (value: number) => {
    setQuotaGB(value)
    if (!touched && value > 0) {
      setWarningGB(Number((value * 0.8).toFixed(2)))
      setStopGB(Number((value * 0.9).toFixed(2)))
    }
  }
  const save = async () => {
    setError('')
    if (!name.trim()) return setError('流量池名称不能为空')
    if (quotaGB <= 0 || warningGB <= 0 || stopGB <= 0) return setError('额度、预警线和停机线必须大于 0')
    if (warningGB >= stopGB) return setError('预警线必须小于停机线')
    if (stopGB > quotaGB + 1e-9) return setError('停机线不能高于额度')
    setBusy(true)
    try {
      await apiPost(`/api/v1/accounts/${account.id}/pools`, {
        scope, name: name.trim(), quota_gb: quotaGB, warning_gb: warningGB, stop_gb: stopGB, guard_mode: guardMode, auto_recover: autoRecover,
      })
      toast('新的流量池已创建，接下来可以为它添加实例', 'success')
      onCreated()
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Modal open={open} onClose={() => { if (!busy) onClose() }} title="添加流量池" subtitle={`${account.name} · 同一账号可分别管理中国内地与非中国内地两个 CDT 流量池`} size="lg"
      footer={<><button type="button" className="btn btn--ghost" onClick={onClose} disabled={busy}>取消</button><button type="button" className="btn btn--primary" onClick={() => void save()} disabled={busy}>{busy ? <Spinner size={15} /> : null}创建流量池</button></>}>
      <div className="form-grid form-grid--2">
        <Field label="流量池类型">
          <select className="select" value={scope} onChange={(e) => changeScope(e.target.value as 'china' | 'international')}>
            <option value="china" disabled={existingScopes.includes('china')}>中国内地流量池（官方参考额度 20 GB/月）</option>
            <option value="international" disabled={existingScopes.includes('international')}>非中国内地流量池（官方参考额度 200 GB/月）</option>
          </select>
        </Field>
        <Field label="保护模式">
          <select className="select" value={guardMode} onChange={(e) => setGuardMode(e.target.value as typeof guardMode)}>
            <option value="stop">达到停机线自动关机</option>
            <option value="notify_only">仅通知，不关机</option>
            <option value="off">关闭流量保护</option>
          </select>
        </Field>
        <Field label="流量池名称" className="span-2"><input className="input" value={name} onChange={(e) => setName(e.target.value)} /></Field>
        <Field label="本月额度（GB）"><input className="input" type="number" min={0.1} step="0.1" value={quotaGB} onChange={(e) => changeQuota(Number(e.target.value))} /></Field>
        <Field label="预警线（GB）" hint={quotaGB > 0 ? `约 ${formatPercent((warningGB / quotaGB) * 100)}` : undefined}><input className="input" type="number" min={0.01} step="0.1" value={warningGB} onChange={(e) => { setTouched(true); setWarningGB(Number(e.target.value)) }} /></Field>
        <Field label="停机线（GB）" hint={quotaGB > 0 ? `约 ${formatPercent((stopGB / quotaGB) * 100)}` : undefined}><input className="input" type="number" min={0.01} step="0.1" value={stopGB} onChange={(e) => { setTouched(true); setStopGB(Number(e.target.value)) }} /></Field>
        <div className="field field--toggle">
          <span className="field__label">次月自动恢复</span>
          <div className="toggle-row"><Toggle checked={autoRecover} onChange={setAutoRecover} label="次月自动恢复" /><span className="muted small-note">默认关闭</span></div>
        </div>
      </div>
      <Callout tone="info">创建后，在该流量池上点击“添加实例”，选择对应区域（中国内地或非中国内地地域）的 ECS 进行绑定。提示：{nextScope === 'china' ? '当前账号尚未创建中国内地流量池。' : '当前账号尚未创建非中国内地流量池。'}</Callout>
      {error && <Callout tone="danger">{error}</Callout>}
    </Modal>
  )
}

// ---------- Add instance to pool ----------

export function AddInstanceModal({ open, pool, existingCloudIDs, onClose, onAdded }: { open: boolean; pool: PoolView | null; existingCloudIDs: string[]; onClose: () => void; onAdded: () => void }) {
  const { toast, settings } = useApp()
  const singleMode = settings?.panel_mode === 'single'
  const [regionID, setRegionID] = useState('cn-hangzhou')
  const [discovering, setDiscovering] = useState(false)
  const [instances, setInstances] = useState<DiscoveredInstance[] | null>(null)
  const [selected, setSelected] = useState<Record<string, DiscoveredInstance>>({})
  const [stopMode, setStopMode] = useState<'StopCharging' | 'KeepCharging'>('StopCharging')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const discoverSeq = useRef(0)

  useEffect(() => {
    if (!open || !pool) {
      discoverSeq.current += 1
      setDiscovering(false)
      return
    }
    discoverSeq.current += 1
    const regions = REGIONS.filter((r) => r.scope === pool.scope)
    setRegionID(regions[0]?.id || 'cn-hangzhou')
    setInstances(null)
    setSelected({})
    setDiscovering(false)
    setStopMode('StopCharging')
    setError('')
    setBusy(false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, pool?.id])

  if (!pool) return null
  const regions = REGIONS.filter((r) => r.scope === pool.scope)
  const existing = new Set(existingCloudIDs)

  const discover = async () => {
    const seq = ++discoverSeq.current
    setError('')
    setDiscovering(true)
    try {
      const res = await apiPost<{ instances: DiscoveredInstance[] }>(`/api/v1/accounts/${pool.account_id}/discover`, { region_id: regionID })
      if (discoverSeq.current !== seq) return
      setInstances(res.instances)
      setSelected({})
    } catch (err) {
      if (discoverSeq.current !== seq) return
      setInstances(null)
      setError(errorMessage(err))
    } finally {
      if (discoverSeq.current === seq) setDiscovering(false)
    }
  }

  const submit = async () => {
    const list = Object.values(selected)
    if (list.length === 0) return setError('请至少选择一台实例')
    setError('')
    setBusy(true)
    const failed: string[] = []
    const added: string[] = []
    for (const inst of list) {
      try {
        await apiPost(`/api/v1/pools/${pool.id}/instances`, {
          region_id: regionID, instance_id: inst.instance_id,
          name: shortenLabel(inst.name || inst.instance_id), public_alias: shortenLabel(inst.name || inst.instance_id),
          stop_mode: stopMode, guard_auto_stop: true, keepalive_enabled: false, schedule_enabled: false, schedule_mode: 'simple', start_time: '08:00', stop_time: '23:30',
        })
        added.push(inst.instance_id)
      } catch (err) {
        failed.push(`${inst.name || inst.instance_id}: ${errorMessage(err)}`)
      }
    }
    setBusy(false)
    if (failed.length > 0) {
      // Successfully bound instances become disabled in the list ("已在池中"),
      // so drop them from the selection; otherwise they could never be
      // deselected and every retry would fail on them.
      if (added.length > 0) {
        setSelected((current) => {
          const next = { ...current }
          for (const id of added) delete next[id]
          return next
        })
      }
      setError('部分实例添加失败：' + failed.join('；'))
      onAdded()
      return
    }
    toast(`已添加 ${list.length} 个实例`, 'success')
    onAdded()
    onClose()
  }

  return (
    <Modal
      open={open}
      onClose={() => { if (!busy) onClose() }}
      title="向流量池添加实例"
      subtitle={`${pool.name} · ${shortScopeLabel(pool.scope)} · 仅可添加同一 CDT 区域池的 ECS`}
      size="lg"
      footer={(
        <>
          <button type="button" className="btn btn--ghost" onClick={onClose} disabled={busy}>取消</button>
          <button type="button" className="btn btn--primary" onClick={() => void submit()} disabled={busy || Object.keys(selected).length === 0}>{busy ? <Spinner size={15} /> : null}添加所选实例</button>
        </>
      )}
    >
      <div className="inline-action">
        <select className="select" value={regionID} disabled={busy} onChange={(e) => { discoverSeq.current += 1; setDiscovering(false); setRegionID(e.target.value); setInstances(null); setSelected({}) }}>
          {regions.map((r) => <option key={r.id} value={r.id}>{r.label} · {r.id}</option>)}
        </select>
        <button type="button" className="btn btn--soft" onClick={() => void discover()} disabled={discovering}>{discovering ? <Spinner size={15} /> : <RefreshCw size={15} />}发现实例</button>
      </div>
      <div className="form-grid form-grid--2">
        <Field label="新实例停机模式">
          <select className="select" value={stopMode} onChange={(e) => setStopMode(e.target.value as typeof stopMode)}>
            <option value="StopCharging">节省停机（推荐）</option>
            <option value="KeepCharging">普通停机</option>
          </select>
        </Field>
      </div>
      {error && <Callout tone="danger">{error}</Callout>}
      {instances && (
        <div className="discover-list">
          {instances.length === 0 && <Callout tone="warn">该地域没有发现 ECS 实例。</Callout>}
          {instances.map((inst) => {
            const already = existing.has(inst.instance_id)
            const disabled = already || !inst.cdt_eligible
            const active = Boolean(selected[inst.instance_id])
            return (
              <button type="button" key={inst.instance_id} className={`discover-item${active ? ' is-selected' : ''}${disabled ? ' is-disabled' : ''}`} disabled={disabled}
                onClick={() => setSelected((current) => {
                  if (singleMode) {
                    if (current[inst.instance_id]) return {}
                    return { [inst.instance_id]: inst }
                  }
                  const next = { ...current }
                  if (next[inst.instance_id]) delete next[inst.instance_id]
                  else next[inst.instance_id] = inst
                  return next
                })}>
                <span className={`checkbox${active ? ' is-checked' : ''}`}>{active && <Check size={13} />}</span>
                <span className="discover-item__main">
                  <strong>{inst.name || inst.instance_id}</strong><code>{inst.instance_id}</code>
                  <small>{[inst.instance_type, inst.status ? statusLabel(inst.status) : '', inst.internet_charge_type].filter(Boolean).join(' · ')}</small>
                </span>
                <span className="discover-item__side">
                  {already ? <StatusPill tone="info">已在池中</StatusPill> : inst.cdt_eligible ? <StatusPill tone="ok">适用 CDT</StatusPill> : <StatusPill tone="muted">不适用</StatusPill>}
                  {!inst.cdt_eligible && <small className="discover-item__reason">{inst.eligibility_reason}</small>}
                </span>
              </button>
            )
          })}
        </div>
      )}
    </Modal>
  )
}

// ---------- Network modal ----------

export function NetworkModal({ open, instance, onClose }: { open: boolean; instance: InstanceView | null; onClose: () => void }) {
  const [data, setData] = useState<InstanceNetwork | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [revealed, setRevealed] = useState(true)

  useEffect(() => {
    if (!open || !instance) return
    let cancelled = false
    setData(null)
    setError('')
    setRevealed(true)
    setLoading(true)
    apiGet<InstanceNetwork>(`/api/v1/instances/${instance.id}/network`, { fresh: true })
      .then((res) => { if (!cancelled) setData(res) })
      .catch((err) => { if (!cancelled) setError(errorMessage(err)) })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
    // Re-fetch only when the modal opens or switches instance, not on every
    // background overview refresh (which would also reset the IP reveal state
    // and write repeated audit entries).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, instance?.id])

  if (!instance) return null
  return (
    <Modal open={open} onClose={onClose} title="网络信息" subtitle={`${instance.name} · ${regionLabel(instance.region_id)} · 仅管理员可见`} size="sm"
      footer={<button type="button" className="btn btn--ghost" onClick={onClose}>关闭</button>}>
      {loading && <Spinner label="正在读取实例网络信息…" />}
      {error && <Callout tone="danger">{error}</Callout>}
      {data && (
        <>
          <Callout tone="info">此信息不会出现在公开页面、概览接口或浏览器缓存中；每次打开都会重新读取并写入审计日志。</Callout>
          <div className="network-block">
            <div className="network-block__head"><span>公网 IPv4</span><button type="button" className="btn btn--ghost btn--sm" onClick={() => setRevealed((v) => !v)}>{revealed ? <EyeOff size={14} /> : <Eye size={14} />}{revealed ? '隐藏' : '显示'}</button></div>
            <code>{revealed ? (data.public_ip || '未绑定公网 IPv4 / EIP') : '•••.•••.•••.•••'}</code>
            {data.public_ip && <CopyButton text={data.public_ip} />}
          </div>
          <div className="network-block">
            <div className="network-block__head"><span>公网 IPv6</span></div>
            <code>{revealed ? (data.public_ipv6 || '未绑定公网 IPv6') : '••••:••••:••••::'}</code>
            {data.public_ipv6 && <CopyButton text={data.public_ipv6} />}
          </div>
          <div className="kv-list">
            <div><span>云实例 ID</span><code>{data.cloud_instance_id}</code></div>
            <div><span>IP 更新时间</span><span>{formatFullDateTime(data.updated_at)}</span></div>
          </div>
        </>
      )}
    </Modal>
  )
}

// ---------- Guard reset modal ----------

export function GuardResetModal({ open, pool, onClose, onDone }: { open: boolean; pool: PoolView | null; onClose: () => void; onDone: () => void }) {
  const { toast } = useApp()
  const [override, setOverride] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!open || !pool) return
    const over = pool.used_gb >= pool.stop_gb
    setOverride(over)
    setError('')
    setBusy(false)
    // Only initialize when opening/switch pool; background polling must not
    // reset the user's selected reset mode or an in-flight error message.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, pool?.id])

  if (!pool) return null
  const stillOver = pool.used_gb >= pool.stop_gb

  const submit = async () => {
    setBusy(true)
    setError('')
    try {
      const res = await apiPost<{ success?: boolean; state?: string }>(`/api/v1/pools/${pool.id}/guard/reset`, { override_month: override })
      toast(res?.state === 'overridden' ? '已选择本月临时放行' : '熔断锁存已解除', 'success')
      onDone()
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal open={open} onClose={() => { if (!busy) onClose() }} title="解除熔断锁存" subtitle={`${pool.name} · 当前已用 ${formatGB(pool.used_gb)} / 停机线 ${formatGB(pool.stop_gb)}`} size="sm"
      footer={(
        <>
          <button type="button" className="btn btn--ghost" onClick={onClose} disabled={busy}>取消</button>
          <button type="button" className="btn btn--danger" onClick={() => void submit()} disabled={busy || (stillOver && !override)}>{busy ? <Spinner size={15} /> : <ShieldAlert size={15} />}确认解除</button>
        </>
      )}>
      <Callout tone="warn">解除熔断不会自动开机。已停止的实例需要你手动启动；定时任务与保活将在解除后恢复评估。</Callout>
      <div className="radio-stack">
        <label className={`radio-card${!override ? ' is-active' : ''}${stillOver ? ' is-disabled' : ''}`}>
          <input type="radio" name="guard-reset" checked={!override} disabled={stillOver} onChange={() => setOverride(false)} />
          <div><strong>仅解除熔断锁存</strong><small>{stillOver ? '当前用量仍高于停机线，不能使用此方式；请提高额度/停机线或选择本月临时放行。' : '当前用量已低于停机线，解除后下次达到停机线会重新熔断。'}</small></div>
        </label>
        <label className={`radio-card${override ? ' is-active' : ''}`}>
          <input type="radio" name="guard-reset" checked={override} onChange={() => setOverride(true)} />
          <div><strong>本月临时放行</strong><small>本账期剩余时间不再自动熔断；可随时在流量池上点击“重新布防”恢复保护。</small></div>
        </label>
      </div>
      {error && <Callout tone="danger">{error}</Callout>}
    </Modal>
  )
}

// ---------- Exports used by other components unnecessarily kept private-free ----------

export function InstanceInfoGrid({ instance }: { instance: InstanceView }) {
  return (
    <div className="kv-list kv-list--grid">
      <div><span>云实例 ID</span><code>{instance.instance_id}</code></div>
      <div><span>地域</span><span>{regionLabel(instance.region_id)}</span></div>
      <div><span>云账号</span><span>{instance.account_name} · {instance.site_type === 'international' ? '国际站' : '中国站'}</span></div>
      <div><span>流量池</span><span>{instance.pool_name} · {scopeLabel(instance.scope)}</span></div>
      <div><span>实例规格</span><span>{instance.instance_type || '—'}</span></div>
      <div><span>计费方式</span><span>{[instance.charge_type, instance.internet_charge_type].filter(Boolean).join(' · ') || '—'}</span></div>
      <div><span>网络类型</span><span>{instance.network_type || '—'}</span></div>
      <div><span>CDT 适用性</span><span className={instance.cdt_eligible ? 'text-ok' : 'text-warn'}>{instance.cdt_eligible ? '适用' : '不适用'}{instance.eligibility_reason ? ` · ${instance.eligibility_reason}` : ''}</span></div>
    </div>
  )
}

export function InstanceStatusPill({ instance }: { instance: InstanceView }) {
  return <StatusPill tone={statusTone(instance.status)} pulsing={instance.status === 'Starting' || instance.status === 'Stopping'}>{statusLabel(instance.status)}</StatusPill>
}

export function stopModeText(instance: InstanceView): string {
  return stopModeLabel(instance.stop_mode)
}
