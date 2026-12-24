import { useEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, Check, ChevronLeft, ChevronRight, Cloud, ListChecks, Search, Server, ShieldCheck } from 'lucide-react'
import { apiPost, errorMessage } from '../api'
import { useApp } from '../state'
import type { CreateAccountPayload, DiscoveredInstance, Scope, SiteType } from '../types'
import { defaultQuotaForScope, formatPercent, REGIONS, regionLabel, scopeLabel, shortenLabel, siteLabel, statusLabel } from '../utils'
import { Callout, Field, Modal, Spinner, StatusPill, Toggle } from './ui'

const emptyForm = {
  name: '',
  siteType: 'china' as SiteType,
  accessKeyId: '',
  accessKeySecret: '',
  regionId: 'cn-hangzhou',
}

export function AccountWizard({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: () => void }) {
  const { settings, overview, toast } = useApp()
  const singleMode = settings?.panel_mode === 'single'
  const [step, setStep] = useState(0)
  const [form, setForm] = useState(emptyForm)
  const [discovering, setDiscovering] = useState(false)
  const [instances, setInstances] = useState<DiscoveredInstance[] | null>(null)
  const [selected, setSelected] = useState<Record<string, DiscoveredInstance>>({})
  const [poolName, setPoolName] = useState('')
  const [poolNameEdited, setPoolNameEdited] = useState(false)
  const [quotaGB, setQuotaGB] = useState(20)
  const [warningGB, setWarningGB] = useState(16)
  const [stopGB, setStopGB] = useState(18)
  const [thresholdsTouched, setThresholdsTouched] = useState(false)
  const [guardMode, setGuardMode] = useState<'stop' | 'notify_only' | 'off'>('stop')
  const [autoRecover, setAutoRecover] = useState(false)
  const [sharedConfirmed, setSharedConfirmed] = useState(false)
  const [stopMode, setStopMode] = useState<'StopCharging' | 'KeepCharging'>('StopCharging')
  const [aliases, setAliases] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const discoverySeq = useRef(0)

  const region = REGIONS.find((r) => r.id === form.regionId)
  const scope: Scope = region?.scope || 'china'
  const selectedList = useMemo(() => Object.values(selected), [selected])
  const singleBlocked = singleMode && (overview?.pools.length || 0) > 0

  // Invalidate in-flight discovery when credentials/region change or the modal
  // closes, so late responses never populate another region/account's list.
  useEffect(() => {
    if (!open) {
      discoverySeq.current += 1
      setDiscovering(false)
    }
  }, [open])

  const invalidateDiscovery = () => {
    discoverySeq.current += 1
    setDiscovering(false)
    setInstances(null)
    setSelected({})
  }

  const reset = () => {
    discoverySeq.current += 1
    setDiscovering(false)
    setStep(0)
    setForm(emptyForm)
    setInstances(null)
    setSelected({})
    setPoolName('')
    setPoolNameEdited(false)
    setQuotaGB(20)
    setWarningGB(16)
    setStopGB(18)
    setThresholdsTouched(false)
    setGuardMode('stop')
    setAutoRecover(false)
    setSharedConfirmed(false)
    setStopMode('StopCharging')
    setAliases({})
    setError('')
    setBusy(false)
  }

  const close = () => {
    if (busy) return
    reset()
    onClose()
  }

  const onQuotaChange = (value: number) => {
    setQuotaGB(value)
    if (!thresholdsTouched && value > 0) {
      setWarningGB(Number((value * 0.8).toFixed(2)))
      setStopGB(Number((value * 0.9).toFixed(2)))
    }
  }

  const discover = async () => {
    setError('')
    if (!form.name.trim() || !form.accessKeyId.trim() || !form.accessKeySecret.trim()) {
      return setError('请填写账号名称、AccessKey ID 和 AccessKey Secret')
    }
    const seq = ++discoverySeq.current
    setDiscovering(true)
    try {
      const res = await apiPost<{ scope: Scope; instances: DiscoveredInstance[] }>('/api/v1/discovery', {
        site_type: form.siteType, access_key_id: form.accessKeyId.trim(), access_key_secret: form.accessKeySecret.trim(), region_id: form.regionId,
      })
      if (discoverySeq.current !== seq) return
      setInstances(res.instances)
      setSelected({})
      const defaultQuota = defaultQuotaForScope(res.scope)
      setQuotaGB(defaultQuota)
      setWarningGB(Number((defaultQuota * 0.8).toFixed(2)))
      setStopGB(Number((defaultQuota * 0.9).toFixed(2)))
      setThresholdsTouched(false)
      if (!poolNameEdited) setPoolName(`${form.name.trim()} · ${scopeLabel(res.scope)}`)
    } catch (err) {
      if (discoverySeq.current !== seq) return
      setInstances(null)
      setError(errorMessage(err))
    } finally {
      if (discoverySeq.current === seq) setDiscovering(false)
    }
  }

  const toggleInstance = (inst: DiscoveredInstance) => {
    if (!inst.cdt_eligible) return
    setSelected((current) => {
      if (singleMode) {
        if (current[inst.instance_id]) return {}
        return { [inst.instance_id]: inst }
      }
      const next = { ...current }
      if (next[inst.instance_id]) delete next[inst.instance_id]
      else next[inst.instance_id] = inst
      return next
    })
  }

  const selectAllEligible = () => {
    if (!instances) return
    const next: Record<string, DiscoveredInstance> = {}
    for (const inst of instances) if (inst.cdt_eligible) next[inst.instance_id] = inst
    setSelected(singleMode ? Object.fromEntries(Object.entries(next).slice(0, 1)) : next)
  }

  const goNext = () => {
    setError('')
    if (step === 0) {
      if (!instances) return setError('请先点击“发现实例”校验 AccessKey 并加载实例列表')
      if (selectedList.length === 0) return setError('请至少选择一个适用 CDT 的实例')
      if (singleMode && selectedList.length !== 1) return setError('单机模式只能选择 1 个主实例')
      if (!poolName.trim()) setPoolName(`${form.name.trim()} · ${scopeLabel(scope)}`)
      setStep(1)
      return
    }
    void submit()
  }

  const submit = async () => {
    setError('')
    if (quotaGB <= 0) return setError('流量额度必须大于 0')
    if (warningGB <= 0 || stopGB <= 0) return setError('预警线和停机线必须大于 0')
    if (warningGB >= stopGB) return setError('预警线必须小于停机线')
    if (stopGB > quotaGB + 1e-9) return setError('停机线不能高于额度')
    if (singleMode && !sharedConfirmed) return setError('单机模式需要确认“账号共享池”说明')
    const payload: CreateAccountPayload = {
      name: form.name.trim(),
      site_type: form.siteType,
      access_key_id: form.accessKeyId.trim(),
      access_key_secret: form.accessKeySecret.trim(),
      region_id: form.regionId,
      pool: {
        name: poolName.trim() || `${form.name.trim()} · ${scopeLabel(scope)}`,
        quota_gb: quotaGB, warning_gb: warningGB, stop_gb: stopGB, guard_mode: guardMode, auto_recover: autoRecover,
      },
      instances: selectedList.map((inst) => ({
        instance_id: inst.instance_id,
        name: shortenLabel(inst.name || inst.instance_id),
        public_alias: shortenLabel((aliases[inst.instance_id] || inst.name || inst.instance_id).trim()),
        stop_mode: stopMode,
        guard_auto_stop: true,
        keepalive_enabled: false,
        schedule_enabled: false,
        schedule_mode: 'simple',
        start_time: '08:00',
        stop_time: '23:30',
        start_cron: '',
        stop_cron: '',
      })),
    }
    setBusy(true)
    try {
      await apiPost('/api/v1/accounts', payload)
      toast('云账号与流量池已添加，正在后台拉取流量数据', 'success')
      onCreated()
      reset()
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
      onClose={close}
      title="接入阿里云账号"
      subtitle="凭据仅加密保存在本机；建议使用只授予 CDT 查询、ECS 查询/启停和可选 BSS 只读权限的 RAM 用户。"
      size="xl"
      footer={(
        <>
          <span className="modal__step">步骤 {step + 1} / 2</span>
          {step > 0 ? (
            <button type="button" className="btn btn--ghost" onClick={() => { setError(''); setStep(0) }} disabled={busy}><ChevronLeft size={16} />上一步</button>
          ) : null}
          <button type="button" className="btn btn--primary" onClick={goNext} disabled={busy || singleBlocked}>
            {busy ? <Spinner size={15} /> : null}
            {step === 0 ? '下一步：流量池与保护' : '完成接入'}
            {step === 0 ? <ChevronRight size={16} /> : <Check size={16} />}
          </button>
        </>
      )}
    >
      {singleBlocked && (
        <Callout tone="warn" title="单机模式已存在配置">
          单机模式只能管理 1 个账号、1 个流量池和 1 个实例。请先在“设置”中切换到多机模式，或删除现有配置后再接入。
        </Callout>
      )}

      <div className="wizard-steps">
        <div className={`wizard-step${step === 0 ? ' is-active' : step > 0 ? ' is-done' : ''}`}><span>1</span><div><strong>云账号与实例</strong><small>校验 AccessKey 并发现 ECS</small></div></div>
        <div className="wizard-step__line" />
        <div className={`wizard-step${step === 1 ? ' is-active' : ''}`}><span>2</span><div><strong>流量池与保护</strong><small>额度、预警线、停机线与停机模式</small></div></div>
      </div>

      {step === 0 && (
        <div className="wizard-body">
          <section className="form-section">
            <div className="form-section__title"><span><Cloud size={16} /></span><div><h3>云账号</h3><p>支持中国站与国际站；AccessKey 只用于调用阿里云 API。</p></div></div>
            <div className="form-grid form-grid--2">
              <Field label="账号显示名称">
                <input className="input" value={form.name} maxLength={100} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="例如：主力账号 / 香港业务" />
              </Field>
              <Field label="站点">
                <select className="select" value={form.siteType} onChange={(e) => { invalidateDiscovery(); setForm({ ...form, siteType: e.target.value as SiteType }) }}>
                  <option value="china">阿里云中国站（CNY）</option>
                  <option value="international">阿里云国际站（USD）</option>
                </select>
              </Field>
              <Field label="AccessKey ID">
                <input className="input" value={form.accessKeyId} onChange={(e) => { invalidateDiscovery(); setForm({ ...form, accessKeyId: e.target.value }) }} placeholder="LTAI..." autoComplete="off" spellCheck={false} />
              </Field>
              <Field label="AccessKey Secret">
                <input className="input" type="password" value={form.accessKeySecret} onChange={(e) => { invalidateDiscovery(); setForm({ ...form, accessKeySecret: e.target.value }) }} placeholder="仅保存在本机，加密存储" autoComplete="new-password" />
              </Field>
              <Field label="实例所在地域" hint="CDT 流量池按中国大陆 / 非中国大陆划分；同一账号可添加多个流量池。">
                <select className="select" value={form.regionId} onChange={(e) => { invalidateDiscovery(); setForm({ ...form, regionId: e.target.value }); if (!poolNameEdited) setPoolName('') }}>
                  {REGIONS.map((r) => <option key={r.id} value={r.id}>{r.label} · {r.id}</option>)}
                </select>
              </Field>
              <div className="field field--action">
                <span className="field__label">校验并发现实例</span>
                <button type="button" className="btn btn--soft" onClick={() => void discover()} disabled={discovering}>
                  {discovering ? <Spinner size={15} /> : <Search size={15} />}
                  {discovering ? '正在调用阿里云…' : '发现该地域的 ECS'}
                </button>
              </div>
            </div>
          </section>

          {error && <Callout tone="danger">{error}</Callout>}

          {instances && (
            <section className="form-section">
              <div className="form-section__title form-section__title--row">
                <div className="form-section__title-left"><span><ListChecks size={16} /></span><div><h3>选择要托管的实例</h3><p>{regionLabel(form.regionId)} · 共发现 {instances.length} 台，仅“按流量计费且适用 CDT”的实例可用于流量保护。</p></div></div>
                {!singleMode && instances.some((i) => i.cdt_eligible) && (
                  <button type="button" className="btn btn--ghost btn--sm" onClick={selectAllEligible}>全选适用实例</button>
                )}
              </div>
              {instances.length === 0 ? (
                <Callout tone="warn">该地域没有发现 ECS 实例，请检查地域或 RAM 权限（需要 ecs:DescribeInstances）。</Callout>
              ) : (
                <div className="discover-list">
                  {instances.map((inst) => {
                    const active = Boolean(selected[inst.instance_id])
                    return (
                      <button
                        type="button"
                        key={inst.instance_id}
                        className={`discover-item${active ? ' is-selected' : ''}${inst.cdt_eligible ? '' : ' is-disabled'}`}
                        onClick={() => toggleInstance(inst)}
                        disabled={!inst.cdt_eligible}
                      >
                        <span className={`checkbox${active ? ' is-checked' : ''}`}>{active && <Check size={13} />}</span>
                        <span className="discover-item__main">
                          <strong>{inst.name || inst.instance_id}</strong>
                          <code>{inst.instance_id}</code>
                          <small>{[inst.instance_type, inst.status ? statusLabel(inst.status) : '', inst.internet_charge_type || inst.charge_type].filter(Boolean).join(' · ')}</small>
                        </span>
                        <span className="discover-item__side">
                          {inst.cdt_eligible ? <StatusPill tone="ok">适用 CDT</StatusPill> : <StatusPill tone="muted">不适用</StatusPill>}
                          {!inst.cdt_eligible && <small className="discover-item__reason">{inst.eligibility_reason}</small>}
                        </span>
                      </button>
                    )
                  })}
                </div>
              )}
              {singleMode && (
                <Callout tone="warn" title="单机模式说明：流量属于账号共享池">
                  单机模式只托管 1 个主实例，但 CDT 额度由同账号下同一区域池的 ECS / EIP / CLB 等共同消耗。面板会展示“账号共享池”用量；若同池还有其它实例，建议改用多机模式。
                </Callout>
              )}
            </section>
          )}
        </div>
      )}

      {step === 1 && (
        <div className="wizard-body">
          <div className="onboarding-summary">
            <div><span>云账号</span><strong>{form.name}</strong><small>{siteLabel(form.siteType)} · {regionLabel(form.regionId)}</small></div>
            <div><span>流量池类型</span><strong>{scopeLabel(scope)}</strong><small>账号共享池</small></div>
            <div><span>已选实例</span><strong>{selectedList.length} 台</strong><small>{selectedList.map((i) => i.name || i.instance_id).join('、')}</small></div>
          </div>

          <section className="form-section">
            <div className="form-section__title"><span><ShieldCheck size={16} /></span><div><h3>流量额度与保护线</h3><p>官方免费额度参考：中国内地 20 GB/月、非中国内地 200 GB/月；请以阿里云控制台为准并可按需修改。</p></div></div>
            <div className="form-grid form-grid--4">
              <Field label="流量池名称" className="span-2">
                <input className="input" value={poolName} onChange={(e) => { setPoolName(e.target.value); setPoolNameEdited(true) }} placeholder="例如：主力账号 · 中国内地" />
              </Field>
              <Field label="本月额度（GB）">
                <input className="input" type="number" min={0.1} step="0.1" value={quotaGB} onChange={(e) => onQuotaChange(Number(e.target.value))} />
              </Field>
              <Field label="保护模式">
                <select className="select" value={guardMode} onChange={(e) => setGuardMode(e.target.value as typeof guardMode)}>
                  <option value="stop">达到停机线自动关机</option>
                  <option value="notify_only">仅通知，不关机</option>
                  <option value="off">关闭流量保护</option>
                </select>
              </Field>
              <Field label="预警线（GB）" hint={quotaGB > 0 ? `约 ${formatPercent((warningGB / quotaGB) * 100)}` : undefined}>
                <input className="input" type="number" min={0.01} step="0.1" value={warningGB} onChange={(e) => { setThresholdsTouched(true); setWarningGB(Number(e.target.value)) }} />
              </Field>
              <Field label="停机线（GB）" hint={quotaGB > 0 ? `约 ${formatPercent((stopGB / quotaGB) * 100)}；预留延迟缓冲` : undefined}>
                <input className="input" type="number" min={0.01} step="0.1" value={stopGB} onChange={(e) => { setThresholdsTouched(true); setStopGB(Number(e.target.value)) }} />
              </Field>
              <div className="field field--toggle span-2">
                <span className="field__label">次月自动恢复</span>
                <div className="toggle-row">
                  <Toggle checked={autoRecover} onChange={setAutoRecover} label="次月自动恢复" />
                  <div><strong>新账期自动拉起因熔断停机的实例</strong><small>默认关闭；人工停机与保活暂停的实例不会被自动恢复。</small></div>
                </div>
              </div>
            </div>
            <Callout tone="info">
              CDT 数据存在延迟（账单最长 6 小时出账），停机线是“止损线”而不是实时封顶。建议保留 10% 左右余量，并在实例上配合带宽限制。
            </Callout>
          </section>

          <section className="form-section">
            <div className="form-section__title"><span><Server size={16} /></span><div><h3>实例默认设置</h3><p>更细的计划、保活和别名可接入后在实例设置中调整。</p></div></div>
            <div className="segmented segmented--wide">
              <button type="button" className={stopMode === 'StopCharging' ? 'is-active' : ''} onClick={() => setStopMode('StopCharging')}>
                <strong>节省停机（推荐）</strong><small>释放 vCPU/内存/固定公网 IP，保留云盘与私网 IP，计算停止计费</small>
              </button>
              <button type="button" className={stopMode === 'KeepCharging' ? 'is-active' : ''} onClick={() => setStopMode('KeepCharging')}>
                <strong>普通停机</strong><small>仅停止实例运行，计算资源继续计费，适合需要保留固定公网 IP 的场景</small>
              </button>
            </div>
            <div className="alias-grid">
              {selectedList.map((inst) => (
                <Field key={inst.instance_id} label={`公开别名 · ${inst.name || inst.instance_id}`} hint="显示在公开状态页，不要填写敏感主机名或 IP">
                  <input className="input" maxLength={100} value={aliases[inst.instance_id] ?? shortenLabel(inst.name || inst.instance_id)} onChange={(e) => setAliases({ ...aliases, [inst.instance_id]: e.target.value })} placeholder="公开别名" />
                </Field>
              ))}
            </div>
          </section>

          {singleMode && (
            <label className="check-row">
              <input type="checkbox" checked={sharedConfirmed} onChange={(e) => setSharedConfirmed(e.target.checked)} />
              <span>我确认理解：本模式展示并保护的是<strong>账号共享流量池</strong>；若该账号同池还有其他 CDT 流量来源，将共用额度并按池触发熔断。</span>
            </label>
          )}
          {error && <Callout tone="danger"><AlertTriangle size={16} /> {error}</Callout>}
        </div>
      )}
    </Modal>
  )
}
