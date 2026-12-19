package domain

import "time"

const (
	SiteChina         = "china"
	SiteInternational = "international"

	ScopeChina         = "china"
	ScopeInternational = "international"

	PanelSingle = "single"
	PanelMulti  = "multi"

	StatusUnknown  = "Unknown"
	StatusRunning  = "Running"
	StatusStopped  = "Stopped"
	StatusStarting = "Starting"
	StatusStopping = "Stopping"

	StopModeCharging    = "KeepCharging"
	StopModeStopCharging = "StopCharging"

	GuardModeStop       = "stop"
	GuardModeNotifyOnly = "notify_only"
	GuardModeOff        = "off"

	ProtectionNormal     = "normal"
	ProtectionWarning    = "warning"
	ProtectionLatched    = "latched"
	ProtectionOverridden = "overridden"
	ProtectionPaused     = "paused"
	ProtectionStale      = "stale"
	ProtectionDisabled   = "disabled"

	LatchActive     = "active"
	LatchResolved   = "resolved"
	LatchOverridden = "overridden"

	ScheduleSimple   = "simple"
	ScheduleAdvanced = "advanced"

	JobQueued    = "queued"
	JobRunning   = "running"
	JobCompleted = "completed"
	JobFailed    = "failed"

	JobMonitorPool       = "monitor_pool"
	JobRefreshPool       = "refresh_pool"
	JobRefreshStatus     = "refresh_status"
	JobInstanceAction    = "instance_action"
	JobBatch             = "batch"
	JobBillingRefresh    = "billing_refresh"
	JobTestNotification  = "test_notification"

	ActionStart = "start"
	ActionStop  = "stop"

	SourceManual    = "manual"
	SourceGuard     = "guard"
	SourceSchedule  = "schedule"
	SourceKeepAlive = "keepalive"
	SourceAutoRecover = "auto_recover"

	ChannelEmail    = "email"
	ChannelTelegram = "telegram"
	ChannelWebhook  = "webhook"
)

var BillingZone = time.FixedZone("CST", 8*3600)

// CloudAccount is one Aliyun account credential entry. Its secret is encrypted at rest.
type CloudAccount struct {
	ID              int64      `json:"id"`
	SiteType        string     `json:"site_type"`
	Name            string     `json:"name"`
	AccessKeyID     string     `json:"access_key_id"`
	AccessKeySecret string     `json:"-"`
	SecretEncrypted string     `json:"-"`
	SecretConfigured bool      `json:"secret_configured"`
	Enabled         bool       `json:"enabled"`
	VerifiedAt      *time.Time `json:"verified_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"-"`
}

// TrafficPool is the unit of CDT quota and guard policy: one account plus one
// traffic scope (Chinese mainland or outside Chinese mainland).
type TrafficPool struct {
	ID           int64      `json:"id"`
	AccountID    int64      `json:"account_id"`
	Scope        string     `json:"scope"`
	Name         string     `json:"name"`
	QuotaGB      float64    `json:"quota_gb"`
	WarningGB    float64    `json:"warning_gb"`
	StopGB       float64    `json:"stop_gb"`
	GuardMode    string     `json:"guard_mode"`
	GuardPaused  bool       `json:"guard_paused"`
	AutoRecover  bool       `json:"auto_recover"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DeletedAt    *time.Time `json:"-"`
}

// PoolRuntime is the latest observed snapshot for a traffic pool.
type PoolRuntime struct {
	PoolID           int64             `json:"pool_id"`
	BillingMonth     string            `json:"billing_month"`
	UsedGB           float64           `json:"used_gb"`
	Percentage       float64           `json:"percentage"`
	SampledAt        *time.Time        `json:"sampled_at,omitempty"`
	FetchedAt        *time.Time        `json:"fetched_at,omitempty"`
	LastAttemptAt    *time.Time        `json:"last_attempt_at,omitempty"`
	ByRegion         map[string]float64 `json:"by_region,omitempty"`
	IsStale          bool              `json:"is_stale"`
	LastError        string            `json:"last_error,omitempty"`
	LastErrorAt      *time.Time        `json:"last_error_at,omitempty"`
	StaleNotified    bool              `json:"stale_notified"`
}

// Instance is a managed ECS instance. Configuration and runtime are stored separately.
type Instance struct {
	ID                int64      `json:"id"`
	PoolID            int64      `json:"pool_id"`
	RegionID          string     `json:"region_id"`
	InstanceID        string     `json:"instance_id"`
	Name              string     `json:"name"`
	PublicAlias       string     `json:"public_alias"`
	PublicID          string     `json:"public_id"`
	DisplayOrder      int        `json:"display_order"`
	StopMode          string     `json:"stop_mode"`
	GuardAutoStop     bool       `json:"guard_auto_stop"`
	KeepAliveEnabled  bool       `json:"keepalive_enabled"`
	ScheduleEnabled   bool       `json:"schedule_enabled"`
	ScheduleMode      string     `json:"schedule_mode"`
	StartTime         string     `json:"start_time"`
	StopTime          string     `json:"stop_time"`
	StartCron         string     `json:"start_cron"`
	StopCron          string     `json:"stop_cron"`
	ManualHold        bool       `json:"manual_hold"`
	ManualHoldAt      *time.Time `json:"manual_hold_at,omitempty"`
	GuardStoppedMonth string     `json:"guard_stopped_month,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	DeletedAt         *time.Time `json:"-"`
}

// InstanceRuntime holds observed ECS state. Public IPs are never put into list DTOs.
type InstanceRuntime struct {
	InstanceID         int64      `json:"instance_id"`
	Status             string     `json:"status"`
	PublicIP           string     `json:"-"`
	PublicIPv6         string     `json:"-"`
	IPUpdatedAt        *time.Time `json:"-"`
	InstanceType       string     `json:"instance_type,omitempty"`
	ChargeType         string     `json:"charge_type,omitempty"`
	InternetChargeType string     `json:"internet_charge_type,omitempty"`
	NetworkType        string     `json:"network_type,omitempty"`
	CDTEligible        bool       `json:"cdt_eligible"`
	EligibilityReason  string     `json:"eligibility_reason,omitempty"`
	StatusUpdatedAt    *time.Time `json:"status_updated_at,omitempty"`
	LastError          string     `json:"last_error,omitempty"`
	KeepAliveFailures  int        `json:"keepalive_failures"`
	KeepAliveNextAt    *time.Time `json:"keepalive_next_at,omitempty"`
}

// GuardLatch records that a pool reached its stop threshold in a billing month.
type GuardLatch struct {
	ID             int64      `json:"id"`
	PoolID         int64      `json:"pool_id"`
	BillingMonth   string     `json:"billing_month"`
	State          string     `json:"state"`
	TriggeredAt    time.Time  `json:"triggered_at"`
	TriggerUsedGB  float64    `json:"trigger_used_gb"`
	ResolvedAt     *time.Time `json:"resolved_at,omitempty"`
	ResolvedBy     string     `json:"resolved_by,omitempty"`
}

// Job is an asynchronous unit of work.
type Job struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	AccountID   int64      `json:"account_id,omitempty"`
	PoolID      int64      `json:"pool_id,omitempty"`
	InstanceID  int64      `json:"instance_id,omitempty"`
	Payload     string     `json:"-"`
	UniqueKey   string     `json:"-"`
	Status      string     `json:"status"`
	Attempts    int        `json:"attempts"`
	MaxAttempts int        `json:"max_attempts"`
	AvailableAt time.Time  `json:"available_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Result      string     `json:"result,omitempty"`
	Error       string     `json:"error,omitempty"`
}

type Event struct {
	ID         int64             `json:"id"`
	Type       string            `json:"type"`
	Severity   string            `json:"severity"`
	Title      string            `json:"title"`
	Message    string            `json:"message"`
	PoolID     int64             `json:"pool_id,omitempty"`
	InstanceID int64             `json:"instance_id,omitempty"`
	Fields     map[string]string `json:"fields,omitempty"`
	CreatedAt  time.Time         `json:"created_at"`
}

type AuditLog struct {
	ID         int64     `json:"id"`
	Actor      string    `json:"actor"`
	Action     string    `json:"action"`
	TargetType string    `json:"target_type,omitempty"`
	TargetID   int64     `json:"target_id,omitempty"`
	Summary    string    `json:"summary"`
	IP         string    `json:"ip,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type TrafficSample struct {
	PoolID       int64             `json:"pool_id"`
	BillingMonth string            `json:"billing_month"`
	SampledAt    time.Time         `json:"sampled_at"`
	FetchedAt    time.Time         `json:"fetched_at"`
	UsedGB       float64           `json:"used_gb"`
	Source       string            `json:"source"`
	ByRegion     map[string]float64 `json:"by_region,omitempty"`
}

type HistoryPoint struct {
	At     time.Time `json:"at"`
	UsedGB float64   `json:"used_gb"`
}

type HistoryResponse struct {
	Range        string         `json:"range"`
	BillingMonth string         `json:"billing_month"`
	Points       []HistoryPoint `json:"points"`
}

type PublicHistoryResponse struct {
	Range  string         `json:"range"`
	Points []HistoryPoint `json:"points"`
}

func (h HistoryResponse) Public() PublicHistoryResponse {
	return PublicHistoryResponse{Range: h.Range, Points: h.Points}
}

// EmailConfig, TelegramConfig and WebhookConfig hold notification settings.
// Secret fields are encrypted in storage and scrubbed from API responses.
type EmailConfig struct {
	Enabled            bool   `json:"enabled"`
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Username           string `json:"username"`
	Password           string `json:"password,omitempty"`
	PasswordConfigured bool   `json:"password_configured"`
	To                 string `json:"to"`
	Security           string `json:"security"`
}

type TelegramConfig struct {
	Enabled         bool   `json:"enabled"`
	Token           string `json:"token,omitempty"`
	TokenConfigured bool   `json:"token_configured"`
	ChatID          string `json:"chat_id"`
	BaseURL         string `json:"base_url"`
	ProxyURL        string `json:"proxy_url"`
}

type WebhookConfig struct {
	Enabled        bool   `json:"enabled"`
	URL            string `json:"url"`
	Secret         string `json:"secret,omitempty"`
	SecretConfigured bool `json:"secret_configured"`
}

type NotificationConfig struct {
	Email    EmailConfig    `json:"email"`
	Telegram TelegramConfig `json:"telegram"`
	Webhook  WebhookConfig  `json:"webhook"`
}

type NotificationEvent struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Title      string            `json:"title"`
	Summary    string            `json:"summary"`
	PoolID     int64             `json:"pool_id,omitempty"`
	InstanceID int64             `json:"instance_id,omitempty"`
	Fields     map[string]string `json:"fields,omitempty"`
	CreatedAt  time.Time         `json:"created_at"`
}

type Settings struct {
	PanelMode           string             `json:"panel_mode"`
	Timezone            string             `json:"timezone"`
	PublicEnabled       bool               `json:"public_enabled"`
	PublicShowHistory   bool               `json:"public_show_history"`
	GuardIntervalSec    int                `json:"guard_interval_sec"`
	BillingEnabled      bool               `json:"billing_enabled"`
	Notifications       NotificationConfig `json:"notifications"`
}

func DefaultSettings() Settings {
	return Settings{
		PanelMode:         PanelSingle,
		Timezone:          "Asia/Shanghai",
		GuardIntervalSec:  300,
		BillingEnabled:    true,
		Notifications: NotificationConfig{
			Email:    EmailConfig{Port: 465, Security: "ssl"},
			Telegram: TelegramConfig{BaseURL: "https://api.telegram.org"},
		},
	}
}

// ---------- Views / DTOs ----------

type GuardLatchView struct {
	ID            int64      `json:"id"`
	BillingMonth  string     `json:"billing_month"`
	State         string     `json:"state"`
	TriggeredAt   time.Time  `json:"triggered_at"`
	TriggerUsedGB float64    `json:"trigger_used_gb"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
	ResolvedBy    string     `json:"resolved_by,omitempty"`
}

type PoolView struct {
	ID                 int64           `json:"id"`
	AccountID          int64           `json:"account_id"`
	AccountName        string          `json:"account_name"`
	SiteType           string          `json:"site_type"`
	Scope              string          `json:"scope"`
	Name               string          `json:"name"`
	QuotaGB            float64         `json:"quota_gb"`
	WarningGB          float64         `json:"warning_gb"`
	StopGB             float64         `json:"stop_gb"`
	GuardMode          string          `json:"guard_mode"`
	GuardPaused        bool            `json:"guard_paused"`
	AutoRecover        bool            `json:"auto_recover"`
	UsedGB             float64         `json:"used_gb"`
	RemainingGB        float64         `json:"remaining_gb"`
	Percentage         float64         `json:"percentage"`
	BillingMonth       string          `json:"billing_month"`
	FetchedAt          *time.Time      `json:"fetched_at,omitempty"`
	SampledAt          *time.Time      `json:"sampled_at,omitempty"`
	IsStale            bool            `json:"is_stale"`
	LastError          string          `json:"last_error,omitempty"`
	LastErrorAt        *time.Time      `json:"last_error_at,omitempty"`
	ProtectionStatus   string          `json:"protection_status"`
	ActiveLatch        *GuardLatchView `json:"active_latch,omitempty"`
	InstanceCount      int             `json:"instance_count"`
	RunningCount       int             `json:"running_count"`
	ByRegion           map[string]float64 `json:"by_region,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

type InstanceView struct {
	ID                  int64      `json:"id"`
	PoolID              int64      `json:"pool_id"`
	PoolName            string     `json:"pool_name"`
	AccountID           int64      `json:"account_id"`
	AccountName         string     `json:"account_name"`
	SiteType            string     `json:"site_type"`
	Scope               string     `json:"scope"`
	RegionID            string     `json:"region_id"`
	InstanceID          string     `json:"instance_id"`
	Name                string     `json:"name"`
	PublicAlias         string     `json:"public_alias"`
	PublicID            string     `json:"public_id"`
	DisplayOrder        int        `json:"display_order"`
	StopMode            string     `json:"stop_mode"`
	GuardAutoStop       bool       `json:"guard_auto_stop"`
	KeepAliveEnabled    bool       `json:"keepalive_enabled"`
	ScheduleEnabled     bool       `json:"schedule_enabled"`
	ScheduleMode        string     `json:"schedule_mode"`
	StartTime           string     `json:"start_time"`
	StopTime            string     `json:"stop_time"`
	StartCron           string     `json:"start_cron"`
	StopCron            string     `json:"stop_cron"`
	ManualHold          bool       `json:"manual_hold"`
	ManualHoldAt        *time.Time `json:"manual_hold_at,omitempty"`
	GuardStoppedMonth   string     `json:"guard_stopped_month,omitempty"`
	Status              string     `json:"status"`
	StatusUpdatedAt     *time.Time `json:"status_updated_at,omitempty"`
	HasPublicIP         bool       `json:"has_public_ip"`
	HasPublicIPv6       bool       `json:"has_public_ipv6"`
	InstanceType        string     `json:"instance_type,omitempty"`
	ChargeType          string     `json:"charge_type,omitempty"`
	InternetChargeType  string     `json:"internet_charge_type,omitempty"`
	NetworkType         string     `json:"network_type,omitempty"`
	CDTEligible         bool       `json:"cdt_eligible"`
	EligibilityReason   string     `json:"eligibility_reason,omitempty"`
	LastError           string     `json:"last_error,omitempty"`
	KeepAliveFailures   int        `json:"keepalive_failures"`
	KeepAliveNextAt     *time.Time `json:"keepalive_next_at,omitempty"`
	PoolUsedGB          float64    `json:"pool_used_gb"`
	PoolQuotaGB         float64    `json:"pool_quota_gb"`
	PoolPercentage      float64    `json:"pool_percentage"`
	PoolBillingMonth    string     `json:"pool_billing_month"`
	PoolFetchedAt       *time.Time `json:"pool_fetched_at,omitempty"`
	PoolStale           bool       `json:"pool_stale"`
	PoolProtectionStatus string    `json:"pool_protection_status"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

type OverviewSummary struct {
	Pools         int     `json:"pools"`
	Instances     int     `json:"instances"`
	Running       int     `json:"running"`
	Stopped       int     `json:"stopped"`
	Warning       int     `json:"warning"`
	Latched       int     `json:"latched"`
	Paused        int     `json:"paused"`
	Stale         int     `json:"stale"`
	UsedGB        float64 `json:"used_gb"`
	QuotaGB       float64 `json:"quota_gb"`
	Percentage    float64 `json:"percentage"`
}

type Overview struct {
	GeneratedAt time.Time      `json:"generated_at"`
	PanelMode   string         `json:"panel_mode"`
	Pools       []PoolView     `json:"pools"`
	Instances   []InstanceView `json:"instances"`
	Summary     OverviewSummary `json:"summary"`
}

type PublicInstance struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type PublicPool struct {
	ID         string           `json:"id"`
	UsedGB     float64          `json:"used_gb"`
	QuotaGB    float64          `json:"quota_gb"`
	Percentage float64          `json:"percentage"`
	UpdatedAt  *time.Time       `json:"updated_at,omitempty"`
	Instances  []PublicInstance `json:"instances"`
}

type PublicOverview struct {
	Enabled   bool         `json:"enabled"`
	UpdatedAt *time.Time   `json:"updated_at,omitempty"`
	Pools     []PublicPool `json:"pools"`
}

type InstanceNetwork struct {
	InstanceID   int64      `json:"instance_id"`
	Name         string     `json:"name"`
	RegionID     string     `json:"region_id"`
	CloudInstanceID string  `json:"cloud_instance_id"`
	PublicIP     string     `json:"public_ip,omitempty"`
	PublicIPv6   string     `json:"public_ipv6,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
}

type InstanceBillView struct {
	InstanceID   int64    `json:"instance_id"`
	CloudInstanceID string `json:"cloud_instance_id"`
	Name         string   `json:"name"`
	RegionID     string   `json:"region_id"`
	Amount       *float64 `json:"amount,omitempty"`
}

type AccountBillingView struct {
	AccountID          int64              `json:"account_id"`
	AccountName        string             `json:"account_name"`
	SiteType           string             `json:"site_type"`
	Currency           string             `json:"currency,omitempty"`
	Balance            *float64           `json:"balance,omitempty"`
	BalanceFetchedAt   *time.Time         `json:"balance_fetched_at,omitempty"`
	BalanceError       string             `json:"balance_error,omitempty"`
	CDTBill            *float64           `json:"cdt_bill,omitempty"`
	CDTBillFetchedAt   *time.Time         `json:"cdt_bill_fetched_at,omitempty"`
	CDTBillError       string             `json:"cdt_bill_error,omitempty"`
	InstanceBills      []InstanceBillView `json:"instance_bills"`
	InstanceBillFetchedAt *time.Time      `json:"instance_bill_fetched_at,omitempty"`
	InstanceBillError  string             `json:"instance_bill_error,omitempty"`
	BillingCycle       string             `json:"billing_cycle"`
	TotalInstanceCost  *float64           `json:"total_instance_cost,omitempty"`
}

type BillingView struct {
	Accounts    []AccountBillingView `json:"accounts"`
	GeneratedAt time.Time            `json:"generated_at"`
}

type BootstrapInfo struct {
	Initialized   bool   `json:"initialized"`
	PublicEnabled bool   `json:"public_enabled"`
	PanelMode     string `json:"panel_mode"`
}

type DiscoveredInstance struct {
	RegionID            string `json:"region_id"`
	InstanceID          string `json:"instance_id"`
	Name                string `json:"name"`
	InstanceType        string `json:"instance_type,omitempty"`
	Status              string `json:"status"`
	ChargeType          string `json:"charge_type,omitempty"`
	InternetChargeType  string `json:"internet_charge_type,omitempty"`
	NetworkType         string `json:"network_type,omitempty"`
	CDTEligible         bool   `json:"cdt_eligible"`
	EligibilityReason   string `json:"eligibility_reason,omitempty"`
}
