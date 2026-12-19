export type PanelMode = 'single' | 'multi'
export type Scope = 'china' | 'international'
export type SiteType = 'china' | 'international'

export interface BootstrapInfo {
  initialized: boolean
  public_enabled: boolean
  panel_mode: PanelMode
}

export interface GuardLatchView {
  id: number
  billing_month: string
  state: 'active' | 'resolved' | 'overridden'
  triggered_at: string
  trigger_used_gb: number
  resolved_at?: string
  resolved_by?: string
}

export type ProtectionStatus = 'normal' | 'warning' | 'latched' | 'overridden' | 'paused' | 'stale' | 'disabled'

export interface PoolView {
  id: number
  account_id: number
  account_name: string
  site_type: SiteType
  scope: Scope
  name: string
  quota_gb: number
  warning_gb: number
  stop_gb: number
  guard_mode: 'stop' | 'notify_only' | 'off'
  guard_paused: boolean
  auto_recover: boolean
  used_gb: number
  remaining_gb: number
  percentage: number
  billing_month: string
  fetched_at?: string
  sampled_at?: string
  is_stale: boolean
  last_error?: string
  last_error_at?: string
  protection_status: ProtectionStatus
  active_latch?: GuardLatchView
  instance_count: number
  running_count: number
  by_region?: Record<string, number>
  created_at: string
  updated_at: string
}

export interface InstanceView {
  id: number
  pool_id: number
  pool_name: string
  account_id: number
  account_name: string
  site_type: SiteType
  scope: Scope
  region_id: string
  instance_id: string
  name: string
  public_alias: string
  public_id: string
  display_order: number
  stop_mode: 'KeepCharging' | 'StopCharging'
  guard_auto_stop: boolean
  keepalive_enabled: boolean
  schedule_enabled: boolean
  schedule_mode: 'simple' | 'advanced'
  start_time: string
  stop_time: string
  start_cron: string
  stop_cron: string
  manual_hold: boolean
  manual_hold_at?: string
  guard_stopped_month?: string
  status: 'Running' | 'Stopped' | 'Starting' | 'Stopping' | 'Unknown'
  status_updated_at?: string
  has_public_ip: boolean
  has_public_ipv6: boolean
  instance_type?: string
  charge_type?: string
  internet_charge_type?: string
  network_type?: string
  cdt_eligible: boolean
  eligibility_reason?: string
  last_error?: string
  keepalive_failures: number
  keepalive_next_at?: string
  pool_used_gb: number
  pool_quota_gb: number
  pool_percentage: number
  pool_billing_month: string
  pool_fetched_at?: string
  pool_stale: boolean
  pool_protection_status: ProtectionStatus
  created_at: string
  updated_at: string
}

export interface OverviewSummary {
  pools: number
  instances: number
  running: number
  stopped: number
  warning: number
  latched: number
  paused: number
  stale: number
  used_gb: number
  quota_gb: number
  percentage: number
}

export interface Overview {
  generated_at: string
  panel_mode: PanelMode
  pools: PoolView[]
  instances: InstanceView[]
  summary: OverviewSummary
}

export interface PublicInstance {
  id: string
  name: string
  status: 'Running' | 'Stopped' | 'Starting' | 'Stopping' | 'Unknown'
}

export interface PublicPool {
  id: string
  used_gb: number
  quota_gb: number
  percentage: number
  updated_at?: string
  instances: PublicInstance[]
}

export interface PublicOverview {
  enabled: boolean
  updated_at?: string
  pools: PublicPool[]
}

export interface HistoryPoint {
  at: string
  used_gb: number
}

export interface HistoryResponse {
  range: string
  billing_month: string
  points: HistoryPoint[]
}

export interface PublicHistoryResponse {
  range: string
  points: HistoryPoint[]
}

export interface InstanceNetwork {
  instance_id: number
  name: string
  region_id: string
  cloud_instance_id: string
  public_ip?: string
  public_ipv6?: string
  updated_at?: string
}

export interface InstanceBillView {
  instance_id: number
  cloud_instance_id: string
  name: string
  region_id: string
  amount?: number
}

export interface AccountBillingView {
  account_id: number
  account_name: string
  site_type: SiteType
  currency?: string
  balance?: number
  balance_fetched_at?: string
  balance_error?: string
  cdt_bill?: number
  cdt_bill_fetched_at?: string
  cdt_bill_error?: string
  instance_bills: InstanceBillView[]
  instance_bill_fetched_at?: string
  instance_bill_error?: string
  billing_cycle: string
  total_instance_cost?: number
}

export interface BillingView {
  accounts: AccountBillingView[]
  generated_at: string
}

export interface DiscoveredInstance {
  region_id: string
  instance_id: string
  name: string
  instance_type?: string
  status: string
  charge_type?: string
  internet_charge_type?: string
  network_type?: string
  cdt_eligible: boolean
  eligibility_reason?: string
}

export interface EventItem {
  id: number
  type: string
  severity: 'info' | 'warning' | 'critical' | string
  title: string
  message: string
  pool_id?: number
  instance_id?: number
  fields?: Record<string, string>
  created_at: string
}

export interface AuditLogItem {
  id: number
  actor: string
  action: string
  target_type?: string
  target_id?: number
  summary: string
  ip?: string
  created_at: string
}

export interface Job {
  id: string
  type: string
  account_id?: number
  pool_id?: number
  instance_id?: number
  status: 'queued' | 'running' | 'completed' | 'failed'
  attempts: number
  max_attempts: number
  available_at: string
  created_at: string
  updated_at: string
  started_at?: string
  finished_at?: string
  result?: string
  error?: string
}

export interface BatchItemResult {
  instance_id: number
  name: string
  status: 'completed' | 'skipped' | 'failed' | string
  message: string
}

export interface BatchResult {
  action: string
  items: BatchItemResult[]
  summary: { completed: number; skipped: number; failed: number }
}

export interface EmailConfig {
  enabled: boolean
  host: string
  port: number
  username: string
  password?: string
  password_configured?: boolean
  to: string
  security: string
}

export interface TelegramConfig {
  enabled: boolean
  token?: string
  token_configured?: boolean
  chat_id: string
  base_url: string
  proxy_url: string
}

export interface WebhookConfig {
  enabled: boolean
  url: string
  secret?: string
  secret_configured?: boolean
}

export interface NotificationConfig {
  email: EmailConfig
  telegram: TelegramConfig
  webhook: WebhookConfig
}

export interface Settings {
  panel_mode: PanelMode
  timezone: string
  public_enabled: boolean
  public_show_history: boolean
  guard_interval_sec: number
  billing_enabled: boolean
  notifications: NotificationConfig
}

export interface BatchSettings {
  stop_mode?: 'KeepCharging' | 'StopCharging'
  guard_auto_stop?: boolean
  keepalive_enabled?: boolean
  schedule_enabled?: boolean
  schedule_mode?: 'simple' | 'advanced'
  start_time?: string
  stop_time?: string
  start_cron?: string
  stop_cron?: string
}

export interface CreateAccountPayload {
  name: string
  site_type: SiteType
  access_key_id: string
  access_key_secret: string
  region_id: string
  pool: {
    name: string
    quota_gb: number
    warning_gb: number
    stop_gb: number
    guard_mode: 'stop' | 'notify_only' | 'off'
    auto_recover: boolean
  }
  instances: Array<{
    instance_id: string
    name: string
    public_alias: string
    stop_mode: 'KeepCharging' | 'StopCharging'
    guard_auto_stop: boolean
    keepalive_enabled: boolean
    schedule_enabled: boolean
    schedule_mode?: 'simple' | 'advanced'
    start_time?: string
    stop_time?: string
    start_cron?: string
    stop_cron?: string
  }>
}
