import { useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle, Bell, Check, Cloud, Eye, EyeOff, Globe2, LockKeyhole, Mail, Plus, RefreshCw,
  Send, Server, Settings2, ShieldAlert, ShieldCheck, Trash2, Webhook, XCircle,
} from 'lucide-react'
import { apiDelete, apiPatch, apiPost, apiPut, errorMessage, waitJob } from '../api'
import { AccountWizard } from '../components/AccountWizard'
import { AddInstanceModal, CreatePoolModal, GuardResetModal, PoolSettingsModal } from '../components/SettingsModals'
import { Callout, ConfirmDialog, CopyButton, EmptyState, Field, Modal, Spinner, StatusPill, Toggle } from '../components/ui'
import { useApp } from '../state'
import type { Job, NotificationConfig, PoolView, Settings } from '../types'
import { formatGB, formatPercent, guardModeLabel, protectionLabel, protectionTone, shortScopeLabel, siteLabel, timeAgo } from '../utils'

type TabKey = 'general' | 'public' | 'notifications' | 'resources' | 'security'

const TABS: Array<{ key: TabKey; label: string; icon: typeof Settings2 }> = [
  { key: 'general', label: '常规', icon: Settings2 },
  { key: 'public', label: '公开页面', icon: Globe2 },
  { key: 'notifications', label: '通知', icon: Bell },
  { key: 'resources', label: '账号与流量池', icon: Cloud },
  { key: 'security', label: '模式与安全', icon: ShieldCheck },
]

const TIMEZONES = [
  ['Asia/Shanghai', '北京时间（Asia/Shanghai）'],
  ['Asia/Hong_Kong', '香港（Asia/Hong_Kong）'],
  ['Asia/Singapore', '新加坡（Asia/Singapore）'],
  ['Asia/Tokyo', '东京（Asia/Tokyo）'],
  ['UTC', '协调世界时（UTC）'],
  ['Europe/London', '伦敦（Europe/London）'],
  ['Europe/Berlin', '德国（Europe/Berlin）'],
  ['America/Los_Angeles', '洛杉矶（America/Los_Angeles）'],
  ['America/New_York', '纽约（America/New_York）'],
]

export function SettingsPage() {
  const { settings, overview, refreshOverview, refreshSettings, setSettings, refreshBootstrap, navigate, toast } = useApp()
  const initialTab = (new URLSearchParams(window.location.search).get('tab') as TabKey | null) || 'general'
  const [tab, setTab] = useState<TabKey>(TABS.some((t) => t.key === initialTab) ? initialTab : 'general')
  const [saving, setSaving] = useState('')
  const [error, setError] = useState('')

  // general
  const [timezone, setTimezone] = useState('Asia/Shanghai')
  const [interval, setIntervalSec] = useState(300)
  const [billingEnabled, setBillingEnabled] = useState(true)
  // public
  const [publicEnabled, setPublicEnabled] = useState(false)
  const [publicHistory, setPublicHistory] = useState(false)
  // notifications
  const [notifications, setNotifications] = useState<NotificationConfig | null>(null)
  const [testing, setTesting] = useState('')
  // security
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  // resources
  const [accountWizardOpen, setAccountWizardOpen] = useState(false)
  const [poolEdit, setPoolEdit] = useState<PoolView | null>(null)
  const [addInstancePool, setAddInstancePool] = useState<PoolView | null>(null)
  const [guardResetPool, setGuardResetPool] = useState<PoolView | null>(null)
  const [renaming, setRenaming] = useState<{ id: number; name: string } | null>(null)
  const [renameValue, setRenameValue] = useState('')
  const [deletingAccount, setDeletingAccount] = useState<{ id: number; name: string } | null>(null)
  const [addingPoolAccount, setAddingPoolAccount] = useState<{ id: number; name: string } | null>(null)
  const [deletingPool, setDeletingPool] = useState<PoolView | null>(null)
  const [deletePoolBusy, setDeletePoolBusy] = useState(false)
  const [resourceBusy, setResourceBusy] = useState('')
  const [confirmBusy, setConfirmBusy] = useState(false)

  // Track unsaved edits per section so saving one tab (or refreshing settings
  // in context) never wipes drafts the admin is still editing on another tab.
  const dirtyRef = useRef({ general: false, public: false, notifications: false })

  useEffect(() => {
    if (!settings) return
    if (!dirtyRef.current.general) {
      setTimezone(settings.timezone || 'Asia/Shanghai')
      setIntervalSec(settings.guard_interval_sec || 300)
      setBillingEnabled(settings.billing_enabled)
    }
    if (!dirtyRef.current.public) {
      setPublicEnabled(settings.public_enabled)
      setPublicHistory(settings.public_show_history)
    }
    if (!dirtyRef.current.notifications) {
      setNotifications(structuredClone(settings.notifications))
    }
  }, [settings])

  const accounts = useMemo(() => {
    const map = new Map<number, { id: number; name: string; site: string; pools: PoolView[] }>()
    for (const pool of overview?.pools || []) {
      const existing = map.get(pool.account_id)
      if (existing) existing.pools.push(pool)
      else map.set(pool.account_id, { id: pool.account_id, name: pool.account_name, site: pool.site_type, pools: [pool] })
    }
    return Array.from(map.values())
  }, [overview])

  const instancesByPool = useMemo(() => {
    const map = new Map<number, number>()
    for (const inst of overview?.instances || []) map.set(inst.pool_id, (map.get(inst.pool_id) || 0) + 1)
    return map
  }, [overview])

  const switchTab = (next: TabKey) => {
    setTab(next)
    setError('')
    window.history.replaceState({}, '', next === 'general' ? '/settings' : `/settings?tab=${next}`)
  }

  const saveSettings = async (patch: Partial<Settings>, section: string): Promise<Settings | null> => {
    if (!settings) return null
    setSaving(section)
    setError('')
    try {
      const payload = {
        timezone: patch.timezone ?? settings.timezone,
        public_enabled: patch.public_enabled ?? settings.public_enabled,
        public_show_history: patch.public_show_history ?? settings.public_show_history,
        guard_interval_sec: patch.guard_interval_sec ?? settings.guard_interval_sec,
        billing_enabled: patch.billing_enabled ?? settings.billing_enabled,
        notifications: patch.notifications ?? settings.notifications,
      }
      const saved = await apiPut<Settings>('/api/v1/settings', payload)
      if (section === 'general' || section === 'public' || section === 'notifications') {
        dirtyRef.current[section] = false
      }
      setSettings(saved)
      await refreshBootstrap()
      toast('设置已保存', 'success')
      return saved
    } catch (err) {
      const message = errorMessage(err)
      setError(message)
      toast(message, 'error')
      return null
    } finally {
      setSaving('')
    }
  }

  const updateNotifications = (mutator: (draft: NotificationConfig) => void) => {
    dirtyRef.current.notifications = true
    setNotifications((prev) => {
      if (!prev) return prev
      const next = structuredClone(prev)
      mutator(next)
      return next
    })
  }

  const saveNotifications = async () => {
    if (!notifications) return null
    return saveSettings({ notifications }, 'notifications')
  }

  const testChannel = async (channel: 'email' | 'telegram' | 'webhook') => {
    const saved = await saveNotifications()
    if (!saved) return
    setTesting(channel)
    try {
      const job = await apiPost<Job>(`/api/v1/notifications/test/${channel}`)
      const done = await waitJob(job.id)
      if (done.status === 'failed') throw new Error(done.error || '测试通知发送失败')
      toast('测试通知已发送，请检查接收端', 'success')
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setTesting('')
    }
  }

  const changePassword = async () => {
    setError('')
    if (!currentPassword || !newPassword) return setError('请填写当前密码和新密码')
    if (newPassword.length < 10) return setError('新密码至少需要 10 个字符')
    if (newPassword.length > 256) return setError('新密码不能超过 256 个字符')
    if (newPassword !== confirmPassword) return setError('两次输入的新密码不一致')
    setSaving('password')
    try {
      await apiPut('/api/v1/admin/password', { current_password: currentPassword, new_password: newPassword })
      toast('管理员密码已更新，其他设备的登录会话已失效', 'success')
      setCurrentPassword(''); setNewPassword(''); setConfirmPassword('')
    } catch (err) {
      setError(errorMessage(err))
      toast(errorMessage(err), 'error')
    } finally {
      setSaving('')
    }
  }

  const switchMode = async (mode: 'single' | 'multi') => {
    if (!settings || settings.panel_mode === mode) return
    setSaving('mode'); setError('')
    try {
      await apiPost('/api/v1/system/mode', { mode })
      await Promise.all([refreshSettings(), refreshOverview(true), refreshBootstrap()])
      toast(mode === 'single' ? '已切换为单机模式' : '已切换为多机模式', 'success')
    } catch (err) {
      setError(errorMessage(err))
      toast(errorMessage(err), 'error')
    } finally {
      setSaving('')
    }
  }

  const poolAction = async (pool: PoolView, fn: () => Promise<unknown>, okMessage: string) => {
    setResourceBusy(`pool-${pool.id}`)
    try {
      await fn()
      toast(okMessage, 'success')
      await refreshOverview(true)
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setResourceBusy('')
    }
  }

  const renameAccount = async () => {
    if (!renaming) return
    if (!renameValue.trim()) return toast('账号名称不能为空', 'error')
    setSaving('rename')
    try {
      await apiPatch(`/api/v1/accounts/${renaming.id}`, { name: renameValue.trim() })
      toast('账号名称已更新', 'success')
      setRenaming(null)
      await refreshOverview(true)
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setSaving('')
    }
  }

  const deleteAccount = async () => {
    if (!deletingAccount) return
    setConfirmBusy(true)
    try {
      await apiDelete(`/api/v1/accounts/${deletingAccount.id}`)
      toast('云账号及其流量池、实例已从面板移除，自动监控已停止', 'success')
      setDeletingAccount(null)
      await refreshOverview(true)
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setConfirmBusy(false)
    }
  }

  const deletePool = async () => {
    if (!deletingPool) return
    setDeletePoolBusy(true)
    try {
      await apiDelete(`/api/v1/pools/${deletingPool.id}`)
      toast('流量池及其下实例已从面板移除', 'success')
      setDeletingPool(null)
      await refreshOverview(true)
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setDeletePoolBusy(false)
    }
  }

  if (!settings || !notifications) {
    return (
      <div className="page-stack">
        <div className="panel">
          <EmptyState
            icon={<Settings2 size={26} />}
            title="设置尚未加载"
            description="正在读取系统设置；若长时间无响应，请检查服务状态后重试。"
            action={<button type="button" className="btn btn--primary" onClick={() => void refreshSettings()}>重新加载</button>}
          />
        </div>
      </div>
    )
  }

  return (
    <div className="page-stack">
      <div className="page-intro">
        <div>
          <span className="eyebrow">CONTROL SETTINGS</span>
          <h2>设置</h2>
          <p>管理轮询、公开状态页、通知渠道、云账号与访问安全。</p>
        </div>
      </div>

      <div className="settings-layout">
        <nav className="settings-nav" aria-label="设置分类">
          {TABS.map(({ key, label, icon: Icon }) => (
            <button key={key} type="button" className={tab === key ? 'is-active' : ''} onClick={() => switchTab(key)}><Icon size={16} />{label}</button>
          ))}
        </nav>
        <div className="settings-content">
          {error && <Callout tone="danger">{error}</Callout>}

          {tab === 'general' && (
            <>
              <section className="panel settings-section">
                <div className="panel__head"><div><span className="eyebrow">GENERAL</span><h3>采集与显示</h3></div></div>
                <div className="form-grid form-grid--2">
                  <Field label="业务时区" hint="用于定时开关机、计划预览与日志显示；CDT 账期始终按北京时间自然月。">
                    <select className="select" value={timezone} onChange={(e) => { dirtyRef.current.general = true; setTimezone(e.target.value) }}>
                      {TIMEZONES.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
                      {!TIMEZONES.some(([value]) => value === timezone) && <option value={timezone}>{timezone}</option>}
                    </select>
                  </Field>
                  <Field label="流量轮询间隔" hint="CDT 数据存在延迟，过于频繁的轮询不会提升实时性；达到预警线附近可适当缩短。">
                    <select className="select" value={interval} onChange={(e) => { dirtyRef.current.general = true; setIntervalSec(Number(e.target.value)) }}>
                      <option value={60}>每 60 秒</option>
                      <option value={120}>每 2 分钟</option>
                      <option value={300}>每 5 分钟（推荐）</option>
                      <option value={600}>每 10 分钟</option>
                      <option value={900}>每 15 分钟</option>
                      <option value={1800}>每 30 分钟</option>
                    </select>
                  </Field>
                </div>
                <div className="toggle-row toggle-row--bordered">
                  <Toggle checked={billingEnabled} onChange={(v) => { dirtyRef.current.general = true; setBillingEnabled(v) }} label="启用费用与账单" />
                  <div><strong>启用费用与账单自动刷新</strong><small>每 6 小时通过 BSS 读取余额、实例当月账单与 CDT 账单汇总；需授予 BSS 只读权限。</small></div>
                </div>
                <div className="settings-section__foot">
                  <button type="button" className="btn btn--primary" onClick={() => void saveSettings({ timezone, guard_interval_sec: interval, billing_enabled: billingEnabled }, 'general')} disabled={saving === 'general'}>{saving === 'general' ? <Spinner size={15} /> : null}保存常规设置</button>
                </div>
              </section>
              <section className="panel settings-section">
                <div className="panel__head"><div><span className="eyebrow">DATA FRESHNESS</span><h3>数据延迟与安全余量</h3></div></div>
                <Callout tone="info">
                  阿里云 CDT 账单最长 6 小时内出账，流量接口也不是实时计量。面板默认按 80% 预警、90% 停机，建议保留至少 10% 的额度缓冲；更严格的控制请同时在 ECS 上限制公网带宽。
                </Callout>
                <p className="muted small-note">数据超过 max(15 分钟, 3 × 轮询间隔) 未成功更新时标记为“数据过期”，此时不会执行自动开机、保活或次月自动恢复。</p>
              </section>
            </>
          )}

          {tab === 'public' && (
            <section className="panel settings-section">
              <div className="panel__head"><div><span className="eyebrow">PUBLIC STATUS PAGE</span><h3>公开只读页面</h3></div><StatusPill tone={settings.public_enabled ? 'ok' : 'muted'}>{settings.public_enabled ? '已开启' : '默认关闭'}</StatusPill></div>
              <div className="toggle-row toggle-row--bordered">
                <Toggle checked={publicEnabled} onChange={(v) => { dirtyRef.current.public = true; setPublicEnabled(v) }} label="开启公开访问" />
                <div><strong>允许未登录访客查看公开状态页</strong><small>访客看不到 IP、实例 ID、地域、账号、阈值、日志与账单，也不能触发刷新、开机、关机等操作。</small></div>
              </div>
              <div className="toggle-row toggle-row--bordered">
                <Toggle checked={publicHistory} onChange={(v) => { dirtyRef.current.public = true; setPublicHistory(v) }} disabled={!publicEnabled} label="公开趋势图" />
                <div><strong>公开本月累计用量趋势图</strong><small>仅返回时间点与累计流量，不包含预警线、停机线等阈值；默认关闭。</small></div>
              </div>
              <div className="public-preview-card">
                <div className="public-preview-card__head"><Eye size={16} /><strong>公开字段清单</strong></div>
                <div className="public-preview-card__cols">
                  <div><span className="text-ok"><Check size={14} />访客可见</span><ul><li>实例公开别名</li><li>运行状态（运行/停止/切换中）</li><li>流量池本月已用、额度、百分比</li><li>数据更新时间</li><li>可选：本月累计趋势图</li></ul></div>
                  <div><span className="text-danger"><XCircle size={14} />永不返回</span><ul><li>公网 / 私网 IPv4、IPv6</li><li>实例 ID、地域、云账号、AK 信息</li><li>阈值、停机模式、计划、保活、事件日志</li><li>余额、费用、账单与错误详情</li><li>任何管理端接口与操作按钮</li></ul></div>
                </div>
              </div>
              <div className="settings-link-row">
                <code>{window.location.origin}/</code>
                <CopyButton text={`${window.location.origin}/`} label="复制公开链接" />
                <button type="button" className="btn btn--ghost btn--sm" onClick={() => navigate('/')}>打开公开页</button>
              </div>
              <div className="settings-section__foot">
                <button type="button" className="btn btn--primary" onClick={() => void saveSettings({ public_enabled: publicEnabled, public_show_history: publicHistory }, 'public')} disabled={saving === 'public'}>{saving === 'public' ? <Spinner size={15} /> : null}保存公开页设置</button>
              </div>
            </section>
          )}

          {tab === 'notifications' && (
            <>
              <div className="settings-savebar">
                <span className="muted">已启用的渠道会接收预警、熔断、自动启停失败、数据过期等事件通知。</span>
                <button type="button" className="btn btn--primary" onClick={() => void saveNotifications()} disabled={saving === 'notifications'}>{saving === 'notifications' ? <Spinner size={15} /> : null}保存通知设置</button>
              </div>
              <NotificationCard
                icon={<Mail size={18} />} title="邮件 SMTP" description="支持 SSL（465）或 STARTTLS（587）。"
                enabled={notifications.email.enabled} onEnabled={(v) => updateNotifications((d) => { d.email.enabled = v })}
                onTest={() => void testChannel('email')} testing={testing === 'email'}
              >
                <div className="form-grid form-grid--2">
                  <Field label="SMTP 服务器"><input className="input" value={notifications.email.host} onChange={(e) => updateNotifications((d) => { d.email.host = e.target.value })} placeholder="smtp.example.com" /></Field>
                  <Field label="端口"><input className="input" type="number" value={notifications.email.port} onChange={(e) => updateNotifications((d) => { d.email.port = Number(e.target.value) })} /></Field>
                  <Field label="用户名"><input className="input" value={notifications.email.username} onChange={(e) => updateNotifications((d) => { d.email.username = e.target.value })} placeholder="noreply@example.com" /></Field>
                  <Field label="密码 / 授权码" hint={notifications.email.password_configured ? '已配置，留空保持不变' : '未配置'}>
                    <input className="input" type="password" value={notifications.email.password || ''} onChange={(e) => updateNotifications((d) => { d.email.password = e.target.value })} placeholder={notifications.email.password_configured ? '••••••••（留空保持不变）' : 'SMTP 密码或授权码'} autoComplete="new-password" />
                  </Field>
                  <Field label="收件人"><input className="input" value={notifications.email.to} onChange={(e) => updateNotifications((d) => { d.email.to = e.target.value })} placeholder="ops@example.com" /></Field>
                  <Field label="加密方式">
                    <select className="select" value={notifications.email.security} onChange={(e) => updateNotifications((d) => { d.email.security = e.target.value })}>
                      <option value="ssl">SSL / TLS（推荐）</option>
                      <option value="starttls">STARTTLS</option>
                      <option value="tls">STARTTLS</option>
                      <option value="none">不加密</option>
                    </select>
                  </Field>
                </div>
              </NotificationCard>
              <NotificationCard
                icon={<Send size={18} />} title="Telegram Bot" description="通过 Bot API 发送消息；可填写自定义 API 地址与 HTTP/SOCKS5 代理。"
                enabled={notifications.telegram.enabled} onEnabled={(v) => updateNotifications((d) => { d.telegram.enabled = v })}
                onTest={() => void testChannel('telegram')} testing={testing === 'telegram'}
              >
                <div className="form-grid form-grid--2">
                  <Field label="Bot Token" hint={notifications.telegram.token_configured ? '已配置，留空保持不变' : '从 @BotFather 获取'}>
                    <input className="input" type="password" value={notifications.telegram.token || ''} onChange={(e) => updateNotifications((d) => { d.telegram.token = e.target.value })} placeholder={notifications.telegram.token_configured ? '••••••••（留空保持不变）' : '123456:ABC...'} autoComplete="new-password" />
                  </Field>
                  <Field label="Chat ID"><input className="input" value={notifications.telegram.chat_id} onChange={(e) => updateNotifications((d) => { d.telegram.chat_id = e.target.value })} placeholder="例如 123456789" /></Field>
                  <Field label="API 地址" hint="留空使用官方地址；可改为自建反代地址">
                    <input className="input" value={notifications.telegram.base_url} onChange={(e) => updateNotifications((d) => { d.telegram.base_url = e.target.value })} placeholder="https://api.telegram.org" />
                  </Field>
                  <Field label="代理地址" hint="支持 http:// 或 socks5://，留空直连">
                    <input className="input" value={notifications.telegram.proxy_url} onChange={(e) => updateNotifications((d) => { d.telegram.proxy_url = e.target.value })} placeholder="socks5://127.0.0.1:1080" />
                  </Field>
                </div>
              </NotificationCard>
              <NotificationCard
                icon={<Webhook size={18} />} title="通用 Webhook" description="以 JSON POST 推送事件；配置密钥后附加 X-CDT-Signature（HMAC-SHA256）签名头。"
                enabled={notifications.webhook.enabled} onEnabled={(v) => updateNotifications((d) => { d.webhook.enabled = v })}
                onTest={() => void testChannel('webhook')} testing={testing === 'webhook'}
              >
                <div className="form-grid form-grid--2">
                  <Field label="Webhook URL"><input className="input" value={notifications.webhook.url} onChange={(e) => updateNotifications((d) => { d.webhook.url = e.target.value })} placeholder="https://example.com/hooks/cdt" /></Field>
                  <Field label="签名密钥（可选）" hint={notifications.webhook.secret_configured ? '已配置，留空保持不变' : '用于验证请求来源'}>
                    <input className="input" type="password" value={notifications.webhook.secret || ''} onChange={(e) => updateNotifications((d) => { d.webhook.secret = e.target.value })} placeholder={notifications.webhook.secret_configured ? '••••••••（留空保持不变）' : '可选签名密钥'} autoComplete="new-password" />
                  </Field>
                </div>
                <p className="muted small-note">推送体包含 <code>id / type / title / summary / fields / created_at</code>，签名为 <code>sha256=HMAC(secret, rawBody)</code>。</p>
              </NotificationCard>
            </>
          )}

          {tab === 'resources' && (
            <>
              <div className="settings-savebar">
                <span className="muted">单机模式限制 1 个账号、1 个流量池和 1 个实例；多机模式可接入多个账号并批量管理。</span>
                <button type="button" className="btn btn--primary" onClick={() => setAccountWizardOpen(true)} disabled={settings.panel_mode === 'single' && (overview?.pools.length || 0) > 0}><Plus size={16} />添加云账号</button>
              </div>
              {accounts.length === 0 && <div className="panel"><Callout tone="info">尚未添加云账号。点击右上角“添加云账号”开始接入。</Callout></div>}
              {accounts.map((account) => (
                <section key={account.id} className="panel account-card">
                  <header className="account-card__head">
                    <div>
                      <div className="account-card__title"><h3>{account.name}</h3><span className="chip">{siteLabel(account.site)}</span><span className="chip">{account.pools.length} 个流量池</span></div>
                      <p>凭据已加密存储，Secret 永不回显。</p>
                    </div>
                    <div className="account-card__actions">
                      {settings.panel_mode === 'multi' && account.pools.length < 2 && (
                        <button type="button" className="btn btn--soft btn--sm" onClick={() => setAddingPoolAccount({ id: account.id, name: account.name })}><Plus size={14} />添加流量池</button>
                      )}
                      <button type="button" className="btn btn--ghost btn--sm" onClick={() => { setRenaming({ id: account.id, name: account.name }); setRenameValue(account.name) }}>重命名</button>
                      <button type="button" className="btn btn--danger btn--sm" onClick={() => setDeletingAccount({ id: account.id, name: account.name })}><Trash2 size={14} />删除账号</button>
                    </div>
                  </header>
                  {account.pools.map((pool) => {
                    const poolInstances = (overview?.instances || []).filter((i) => i.pool_id === pool.id)
                    return (
                      <div key={pool.id} className="pool-row">
                        <div className="pool-row__main">
                          <div className="pool-row__title"><strong>{pool.name}</strong><span className="chip">{shortScopeLabel(pool.scope)}</span><StatusPill tone={protectionTone(pool.protection_status)}>{protectionLabel(pool.protection_status)}</StatusPill></div>
                          <div className="pool-row__stats">
                            <span>已用 <strong>{formatGB(pool.used_gb)}</strong> / {formatGB(pool.quota_gb, 0)}（{formatPercent(pool.percentage)}）</span>
                            <span>停机线 {formatGB(pool.stop_gb, 1)}</span>
                            <span>{guardModeLabel(pool.guard_mode)}</span>
                            <span>{pool.auto_recover ? '次月自动恢复开' : '次月自动恢复关'}</span>
                            <span>更新 {timeAgo(pool.fetched_at)}</span>
                          </div>
                          <div className="pool-row__instances">
                            <span className="muted">实例（{poolInstances.length}/{instancesByPool.get(pool.id) || 0}）：</span>
                            {poolInstances.map((inst) => (
                              <button type="button" key={inst.id} className="instance-chip" onClick={() => navigate(`/instances/${inst.id}`)}>
                                <i className={`status-orb status-orb--${inst.status === 'Running' ? 'ok' : inst.status === 'Stopped' ? 'muted' : 'warn'}`} />{inst.name}
                              </button>
                            ))}
                            {poolInstances.length === 0 && <span className="muted">暂无实例</span>}
                          </div>
                        </div>
                        <div className="pool-row__actions">
                          <button type="button" className="btn btn--ghost btn--sm" onClick={() => void poolAction(pool, () => apiPost<Job>(`/api/v1/pools/${pool.id}/refresh`), '已提交刷新任务')} disabled={resourceBusy === `pool-${pool.id}`}>{resourceBusy === `pool-${pool.id}` ? <Spinner size={14} /> : <RefreshCw size={14} />}刷新</button>
                          {(settings.panel_mode === 'multi' || poolInstances.length === 0) && <button type="button" className="btn btn--ghost btn--sm" onClick={() => setAddInstancePool(pool)}><Plus size={14} />添加实例</button>}
                          {pool.protection_status === 'latched' && <button type="button" className="btn btn--danger btn--sm" onClick={() => setGuardResetPool(pool)}><ShieldAlert size={14} />解除熔断</button>}
                          {pool.guard_paused ? (
                            <button type="button" className="btn btn--soft btn--sm" onClick={() => void poolAction(pool, () => apiPost(`/api/v1/pools/${pool.id}/guard/resume`), '已恢复流量保护')}>恢复保护</button>
                          ) : (
                            <button type="button" className="btn btn--ghost btn--sm" onClick={() => void poolAction(pool, () => apiPost(`/api/v1/pools/${pool.id}/guard/pause`), '已暂停流量保护')}>暂停保护</button>
                          )}
                          <button type="button" className="btn btn--soft btn--sm" onClick={() => setPoolEdit(pool)}><Settings2 size={14} />编辑流量池</button>
                          {account.pools.length > 1 && (
                            <button type="button" className="btn btn--ghost btn--sm text-danger" onClick={() => setDeletingPool(pool)}><Trash2 size={14} />删除</button>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </section>
              ))}
            </>
          )}

          {tab === 'security' && (
            <>
              <section className="panel settings-section">
                <div className="panel__head"><div><span className="eyebrow">PANEL MODE</span><h3>管理模式</h3></div><StatusPill tone="info">{settings.panel_mode === 'single' ? '当前：单机模式' : '当前：多机模式'}</StatusPill></div>
                <div className="mode-picker">
                  <button type="button" className={`mode-card${settings.panel_mode === 'single' ? ' is-active' : ''}`} disabled={saving === 'mode' || settings.panel_mode === 'single'} onClick={() => void switchMode('single')}>
                    <span className="mode-card__icon"><Server size={19} /></span><strong>单机模式</strong><small>只保留 1 个账号、1 个流量池、1 个实例，首页直接展示实例详情</small>
                  </button>
                  <button type="button" className={`mode-card${settings.panel_mode === 'multi' ? ' is-active' : ''}`} disabled={saving === 'mode' || settings.panel_mode === 'multi'} onClick={() => void switchMode('multi')}>
                    <span className="mode-card__icon"><Cloud size={19} /></span><strong>多机模式</strong><small>支持多个账号与实例、按流量池分组，以及批量刷新/启停/设置</small>
                  </button>
                </div>
                <p className="muted small-note">多机切回单机要求当前恰好有 1 个流量池和 1 个实例；多余实例可在实例详情页“从面板移除”。单机切到多机不会改动任何数据。</p>
              </section>

              <section className="panel settings-section">
                <div className="panel__head"><div><span className="eyebrow">ADMIN PASSWORD</span><h3>修改管理员密码</h3></div></div>
                <div className="form-grid form-grid--3">
                  <Field label="当前密码">
                    <div className="input-affix"><input className="input" type={showPassword ? 'text' : 'password'} value={currentPassword} onChange={(e) => setCurrentPassword(e.target.value)} autoComplete="current-password" /><button type="button" className="input-affix__btn" onClick={() => setShowPassword((v) => !v)} aria-label="显示或隐藏密码">{showPassword ? <EyeOff size={16} /> : <Eye size={16} />}</button></div>
                  </Field>
                  <Field label="新密码" hint="10～256 个字符"><input className="input" type={showPassword ? 'text' : 'password'} value={newPassword} maxLength={256} onChange={(e) => setNewPassword(e.target.value)} autoComplete="new-password" /></Field>
                  <Field label="确认新密码"><input className="input" type={showPassword ? 'text' : 'password'} value={confirmPassword} onChange={(e) => setConfirmPassword(e.target.value)} autoComplete="new-password" /></Field>
                </div>
                <div className="settings-section__foot">
                  <button type="button" className="btn btn--primary" onClick={() => void changePassword()} disabled={saving === 'password'}>{saving === 'password' ? <Spinner size={15} /> : <LockKeyhole size={15} />}更新密码</button>
                  <span className="muted small-note">修改后其他设备上的登录会话会立即失效，当前会话保留。</span>
                </div>
              </section>

              <section className="panel settings-section">
                <div className="panel__head"><div><span className="eyebrow">LOCAL RECOVERY</span><h3>忘记密码？通过 VPS 重置</h3></div></div>
                <Callout tone="info">系统不提供未登录的网页找回密码入口。登录 VPS 后执行以下命令即可重置，所有旧会话会失效。</Callout>
                <div className="cli-block">
                  <div><code>sudo cdt-guard-passwd</code><CopyButton text="sudo cdt-guard-passwd" /></div>
                  <div><code>sudo cdt-guard-setup-token --rotate</code><CopyButton text="sudo cdt-guard-setup-token --rotate" /></div>
                  <div><code>sudo -u cdt-guard /opt/cdt-guard/bin/cdt-guard admin reset-password --config /etc/cdt-guard/config.toml</code><CopyButton text="sudo -u cdt-guard /opt/cdt-guard/bin/cdt-guard admin reset-password --config /etc/cdt-guard/config.toml" /></div>
                </div>
                <p className="muted small-note">安装脚本会创建以服务用户运行密码重置的包装命令，避免 root 写入数据文件导致权限问题。初始化令牌遗失时使用 <code>cdt-guard-setup-token --rotate</code> 重新生成（仅未初始化时有效）。</p>
              </section>
            </>
          )}
        </div>
      </div>

      <AccountWizard open={accountWizardOpen} onClose={() => setAccountWizardOpen(false)} onCreated={() => void refreshOverview(true)} />
      <PoolSettingsModal open={Boolean(poolEdit)} pool={poolEdit} onClose={() => setPoolEdit(null)} onSaved={() => void refreshOverview(true)} />
      <AddInstanceModal open={Boolean(addInstancePool)} pool={addInstancePool} existingCloudIDs={(overview?.instances || []).filter((i) => i.pool_id === addInstancePool?.id).map((i) => i.instance_id)} onClose={() => setAddInstancePool(null)} onAdded={() => void refreshOverview(true)} />
      <GuardResetModal open={Boolean(guardResetPool)} pool={guardResetPool} onClose={() => setGuardResetPool(null)} onDone={() => void refreshOverview(true)} />
      <CreatePoolModal
        open={Boolean(addingPoolAccount)}
        account={addingPoolAccount}
        existingScopes={(overview?.pools || []).filter((p) => p.account_id === addingPoolAccount?.id).map((p) => p.scope)}
        onClose={() => setAddingPoolAccount(null)}
        onCreated={() => void refreshOverview(true)}
      />

      <ConfirmDialog
        open={Boolean(deletingPool)}
        title={`删除流量池 ${deletingPool?.name || ''}？`}
        description="该流量池下的所有实例会一并从面板移除，停止流量监控、熔断关机、计划与保活；不会删除或停止阿里云上的真实资源。"
        confirmLabel="确认删除流量池"
        tone="danger"
        busy={deletePoolBusy}
        onConfirm={() => void deletePool()}
        onCancel={() => { if (!deletePoolBusy) setDeletingPool(null) }}
      >
        {deletingPool && (
          <div className="confirm-summary">
            <div><span>所属账号</span><span>{deletingPool.account_name}</span></div>
            <div><span>实例数量</span><span>{deletingPool.instance_count} 个</span></div>
            <div><span>当前用量</span><span>{formatGB(deletingPool.used_gb)} / {formatGB(deletingPool.quota_gb, 0)}</span></div>
          </div>
        )}
      </ConfirmDialog>

      <Modal open={Boolean(renaming)} onClose={() => { if (saving !== 'rename') setRenaming(null) }} title="重命名云账号" size="sm"
        footer={<><button type="button" className="btn btn--ghost" onClick={() => setRenaming(null)} disabled={saving === 'rename'}>取消</button><button type="button" className="btn btn--primary" onClick={() => void renameAccount()} disabled={saving === 'rename'}>{saving === 'rename' ? <Spinner size={15} /> : null}保存</button></>}>
        <Field label="账号显示名称" hint="仅影响面板显示，不会修改阿里云账号本身"><input className="input" value={renameValue} onChange={(e) => setRenameValue(e.target.value)} autoFocus /></Field>
      </Modal>

      <ConfirmDialog
        open={Boolean(deletingAccount)}
        title={`删除云账号 ${deletingAccount?.name || ''}？`}
        description="将同时从面板移除该账号下的流量池与所有实例，停止流量监控、自动停机、计划与保活；不会删除或停止阿里云上的真实资源。"
        confirmLabel="确认删除账号"
        tone="danger"
        busy={confirmBusy}
        onConfirm={() => void deleteAccount()}
        onCancel={() => { if (!confirmBusy) setDeletingAccount(null) }}
      >
        <Callout tone="warn"><AlertTriangle size={15} /> 删除后历史事件仍会保留，但该账号不再受自动止损保护。</Callout>
      </ConfirmDialog>
    </div>
  )
}

function NotificationCard({ icon, title, description, enabled, onEnabled, onTest, testing, children }: {
  icon: React.ReactNode
  title: string
  description: string
  enabled: boolean
  onEnabled: (value: boolean) => void
  onTest: () => void
  testing: boolean
  children: React.ReactNode
}) {
  return (
    <section className="panel settings-section notification-card">
      <header className="notification-card__head">
        <div className="notification-card__title"><span className="notification-card__icon">{icon}</span><div><h3>{title}</h3><p>{description}</p></div></div>
        <div className="notification-card__controls">
          <button type="button" className="btn btn--ghost btn--sm" onClick={onTest} disabled={testing}>{testing ? <Spinner size={14} /> : <Bell size={14} />}发送测试</button>
          <Toggle checked={enabled} onChange={onEnabled} label={`启用${title}`} />
        </div>
      </header>
      <div className={enabled ? '' : 'notification-card__body--muted'}>{children}</div>
    </section>
  )
}
