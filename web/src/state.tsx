import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { APIError, apiGet, clearApiCache } from './api'
import type { BootstrapInfo, Overview, Settings } from './types'

export type ToastTone = 'info' | 'success' | 'error'
export type ToastItem = { id: number; message: string; tone: ToastTone }

interface AppContextValue {
  path: string
  navigate: (to: string, opts?: { replace?: boolean }) => void
  theme: 'dark' | 'light'
  toggleTheme: () => void
  bootstrap: BootstrapInfo | null
  bootstrapLoading: boolean
  refreshBootstrap: (keepLoading?: boolean) => Promise<BootstrapInfo | null>
  authenticated: boolean
  onAuthenticated: () => Promise<void>
  onLoggedOut: () => void
  overview: Overview | null
  overviewLoading: boolean
  refreshOverview: (fresh?: boolean) => Promise<Overview | null>
  settings: Settings | null
  refreshSettings: () => Promise<Settings | null>
  setSettings: (settings: Settings) => void
  toasts: ToastItem[]
  toast: (message: string, tone?: ToastTone) => void
  dismissToast: (id: number) => void
}

const AppContext = createContext<AppContextValue | null>(null)

export function useApp(): AppContextValue {
  const value = useContext(AppContext)
  if (!value) throw new Error('useApp must be used within AppProvider')
  return value
}

function initialTheme(): 'dark' | 'light' {
  const saved = localStorage.getItem('cdt-guard-theme')
  if (saved === 'light' || saved === 'dark') return saved
  return 'dark'
}

export function AppProvider({ children }: { children: ReactNode }) {
  const [path, setPath] = useState(window.location.pathname || '/')
  const [theme, setTheme] = useState<'dark' | 'light'>(initialTheme)
  const [bootstrap, setBootstrap] = useState<BootstrapInfo | null>(null)
  const [bootstrapLoading, setBootstrapLoading] = useState(true)
  const [authenticated, setAuthenticated] = useState(false)
  const [overview, setOverview] = useState<Overview | null>(null)
  const [overviewLoading, setOverviewLoading] = useState(false)
  const [settings, setSettings] = useState<Settings | null>(null)
  const [toasts, setToasts] = useState<ToastItem[]>([])
  const toastID = useRef(1)
  const pathRef = useRef(path)
  pathRef.current = path
  const bootRef = useRef(bootstrap)
  bootRef.current = bootstrap
  const overviewRef = useRef(overview)
  overviewRef.current = overview
  const overviewSeqRef = useRef(0)
  const overviewLoadingCountRef = useRef(0)

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    localStorage.setItem('cdt-guard-theme', theme)
  }, [theme])

  const navigate = useCallback((to: string, opts: { replace?: boolean } = {}) => {
    const url = new URL(to, window.location.origin)
    const targetPath = url.pathname || '/'
    if (targetPath === pathRef.current && window.location.search === url.search) return
    if (opts.replace) window.history.replaceState({}, '', to)
    else window.history.pushState({}, '', to)
    pathRef.current = targetPath
    setPath(targetPath)
    window.scrollTo({ top: 0, behavior: 'instant' as ScrollBehavior })
  }, [])

  useEffect(() => {
    const onPop = () => {
      pathRef.current = window.location.pathname || '/'
      setPath(pathRef.current)
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [])

  const toast = useCallback((message: string, tone: ToastTone = 'info') => {
    const id = toastID.current++
    setToasts((items) => [...items.slice(-3), { id, message, tone }])
    window.setTimeout(() => setToasts((items) => items.filter((item) => item.id !== id)), tone === 'error' ? 6500 : 4200)
  }, [])
  const dismissToast = useCallback((id: number) => setToasts((items) => items.filter((item) => item.id !== id)), [])

  const refreshBootstrap = useCallback(async (keepLoading = false) => {
    try {
      const info = await apiGet<BootstrapInfo>('/api/v1/bootstrap', { fresh: true })
      setBootstrap(info)
      return info
    } catch {
      return null
    } finally {
      // The initial effect keeps the boot screen up until the session probe
      // finishes, avoiding a flash of the login page for signed-in admins.
      if (!keepLoading) setBootstrapLoading(false)
    }
  }, [])

  const loadSettings = useCallback(async () => {
    try {
      const value = await apiGet<Settings>('/api/v1/settings')
      setSettings(value)
      return value
    } catch {
      return null
    }
  }, [])

  const refreshOverview = useCallback(async (fresh = false) => {
    const seq = ++overviewSeqRef.current
    // Background conditional polls must not spin the manual refresh button.
    const trackLoading = fresh || !overviewRef.current
    if (trackLoading) {
      overviewLoadingCountRef.current += 1
      setOverviewLoading(true)
    }
    try {
      const data = await apiGet<Overview>('/api/v1/overview', { fresh })
      // Ignore out-of-order responses superseded by a newer refresh request.
      if (seq === overviewSeqRef.current) {
        overviewRef.current = data
        setOverview(data)
      }
      return data
    } catch (error) {
      if (!(error instanceof APIError && error.status === 401)) {
        // Error is surfaced by callers or polling silently.
      }
      return null
    } finally {
      if (trackLoading) {
        overviewLoadingCountRef.current = Math.max(0, overviewLoadingCountRef.current - 1)
        setOverviewLoading(overviewLoadingCountRef.current > 0)
      }
    }
  }, [])

  const onAuthenticated = useCallback(async () => {
    clearApiCache()
    setAuthenticated(true)
    await Promise.all([refreshOverview(true), loadSettings()])
    const info = await refreshBootstrap()
    if (info?.initialized !== false) navigate('/overview', { replace: true })
  }, [navigate, loadSettings, refreshBootstrap, refreshOverview])

  const onLoggedOut = useCallback(() => {
    clearApiCache()
    overviewSeqRef.current += 1
    overviewRef.current = null
    setAuthenticated(false)
    setOverview(null)
    setSettings(null)
    navigate('/login', { replace: true })
  }, [navigate])

  useEffect(() => {
    let cancelled = false
    void (async () => {
      const info = await refreshBootstrap(true)
      if (cancelled) return
      if (info?.initialized) {
        try {
          const session = await apiGet<{ authenticated: boolean }>('/api/v1/auth/session', { fresh: true })
          if (cancelled) return
          if (session.authenticated) {
            setAuthenticated(true)
            await Promise.all([refreshOverview(true), loadSettings()])
          } else {
            setAuthenticated(false)
          }
        } catch {
          if (!cancelled) setAuthenticated(false)
        }
      }
      if (!cancelled) setBootstrapLoading(false)
    })()
    return () => {
      cancelled = true
    }
  }, [loadSettings, refreshBootstrap, refreshOverview])

  useEffect(() => {
    const onUnauthorized = () => {
      clearApiCache()
      overviewSeqRef.current += 1
      overviewRef.current = null
      setAuthenticated(false)
      setOverview(null)
      setSettings(null)
      const current = pathRef.current
      if (current !== '/' && current !== '/login') navigate('/login', { replace: true })
    }
    window.addEventListener('cdt:unauthorized', onUnauthorized)
    return () => window.removeEventListener('cdt:unauthorized', onUnauthorized)
  }, [navigate])

  // Keep the admin snapshot fresh with conditional polling; pause when the tab is hidden.
  useEffect(() => {
    if (!authenticated) return
    let timer = 0
    const poll = () => {
      if (document.visibilityState === 'visible') void refreshOverview(false)
    }
    timer = window.setInterval(poll, 30000)
    const onVisible = () => {
      if (document.visibilityState === 'visible') poll()
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [authenticated, refreshOverview])

  const value = useMemo<AppContextValue>(() => ({
    path, navigate,
    theme, toggleTheme: () => setTheme((t) => (t === 'dark' ? 'light' : 'dark')),
    bootstrap, bootstrapLoading, refreshBootstrap,
    authenticated, onAuthenticated, onLoggedOut,
    overview, overviewLoading, refreshOverview,
    settings, refreshSettings: loadSettings, setSettings,
    toasts, toast, dismissToast,
  }), [path, navigate, theme, bootstrap, bootstrapLoading, refreshBootstrap, authenticated, onAuthenticated, onLoggedOut, overview, overviewLoading, refreshOverview, settings, loadSettings, toasts, toast, dismissToast])

  return <AppContext.Provider value={value}>{children}</AppContext.Provider>
}
