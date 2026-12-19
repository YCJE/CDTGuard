import { useEffect, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, CheckCircle2, Copy, Info, LoaderCircle, X, XCircle } from 'lucide-react'

export function BrandMark({ size = 34 }: { size?: number }) {
  return (
    <span className="brand-mark" style={{ width: size, height: size }} aria-hidden="true">
      <svg viewBox="0 0 64 64" width={size} height={size}>
        <defs>
          <linearGradient id="bm-grad" x1="0" y1="0" x2="1" y2="1">
            <stop offset="0" stopColor="#5eead4" />
            <stop offset="1" stopColor="#818cf8" />
          </linearGradient>
        </defs>
        <path d="M32 7 52 15v15c0 12.5-8.4 21-20 26C20.4 51 12 42.5 12 30V15L32 7Z" fill="none" stroke="url(#bm-grad)" strokeWidth="3.6" strokeLinejoin="round" />
        <path d="M20 34h7l4-10 5 18 4-8h5" fill="none" stroke="url(#bm-grad)" strokeWidth="3.6" strokeLinecap="round" strokeLinejoin="round" />
      </svg>
    </span>
  )
}

export function Spinner({ size = 16, label }: { size?: number; label?: string }) {
  return (
    <span className="spinner-wrap" role={label ? 'status' : undefined} aria-label={label}>
      <LoaderCircle size={size} className="spin" />
      {label && <span>{label}</span>}
    </span>
  )
}

export function StatusPill({ tone = 'muted', children, pulsing = false }: { tone?: 'ok' | 'warn' | 'danger' | 'muted' | 'info'; children: ReactNode; pulsing?: boolean }) {
  return <span className={`pill pill--${tone}${pulsing ? ' pill--pulse' : ''}`}><i className="pill__dot" />{children}</span>
}

export function Toggle({ checked, onChange, disabled, label }: { checked: boolean; onChange: (next: boolean) => void; disabled?: boolean; label?: string }) {
  return (
    <label className={`toggle${disabled ? ' toggle--disabled' : ''}`}>
      <input type="checkbox" checked={checked} disabled={disabled} onChange={(event) => onChange(event.target.checked)} aria-label={label} />
      <span className="toggle__track"><span className="toggle__thumb" /></span>
    </label>
  )
}

export function Field({ label, hint, error, children, className = '' }: { label?: string; hint?: string; error?: string; children: ReactNode; className?: string }) {
  return (
    <label className={`field ${className}`}>
      {label && <span className="field__label">{label}</span>}
      {children}
      {error ? <span className="field__error">{error}</span> : hint ? <span className="field__hint">{hint}</span> : null}
    </label>
  )
}

export function Callout({ tone = 'info', title, children }: { tone?: 'info' | 'warn' | 'danger' | 'ok'; title?: string; children: ReactNode }) {
  const Icon = tone === 'danger' || tone === 'warn' ? AlertTriangle : tone === 'ok' ? CheckCircle2 : Info
  return (
    <div className={`callout callout--${tone}`}>
      <Icon size={18} className="callout__icon" />
      <div className="callout__body">
        {title && <strong>{title}</strong>}
        <div>{children}</div>
      </div>
    </div>
  )
}

export function EmptyState({ icon, title, description, action }: { icon?: ReactNode; title: string; description?: string; action?: ReactNode }) {
  return (
    <div className="empty-state">
      {icon && <div className="empty-state__icon">{icon}</div>}
      <h3>{title}</h3>
      {description && <p>{description}</p>}
      {action && <div className="empty-state__action">{action}</div>}
    </div>
  )
}

export function Modal({ open, onClose, title, subtitle, children, footer, size = 'md' }: {
  open: boolean
  onClose: () => void
  title: string
  subtitle?: string
  children: ReactNode
  footer?: ReactNode
  size?: 'sm' | 'md' | 'lg' | 'xl'
}) {
  useEffect(() => {
    if (!open) return
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose()
    }
    document.addEventListener('keydown', onKey)
    const previous = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.removeEventListener('keydown', onKey)
      document.body.style.overflow = previous
    }
  }, [open, onClose])

  if (!open) return null
  return createPortal(
    <div className="modal-backdrop" onMouseDown={(event) => { if (event.target === event.currentTarget) onClose() }}>
      <section className={`modal modal--${size}`} role="dialog" aria-modal="true" aria-label={title}>
        <header className="modal__header">
          <div>
            <h2>{title}</h2>
            {subtitle && <p>{subtitle}</p>}
          </div>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="关闭"><X size={18} /></button>
        </header>
        <div className="modal__body">{children}</div>
        {footer && <footer className="modal__footer">{footer}</footer>}
      </section>
    </div>,
    document.body,
  )
}

export function ConfirmDialog({ open, title, description, confirmLabel = '确认', tone = 'primary', busy = false, onConfirm, onCancel, children }: {
  open: boolean
  title: string
  description?: string
  confirmLabel?: string
  tone?: 'primary' | 'danger'
  busy?: boolean
  onConfirm: () => void
  onCancel: () => void
  children?: ReactNode
}) {
  return (
    <Modal
      open={open}
      onClose={() => { if (!busy) onCancel() }}
      title={title}
      subtitle={description}
      size="sm"
      footer={(
        <>
          <button type="button" className="btn btn--ghost" onClick={onCancel} disabled={busy}>取消</button>
          <button type="button" className={`btn ${tone === 'danger' ? 'btn--danger' : 'btn--primary'}`} onClick={onConfirm} disabled={busy}>
            {busy ? <Spinner size={15} /> : null}{confirmLabel}
          </button>
        </>
      )}
    >
      {children}
    </Modal>
  )
}

export function ToastStack({ toasts, onDismiss }: { toasts: Array<{ id: number; message: string; tone: 'info' | 'success' | 'error' }>; onDismiss: (id: number) => void }) {
  return (
    <div className="toast-stack" aria-live="polite">
      {toasts.map((item) => {
        const Icon = item.tone === 'success' ? CheckCircle2 : item.tone === 'error' ? XCircle : Info
        return (
          <div key={item.id} className={`toast toast--${item.tone}`}>
            <Icon size={17} />
            <span>{item.message}</span>
            <button type="button" className="toast__close" onClick={() => onDismiss(item.id)} aria-label="关闭提示"><X size={14} /></button>
          </div>
        )
      })}
    </div>
  )
}

export function CopyButton({ text, label = '复制' }: { text: string; label?: string }) {
  return (
    <button
      type="button"
      className="btn btn--soft btn--sm"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(text)
        } catch {
          // clipboard may be unavailable in insecure contexts; fall back silently
          const area = document.createElement('textarea')
          area.value = text
          document.body.appendChild(area)
          area.select()
          document.execCommand('copy')
          document.body.removeChild(area)
        }
      }}
    >
      <Copy size={14} />{label}
    </button>
  )
}

export function ProgressBar({ value, tone = 'accent' }: { value: number; tone?: 'accent' | 'warn' | 'danger' | 'ok' }) {
  const width = Math.max(0, Math.min(100, value))
  return (
    <div className={`progress progress--${tone}`} role="progressbar" aria-valuenow={Math.round(value)} aria-valuemin={0} aria-valuemax={100}>
      <span style={{ width: `${width}%` }} />
    </div>
  )
}
