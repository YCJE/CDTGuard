import { useState, type FormEvent } from 'react'
import { ArrowRight, Eye, EyeOff, KeyRound, LockKeyhole, Server, ShieldCheck, Terminal } from 'lucide-react'
import { apiPost, errorMessage } from '../api'
import { BrandMark, Callout, Field, Spinner } from '../components/ui'
import { useApp } from '../state'

export function SetupWizard() {
  const { onAuthenticated, bootstrap } = useApp()
  const [token, setToken] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [show, setShow] = useState(false)
  const [mode, setMode] = useState<'single' | 'multi'>(bootstrap?.panel_mode === 'multi' ? 'multi' : 'single')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    setError('')
    if (password.length < 10) return setError('管理员密码至少需要 10 个字符')
    if (password.length > 256) return setError('管理员密码不能超过 256 个字符')
    if (password !== confirm) return setError('两次输入的密码不一致')
    if (!token.trim()) return setError('请输入安装时生成的一次性初始化令牌')
    setBusy(true)
    try {
      await apiPost('/api/v1/setup', { token: token.trim(), password, mode })
      await onAuthenticated()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <div className="auth-page__glow" aria-hidden="true" />
      <div className="auth-card auth-card--wide">
        <aside className="auth-aside">
          <div className="brand-lockup">
            <BrandMark size={40} />
            <div><b>CDT GUARD</b><span>FLOW CONTROL PLANE</span></div>
          </div>
          <h1>初始化你的<br />流量守卫控制台</h1>
          <p className="auth-aside__lead">面向阿里云 CDT 与 ECS 的轻量控制面。所有凭据加密存储在本机数据目录，不经过任何第三方服务。</p>
          <ul className="auth-feature-list">
            <li><ShieldCheck size={17} /><span>账号共享流量池 · 阈值熔断 · 次月恢复</span></li>
            <li><Server size={17} /><span>单机详情 / 多机批量 / 定时与保活</span></li>
            <li><KeyRound size={17} /><span>访客只读投影，敏感信息与操作仅管理员可见</span></li>
          </ul>
        </aside>
        <form className="auth-form" onSubmit={submit}>
          <div className="auth-form__head">
            <span className="eyebrow">FIRST RUN SETUP</span>
            <h2>创建管理员</h2>
            <p>使用安装脚本生成的一次性令牌完成初始化。</p>
          </div>
          <Callout tone="info">
            令牌位于数据目录的 <code>setup.token</code> 文件；也可登录 VPS 执行{' '}
            <code>sudo cdt-guard-setup-token --rotate</code> 重新生成。
          </Callout>
          <Field label="一次性初始化令牌">
            <input className="input" value={token} onChange={(e) => setToken(e.target.value)} placeholder="粘贴 setup.token 内容" autoComplete="off" spellCheck={false} />
          </Field>
          <div className="form-grid form-grid--2">
            <Field label="管理员密码" hint="10～256 个字符">
              <div className="input-affix">
                <input className="input" type={show ? 'text' : 'password'} value={password} maxLength={256} onChange={(e) => setPassword(e.target.value)} placeholder="设置强密码" autoComplete="new-password" />
                <button type="button" className="input-affix__btn" onClick={() => setShow((v) => !v)} aria-label={show ? '隐藏密码' : '显示密码'}>{show ? <EyeOff size={16} /> : <Eye size={16} />}</button>
              </div>
            </Field>
            <Field label="确认密码">
              <input className="input" type={show ? 'text' : 'password'} value={confirm} maxLength={256} onChange={(e) => setConfirm(e.target.value)} placeholder="再次输入密码" autoComplete="new-password" />
            </Field>
          </div>
          <div className="field">
            <span className="field__label">管理模式</span>
            <div className="mode-picker">
              <button type="button" className={`mode-card${mode === 'single' ? ' is-active' : ''}`} onClick={() => setMode('single')}>
                <span className="mode-card__icon"><Server size={19} /></span>
                <strong>单机模式</strong>
                <small>1 个账号 · 1 个流量池 · 1 个主实例，首页直接展示实例详情</small>
              </button>
              <button type="button" className={`mode-card${mode === 'multi' ? ' is-active' : ''}`} onClick={() => setMode('multi')}>
                <span className="mode-card__icon"><Terminal size={19} /></span>
                <strong>多机模式</strong>
                <small>多个账号与实例，按流量池分组，支持批量刷新、启停与设置</small>
              </button>
            </div>
            <span className="field__hint">模式可稍后在设置中切换；单机模式要求恰好 1 个流量池和 1 个实例。</span>
          </div>
          {error && <Callout tone="danger">{error}</Callout>}
          <button type="submit" className="btn btn--primary btn--lg btn--block" disabled={busy}>
            {busy ? <Spinner size={16} /> : <LockKeyhole size={17} />}
            完成初始化并进入控制台
            <ArrowRight size={16} />
          </button>
          <p className="auth-form__foot">忘记密码时无需重置数据：登录 VPS 执行 <code>sudo cdt-guard-passwd</code> 即可。</p>
        </form>
      </div>
    </div>
  )
}

export function LoginPage() {
  const { onAuthenticated, bootstrap, navigate } = useApp()
  const [password, setPassword] = useState('')
  const [show, setShow] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (!password) return setError('请输入管理员密码')
    setError('')
    setBusy(true)
    try {
      await apiPost('/api/v1/auth/login', { password })
      await onAuthenticated()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-page">
      <div className="auth-page__glow" aria-hidden="true" />
      <form className="auth-card auth-card--login" onSubmit={submit}>
        <div className="brand-lockup">
          <BrandMark size={38} />
          <div><b>CDT GUARD</b><span>FLOW CONTROL PLANE</span></div>
        </div>
        <div className="auth-form__head">
          <span className="eyebrow">ADMIN ACCESS</span>
          <h2>管理员登录</h2>
          <p>{bootstrap?.public_enabled ? '登录后可查看 IP、操作实例并修改全部配置。' : '当前站点未开启公开访问，请登录后查看控制台。'}</p>
        </div>
        <Field label="管理员密码">
          <div className="input-affix">
            <input className="input input--lg" type={show ? 'text' : 'password'} value={password} onChange={(e) => setPassword(e.target.value)} placeholder="输入密码" autoFocus autoComplete="current-password" />
            <button type="button" className="input-affix__btn" onClick={() => setShow((v) => !v)} aria-label={show ? '隐藏密码' : '显示密码'}>{show ? <EyeOff size={17} /> : <Eye size={17} />}</button>
          </div>
        </Field>
        {error && <Callout tone="danger">{error}</Callout>}
        <button type="submit" className="btn btn--primary btn--lg btn--block" disabled={busy}>
          {busy ? <Spinner size={16} /> : <LockKeyhole size={17} />}
          进入控制台
          <ArrowRight size={16} />
        </button>
        <div className="auth-hint">
          <Terminal size={15} />
          <span>忘记密码？登录 VPS 执行 <code>sudo cdt-guard-passwd</code> 重新设置，所有旧会话会自动失效。</span>
        </div>
        {bootstrap?.public_enabled && (
          <button type="button" className="btn btn--ghost btn--block" onClick={() => navigate('/')}>返回公开状态页</button>
        )}
      </form>
    </div>
  )
}
