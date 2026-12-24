import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Activity, FileClock, RefreshCw, Search, ShieldCheck } from 'lucide-react'
import { apiGet, errorMessage } from '../api'
import { EmptyState, Spinner, StatusPill } from '../components/ui'
import type { AuditLogItem, EventItem } from '../types'
import { formatFullDateTime, timeAgo } from '../utils'

export function EventsPage() {
  const [tab, setTab] = useState<'events' | 'audit'>('events')
  const [events, setEvents] = useState<EventItem[] | null>(null)
  const [logs, setLogs] = useState<AuditLogItem[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const [severity, setSeverity] = useState<'all' | 'info' | 'warning' | 'critical'>('all')
  const loadSeq = useRef(0)

  const load = useCallback(async () => {
    const seq = ++loadSeq.current
    setLoading(true)
    setError('')
    try {
      if (tab === 'events') {
        const res = await apiGet<{ events: EventItem[] }>('/api/v1/events?limit=200', { fresh: true })
        if (loadSeq.current === seq) setEvents(res.events || [])
      } else {
        const res = await apiGet<{ logs: AuditLogItem[] }>('/api/v1/audit-logs?limit=200', { fresh: true })
        if (loadSeq.current === seq) setLogs(res.logs || [])
      }
    } catch (err) {
      if (loadSeq.current === seq) setError(errorMessage(err))
    } finally {
      if (loadSeq.current === seq) setLoading(false)
    }
  }, [tab])

  useEffect(() => { void load() }, [load])

  const filteredEvents = useMemo(() => {
    const list = events || []
    const keyword = query.trim().toLowerCase()
    return list.filter((ev) => {
      if (severity !== 'all' && ev.severity !== severity) return false
      if (keyword && !`${ev.title} ${ev.message} ${ev.type} ${Object.values(ev.fields || {}).join(' ')}`.toLowerCase().includes(keyword)) return false
      return true
    })
  }, [events, query, severity])

  const filteredLogs = useMemo(() => {
    const list = logs || []
    const keyword = query.trim().toLowerCase()
    if (!keyword) return list
    return list.filter((log) => `${log.actor} ${log.action} ${log.summary} ${log.ip || ''}`.toLowerCase().includes(keyword))
  }, [logs, query])

  return (
    <div className="page-stack">
      <div className="page-intro">
        <div>
          <span className="eyebrow">EVENTS & AUDIT</span>
          <h2>事件与审计日志</h2>
          <p>系统事件记录预警、熔断、自动开关机、账单与数据过期；审计日志记录管理员与 CLI 的关键操作。</p>
        </div>
        <div className="page-intro__actions">
          <div className="segmented segmented--small">
            <button type="button" className={tab === 'events' ? 'is-active' : ''} onClick={() => { setTab('events'); setQuery('') }}><Activity size={14} />系统事件</button>
            <button type="button" className={tab === 'audit' ? 'is-active' : ''} onClick={() => { setTab('audit'); setQuery('') }}><FileClock size={14} />审计日志</button>
          </div>
          <button type="button" className="btn btn--soft btn--sm" onClick={() => void load()} disabled={loading}>{loading ? <Spinner size={14} /> : <RefreshCw size={14} />}刷新</button>
        </div>
      </div>

      <div className="toolbar">
        <div className="search-box"><Search size={16} /><input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={tab === 'events' ? '搜索事件标题、内容或字段…' : '搜索操作人、动作、摘要或 IP…'} /></div>
        {tab === 'events' && (
          <div className="segmented segmented--small">
            {([['all', '全部'], ['info', '信息'], ['warning', '警告'], ['critical', '严重']] as const).map(([key, label]) => (
              <button type="button" key={key} className={severity === key ? 'is-active' : ''} onClick={() => setSeverity(key)}>{label}</button>
            ))}
          </div>
        )}
      </div>

      {error && <div className="callout callout--danger"><div className="callout__body">{error}</div></div>}

      {tab === 'events' ? (
        <section className="panel">
          {events === null ? (
            error ? (
              <EmptyState icon={<Activity size={24} />} title="事件加载失败" description={error}
                action={<button type="button" className="btn btn--soft" onClick={() => void load()}>重试</button>} />
            ) : (
              <div className="chart-empty" style={{ height: 200 }}><Spinner size={22} label="加载事件…" /></div>
            )
          ) : filteredEvents.length === 0 ? (
            <EmptyState icon={<Activity size={24} />} title="暂无匹配的事件" description="达到预警线、触发熔断、执行自动任务或账单刷新异常时会记录在这里。" />
          ) : (
            <ul className="event-feed">
              {filteredEvents.map((ev) => (
                <li key={ev.id} className={`feed-item feed-item--${ev.severity}`}>
                  <div className="feed-item__rail"><span className="feed-item__dot" /></div>
                  <div className="feed-item__body">
                    <div className="feed-item__head">
                      <div><StatusPill tone={ev.severity === 'critical' ? 'danger' : ev.severity === 'warning' ? 'warn' : 'info'}>{ev.severity === 'critical' ? '严重' : ev.severity === 'warning' ? '警告' : '信息'}</StatusPill><strong>{ev.title}</strong><code className="event-type">{ev.type}</code></div>
                      <time title={formatFullDateTime(ev.created_at)}>{timeAgo(ev.created_at)} · {formatFullDateTime(ev.created_at)}</time>
                    </div>
                    <p>{ev.message}</p>
                    {ev.fields && Object.keys(ev.fields).length > 0 && (
                      <div className="event-fields">
                        {Object.entries(ev.fields).map(([k, v]) => <div key={k}><span>{k}</span><strong>{v}</strong></div>)}
                      </div>
                    )}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </section>
      ) : (
        <section className="panel">
          {logs === null ? (
            error ? (
              <EmptyState icon={<ShieldCheck size={24} />} title="审计日志加载失败" description={error}
                action={<button type="button" className="btn btn--soft" onClick={() => void load()}>重试</button>} />
            ) : (
              <div className="chart-empty" style={{ height: 200 }}><Spinner size={22} label="加载审计日志…" /></div>
            )
          ) : filteredLogs.length === 0 ? (
            <EmptyState icon={<ShieldCheck size={24} />} title="暂无审计日志" description="管理员登录、修改设置、实例操作与本机密码重置会记录在这里。" />
          ) : (
            <div className="table-wrap">
              <table className="data-table audit-table">
                <thead><tr><th>时间</th><th>操作人</th><th>动作</th><th>摘要</th><th>来源 IP</th></tr></thead>
                <tbody>
                  {filteredLogs.map((log) => (
                    <tr key={log.id}>
                      <td className="nowrap">{formatFullDateTime(log.created_at)}</td>
                      <td><span className="chip">{log.actor === 'cli' ? '本机 CLI' : log.actor === 'admin' ? '管理员' : log.actor}</span></td>
                      <td><code>{log.action}</code></td>
                      <td>{log.summary}</td>
                      <td><code>{log.ip || '—'}</code></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}
    </div>
  )
}
