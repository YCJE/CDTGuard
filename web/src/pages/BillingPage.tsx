import { useCallback, useEffect, useState } from 'react'
import { AlertTriangle, Coins, RefreshCw, Server, Wallet } from 'lucide-react'
import { apiGet, apiPost, errorMessage, waitJob } from '../api'
import { Callout, EmptyState, Spinner, StatusPill } from '../components/ui'
import { useApp } from '../state'
import type { BillingView, Job } from '../types'
import { formatFullDateTime, formatMoney, siteLabel, timeAgo } from '../utils'

export function BillingPage() {
  const { settings, navigate, toast } = useApp()
  const [billing, setBilling] = useState<BillingView | null>(null)
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState('')

  const load = useCallback(async () => {
    try {
      setBilling(await apiGet<BillingView>('/api/v1/billing'))
      setError('')
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => { void load() }, [load])

  const refresh = async () => {
    setRefreshing(true)
    try {
      const res = await apiPost<{ jobs: Job[] }>('/api/v1/billing/refresh', {})
      const failures: string[] = []
      if (!res.jobs || res.jobs.length === 0) {
        toast('10 分钟内已刷新过，或账单刷新任务仍在进行中', 'info')
      } else {
        for (const job of res.jobs) {
          // A billing job performs three sequential Aliyun BSS calls, each with
          // retries, so the default 150s wait can expire while the job is healthy.
          const done = await waitJob(job.id, undefined, 600000)
          if (done.status === 'failed') failures.push(done.error || '账单刷新失败')
        }
      }
      // Reload even after failures so the per-card error details saved by the
      // backend are shown instead of leaving stale cached figures on screen.
      await load()
      if (failures.length > 0) throw new Error(failures.join('；'))
      if (res.jobs && res.jobs.length > 0) toast('账单刷新任务已完成', 'success')
    } catch (err) {
      toast(errorMessage(err), 'error')
    } finally {
      setRefreshing(false)
    }
  }

  if (loading && !billing) {
    return <div className="page-stack"><div className="panel"><div className="chart-empty" style={{ height: 220 }}><Spinner size={22} label="加载账单数据…" /></div></div></div>
  }

  return (
    <div className="page-stack">
      <div className="page-intro">
        <div>
          <span className="eyebrow">BILLING & COST</span>
          <h2>费用与账单</h2>
          <p>读取阿里云 BSS 实际账单（账户余额、受管实例当月账单、CDT 产品账单汇总），缓存 6 小时；实例账单仅汇总面板中纳管的实例，当月金额仅供参考，最终以阿里云费用中心为准。</p>
        </div>
        <div className="page-intro__actions">
          <button type="button" className="btn btn--primary" onClick={() => void refresh()} disabled={refreshing}>{refreshing ? <Spinner size={15} /> : <RefreshCw size={15} />}{refreshing ? '正在刷新账单…' : '刷新账单'}</button>
        </div>
      </div>

      {settings && !settings.billing_enabled && (
        <Callout tone="info" title="账单自动刷新已关闭">
          仍可手动刷新账单；如需每 6 小时自动同步，请到设置 → 常规中开启“启用费用与账单”。
          <div className="callout__actions"><button type="button" className="btn btn--soft btn--sm" onClick={() => navigate('/settings')}>前往设置</button></div>
        </Callout>
      )}
      {error && <Callout tone="danger">{error}</Callout>}

      {!billing || billing.accounts.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<Coins size={26} />} title="暂无可展示的账单" description="添加云账号后，后台会按 6 小时间隔拉取余额与当月账单，你也可以点击右上角手动刷新。"
            action={<button type="button" className="btn btn--soft" onClick={() => navigate('/overview')}>返回概览</button>} />
        </div>
      ) : (
        <>
          <div className="billing-overview">
            {billing.accounts.map((account) => (
              <section key={account.account_id} className="panel billing-account">
                <header className="billing-account__head">
                  <div>
                    <div className="billing-account__title"><h3>{account.account_name}</h3><span className="chip">{siteLabel(account.site_type)}</span><span className="chip">{account.currency || '—'}</span><span className="chip">账期 {account.billing_cycle}</span></div>
                    <p>最近刷新：{timeAgo(maxDate(account.balance_fetched_at, account.cdt_bill_fetched_at, account.instance_bill_fetched_at))}</p>
                  </div>
                  <StatusPill tone={hasBillingError(account) ? 'warn' : 'ok'}>{hasBillingError(account) ? '部分数据未获取' : '账单已缓存'}</StatusPill>
                </header>

                <div className="billing-kpis">
                  <div className="billing-kpi">
                    <span><Wallet size={16} />账户可用余额</span>
                    <strong>{formatMoney(account.balance, account.currency)}</strong>
                    <small>{account.balance_error ? <><AlertTriangle size={13} />{account.balance_error}</> : `同步于 ${formatFullDateTime(account.balance_fetched_at)}`}</small>
                  </div>
                  <div className="billing-kpi">
                    <span><Coins size={16} />CDT 当月账单</span>
                    <strong>{formatMoney(account.cdt_bill, account.currency)}</strong>
                    <small>{account.cdt_bill_error ? <><AlertTriangle size={13} />{account.cdt_bill_error}</> : `同步于 ${formatFullDateTime(account.cdt_bill_fetched_at)}`}</small>
                  </div>
                  <div className="billing-kpi">
                    <span><Server size={16} />受管实例当月账单</span>
                    <strong>{formatMoney(account.total_instance_cost, account.currency)}</strong>
                    <small>{account.instance_bill_error ? <><AlertTriangle size={13} />{account.instance_bill_error}</> : `同步于 ${formatFullDateTime(account.instance_bill_fetched_at)}`}</small>
                  </div>
                </div>

                {account.instance_bills.length > 0 && (
                  <div className="table-wrap">
                    <table className="data-table data-table--billing">
                      <thead><tr><th>实例</th><th>实例 ID</th><th>地域</th><th className="num">当月账单</th></tr></thead>
                      <tbody>
                        {account.instance_bills.map((item) => (
                          <tr key={item.instance_id}>
                            <td><strong>{item.name}</strong></td>
                            <td><code>{item.cloud_instance_id}</code></td>
                            <td>{item.region_id}</td>
                            <td className="num">{item.amount === undefined ? <span className="muted">未出账 / 无数据</span> : formatMoney(item.amount, account.currency)}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
                {account.instance_bill_error && !account.instance_bills.length && <Callout tone="warn">{account.instance_bill_error}</Callout>}
                <p className="billing-account__hint">需要 RAM 只读权限：bss:QueryAccountBalance、bss:DescribeInstanceBill、bss:QueryAccountBill。若提示权限不足，请在 RAM 策略中补充后重新刷新。</p>
              </section>
            ))}
          </div>
          <p className="public-footnote">不同币种分开统计；CDT 流量费按阿里云实际出账汇总显示，面板不在本地推算阶梯价。</p>
        </>
      )}
    </div>
  )
}

function maxDate(...values: Array<string | undefined>): string | undefined {
  let best: string | undefined
  for (const value of values) {
    if (!value) continue
    if (!best || new Date(value).getTime() > new Date(best).getTime()) best = value
  }
  return best
}

function hasBillingError(account: { balance_error?: string; cdt_bill_error?: string; instance_bill_error?: string }): boolean {
  return Boolean(account.balance_error || account.cdt_bill_error || account.instance_bill_error)
}
