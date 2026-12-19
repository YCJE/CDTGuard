import { Suspense, lazy, useEffect, useState } from 'react'
import { Activity, Coins, Gauge, Globe2, LogOut, Moon, RefreshCw, Settings2, Sun } from 'lucide-react'
import { apiPost, errorMessage } from './api'
import { BrandMark, Spinner, ToastStack } from './components/ui'
import { LoginPage, SetupWizard } from './pages/AuthPages'
import { PublicPage } from './pages/PublicPage'
import { AppProvider, useApp } from './state'
import { timeAgo } from './utils'

const OverviewPage = lazy(() => import('./pages/OverviewPage').then((m) => ({ default: m.OverviewPage })))
const InstancePage = lazy(() => import('./pages/InstancePage').then((m) => ({ default: m.InstancePage })))
const BillingPage = lazy(() => import('./pages/BillingPage').then((m) => ({ default: m.BillingPage })))
const EventsPage = lazy(() => import('./pages/EventsPage').then((m) => ({ default: m.EventsPage })))
const SettingsPage = lazy(() => import('./pages/SettingsPage').then((m) => ({ default: m.SettingsPage })))

export default function App() {
  return (
    <AppProvider>
      <Root />
      <ToastHost />
    </AppProvider>
  )
}

function Root() {
  const app = useApp()
  const { bootstrap, bootstrapLoading, bootstrap: info, authenticated, path, navigate, refreshBootstrap } = app

  useEffect(() => {
    if (!bootstrap || !bootstrap.initialized) return
    if (!bootstrap.public_enabled && path === '/' && authenticated) navigate('/overview', { replace: true })
    if (!bootstrap.public_enabled && path === '/' && !authenticated) navigate('/login', { replace: true })
  }, [bootstrap, path, authenticated, navigate])

  if (bootstrapLoading) {
    return (
      <div className="boot-screen">
        <BrandMark size={46} />
        <Spinner size={20} label="正在连接控制面…" />
      </div>
    )
  }
  if (!info) {
    return (
      <div className="boot-screen">
        <BrandMark size={46} />
        <h2>无法连接面板服务</h2>
        <p>请确认 cdt-guard 服务正在运行，并检查反向代理配置。</p>
        <button type="button" className="btn btn--primary" onClick={() => void refreshBootstrap()}>重试连接</button>
      </div>
    )
  }
  if (!info.initialized) return <SetupWizard />

  if (path === '/' || path === '') {
    if (info.public_enabled) return <PublicPage />
    if (authenticated) return <AdminLayout />
    return <LoginPage />
  }
  if (path === '/login') {
    return authenticated ? <AdminLayout /> : <LoginPage />
  }
  if (!authenticated) {
    return <LoginPage />
  }
  return <AdminLayout />
}

const NAV_ITEMS = [
  { href: '/overview', label: '概览', icon: Gauge, match: (p: string) => p === '/overview' || p.startsWith('/instances/') },
  { href: '/billing', label: '费用账单', icon: Coins, match: (p: string) => p.startsWith('/billing') },
  { href: '/events', label: '事件日志', icon: Activity, match: (p: string) => p.startsWith('/events') },
  { href: '/settings', label: '设置', icon: Settings2, match: (p: string) => p.startsWith('/settings') },
] as const

function pageMeta(path: string): { title: string; subtitle: string } {
  if (path.startsWith('/billing')) return { title: '费用与账单', subtitle: '余额、实例账单与 CDT 产品账单汇总' }
  if (path.startsWith('/events')) return { title: '事件与审计', subtitle: '自动化事件、告警与管理员操作记录' }
  if (path.startsWith('/settings')) return { title: '设置', subtitle: '常规、公开页面、通知、账号与安全' }
  if (path.startsWith('/instances/')) return { title: '实例详情', subtitle: '实例状态、共享流量池与自动化配置' }
  return { title: '运行概览', subtitle: '流量守卫、实例状态与最近事件' }
}

function AdminLayout() {
  const { path, navigate, overview, overviewLoading, refreshOverview, onLoggedOut, toast, settings, theme, toggleTheme } = useApp()
  const [loggingOut, setLoggingOut] = useState(false)
  const meta = pageMeta(path)
  const mode = overview?.panel_mode || settings?.panel_mode || 'single'

  let page = <OverviewPage />
  if (path.startsWith('/instances/')) page = <InstancePage />
  else if (path.startsWith('/billing')) page = <BillingPage />
  else if (path.startsWith('/events')) page = <EventsPage />
  else if (path.startsWith('/settings')) page = <SettingsPage />
  else if (path !== '/overview' && path !== '/') page = <OverviewPage />

  const logout = async () => {
    setLoggingOut(true)
    try {
      await apiPost('/api/v1/auth/logout')
      onLoggedOut()
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setLoggingOut(false)
    }
  }

  return (
    <div className="app-shell">
      <aside className="sidebar">
        <button type="button" className="sidebar__brand" onClick={() => navigate('/overview')}>
          <BrandMark size={34} />
          <span><b>CDT GUARD</b><small>FLOW CONTROL PLANE</small></span>
        </button>
        <nav className="sidebar__nav" aria-label="主导航">
          <span className="sidebar__label">控制台</span>
          {NAV_ITEMS.map(({ href, label, icon: Icon, match }) => (
            <button type="button" key={href} className={`nav-item${match(path) ? ' is-active' : ''}`} onClick={() => navigate(href)}>
              <Icon size={18} /><span>{label}</span>
            </button>
          ))}
        </nav>
        <div className="sidebar__foot">
          {settings?.public_enabled && (
            <button type="button" className="nav-item nav-item--subtle" onClick={() => navigate('/')}>
              <Globe2 size={17} /><span>公开状态页</span>
            </button>
          )}
          <div className="sidebar__meta">
            <span className={`mode-chip mode-chip--${mode}`}>{mode === 'single' ? '单机模式' : '多机模式'}</span>
            <button type="button" className="icon-btn icon-btn--sm" onClick={toggleTheme} aria-label="切换主题">{theme === 'dark' ? <Sun size={16} /> : <Moon size={16} />}</button>
          </div>
          <button type="button" className="nav-item nav-item--subtle" onClick={() => void logout()} disabled={loggingOut}>
            {loggingOut ? <Spinner size={15} /> : <LogOut size={17} />}<span>退出登录</span>
          </button>
        </div>
      </aside>

      <div className="app-main">
        <header className="topbar">
          <div className="topbar__title">
            <span className="eyebrow">{mode === 'single' ? 'SINGLE INSTANCE GUARD' : 'FLEET GUARD'}</span>
            <h1>{meta.title}</h1>
          </div>
          <div className="topbar__right">
            <span className="topbar__updated"><i className={`live-dot${overview && overview.summary.pools > 0 && overview.summary.stale === 0 ? '' : ' live-dot--warn'}`} />{overview && overview.summary.pools > 0 ? `数据更新于 ${timeAgo(overview.generated_at)}` : '尚未同步数据'}</span>
            <button type="button" className="btn btn--soft btn--sm" onClick={() => void refreshOverview(true)} disabled={overviewLoading}>
              {overviewLoading ? <Spinner size={14} /> : <RefreshCw size={14} />}刷新
            </button>
            <button type="button" className="icon-btn topbar__theme" onClick={toggleTheme} aria-label="切换主题">{theme === 'dark' ? <Sun size={17} /> : <Moon size={17} />}</button>
          </div>
        </header>

        <main className="page-container">
          <Suspense fallback={<div className="panel"><div className="chart-empty" style={{ height: 220 }}><Spinner size={22} label="加载页面…" /></div></div>}>
            {page}
          </Suspense>
        </main>
      </div>

      <nav className="mobile-nav" aria-label="移动导航">
        {NAV_ITEMS.map(({ href, label, icon: Icon, match }) => (
          <button type="button" key={href} className={match(path) ? 'is-active' : ''} onClick={() => navigate(href)}><Icon size={19} /><span>{label}</span></button>
        ))}
      </nav>
    </div>
  )
}

export function ToastHost() {
  const { toasts, dismissToast } = useApp()
  return <ToastStack toasts={toasts} onDismiss={dismissToast} />
}
