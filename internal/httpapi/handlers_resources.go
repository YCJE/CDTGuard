package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/engine"
	"cdtguard/internal/store"
)

const maxLabelLength = 100

func tooLong(value string, max int) bool {
	return utf8.RuneCountInString(value) > max
}

func truncateLabel(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

func normalizeSite(site string) string {
	if strings.EqualFold(strings.TrimSpace(site), domain.SiteInternational) {
		return domain.SiteInternational
	}
	return domain.SiteChina
}

func scopeLabel(scope string) string {
	if scope == domain.ScopeChina {
		return "中国内地"
	}
	return "非中国内地"
}

func defaultQuota(scope string) float64 {
	if scope == domain.ScopeChina {
		return 20
	}
	return 200
}

// ---------- overview & public read models ----------

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	data, err := s.store.BuildOverview(r.Context(), time.Now())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "overview_failed", "读取概览失败")
		return
	}
	writeJSONConditional(w, r, "private, no-cache", data)
}

func (s *Server) publicOverview(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取设置失败")
		return
	}
	if !settings.PublicEnabled {
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, r, http.StatusNotFound, "public_disabled", "公开访问未开启")
		return
	}
	if !s.allowRate("public:"+s.clientIP(r), 240, time.Minute) {
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "请求过于频繁")
		return
	}
	data, err := s.store.BuildPublicOverview(r.Context(), time.Now())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "overview_failed", "读取公开概览失败")
		return
	}
	writeJSONConditional(w, r, "public, max-age=15, stale-while-revalidate=30", data)
}

func (s *Server) publicHistory(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取设置失败")
		return
	}
	if !settings.PublicEnabled {
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, r, http.StatusNotFound, "public_disabled", "公开访问未开启")
		return
	}
	if !settings.PublicShowHistory {
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, r, http.StatusNotFound, "public_history_disabled", "公开趋势图未开启")
		return
	}
	if !s.allowRate("public_history:"+s.clientIP(r), 120, time.Minute) {
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "请求过于频繁")
		return
	}
	publicPoolID := strings.TrimSpace(r.URL.Query().Get("pool"))
	if publicPoolID == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "缺少 pool 参数")
		return
	}
	poolID, err := s.store.ResolvePublicPoolID(r.Context(), publicPoolID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	instances, err := s.store.ListInstances(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "history_failed", "读取历史数据失败")
		return
	}
	visible := false
	for _, inst := range instances {
		if inst.PoolID == poolID {
			visible = true
			break
		}
	}
	if !visible {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	history, err := s.store.GetHistory(r.Context(), poolID, "month", time.Now())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "history_failed", "读取历史数据失败")
		return
	}
	writeJSONConditional(w, r, "public, max-age=30, stale-while-revalidate=60", history.Public())
}

func (s *Server) instanceDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "实例 ID 无效")
		return
	}
	data, err := s.store.BuildOverview(r.Context(), time.Now())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "overview_failed", "读取实例失败")
		return
	}
	for _, inst := range data.Instances {
		if inst.ID == id {
			writeJSONConditional(w, r, "private, no-cache", inst)
			return
		}
	}
	writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
}

func (s *Server) instanceHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "实例 ID 无效")
		return
	}
	inst, err := s.store.GetInstance(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
		return
	}
	rangeKey := r.URL.Query().Get("range")
	if rangeKey != "24h" && rangeKey != "month" {
		rangeKey = "month"
	}
	history, err := s.store.GetHistory(r.Context(), inst.PoolID, rangeKey, time.Now())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "history_failed", "读取历史数据失败")
		return
	}
	writeJSONConditional(w, r, "private, no-cache", history)
}

func (s *Server) instanceNetwork(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "实例 ID 无效")
		return
	}
	network, err := s.store.GetInstanceNetwork(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
		return
	}
	s.audit(r, "admin", "view_network", "instance", id, "查看实例网络信息: "+network.Name)
	writeJSON(w, r, http.StatusOK, network)
}

// ---------- discovery & accounts ----------

func (s *Server) discovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowRate("discovery:"+s.clientIP(r), 30, 10*time.Minute) {
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "操作过于频繁，请稍后再试")
		return
	}
	var req struct {
		SiteType        string `json:"site_type"`
		AccessKeyID     string `json:"access_key_id"`
		AccessKeySecret string `json:"access_key_secret"`
		RegionID        string `json:"region_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	region := strings.TrimSpace(req.RegionID)
	if !aliyun.ValidRegion(region) {
		writeError(w, r, http.StatusBadRequest, "invalid_region", "地域 ID 格式无效")
		return
	}
	instances, err := s.engine.DiscoverInstances(r.Context(), normalizeSite(req.SiteType), strings.TrimSpace(req.AccessKeyID), strings.TrimSpace(req.AccessKeySecret), region)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusBadGateway, "aliyun_error", err.Error())
		}
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"region_id": region,
		"scope":     aliyun.TrafficClass(region),
		"instances": instances,
	})
}

type createInstanceInput struct {
	InstanceID       string `json:"instance_id"`
	Name             string `json:"name"`
	PublicAlias      string `json:"public_alias"`
	StopMode         string `json:"stop_mode"`
	GuardAutoStop    *bool  `json:"guard_auto_stop"`
	KeepAliveEnabled *bool  `json:"keepalive_enabled"`
	ScheduleEnabled  *bool  `json:"schedule_enabled"`
	ScheduleMode     string `json:"schedule_mode"`
	StartTime        string `json:"start_time"`
	StopTime         string `json:"stop_time"`
	StartCron        string `json:"start_cron"`
	StopCron         string `json:"stop_cron"`
}

type createPoolInput struct {
	Name        string  `json:"name"`
	QuotaGB     float64 `json:"quota_gb"`
	WarningGB   float64 `json:"warning_gb"`
	StopGB      float64 `json:"stop_gb"`
	GuardMode   string  `json:"guard_mode"`
	AutoRecover bool    `json:"auto_recover"`
}

type createAccountRequest struct {
	Name            string                `json:"name"`
	SiteType        string                `json:"site_type"`
	AccessKeyID     string                `json:"access_key_id"`
	AccessKeySecret string                `json:"access_key_secret"`
	RegionID        string                `json:"region_id"`
	Pool            createPoolInput       `json:"pool"`
	Instances       []createInstanceInput `json:"instances"`
}

func validStopMode(mode string) string {
	if mode == domain.StopModeStopCharging {
		return mode
	}
	return domain.StopModeCharging
}

const (
	minPoolThresholdGB = 0.001
	maxPoolThresholdGB = 1e9
)

func validatePoolThresholds(quota, warning, stop float64) error {
	for _, value := range []float64{quota, warning, stop} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < minPoolThresholdGB || value > maxPoolThresholdGB {
			return errors.New("额度、预警线和停机线必须在 0.001～1000000000 GB 之间")
		}
	}
	if warning >= stop {
		return errors.New("预警线必须小于停机线")
	}
	if stop > quota+1e-9 {
		return errors.New("停机线不能高于额度")
	}
	return nil
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req createAccountRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误: "+err.Error())
		return
	}
	req.SiteType = normalizeSite(req.SiteType)
	req.Name = strings.TrimSpace(req.Name)
	req.AccessKeyID = strings.TrimSpace(req.AccessKeyID)
	req.AccessKeySecret = strings.TrimSpace(req.AccessKeySecret)
	req.RegionID = strings.TrimSpace(req.RegionID)
	if req.Name == "" || req.AccessKeyID == "" || req.AccessKeySecret == "" || req.RegionID == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "账号名称、AccessKey、地域不能为空")
		return
	}
	if tooLong(req.Name, maxLabelLength) || tooLong(req.AccessKeyID, 128) || tooLong(req.AccessKeySecret, 256) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "账号名称或 AccessKey 超出长度限制")
		return
	}
	if !aliyun.ValidRegion(req.RegionID) {
		writeError(w, r, http.StatusBadRequest, "invalid_region", "地域 ID 格式无效")
		return
	}
	if len(req.Instances) == 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请至少选择一个实例")
		return
	}
	if len(req.Instances) > 200 {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "单个账号最多选择 200 个实例")
		return
	}
	// Optimistic single-mode pre-check before any network call; re-checked under
	// resourceMu right before persistence. Slow Aliyun verification must not hold
	// resourceMu and block guard pause / threshold edits / settings updates.
	{
		settings, err := s.store.GetSettings(r.Context())
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
			return
		}
		pools, instancesCount, err := s.store.CountActiveInstances(r.Context())
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "读取配置失败")
			return
		}
		if settings.PanelMode == domain.PanelSingle {
			if pools > 0 || instancesCount > 0 {
				writeError(w, r, http.StatusConflict, "single_mode_violation", "单机模式只能管理 1 个账号、1 个流量池和 1 个实例，请先删除现有配置或切换到多机模式")
				return
			}
			if len(req.Instances) != 1 {
				writeError(w, r, http.StatusBadRequest, "single_mode_violation", "单机模式只能选择 1 个主实例")
				return
			}
		}
	}
	scope := aliyun.TrafficClass(req.RegionID)
	poolName := strings.TrimSpace(req.Pool.Name)
	if poolName == "" {
		poolName = truncateLabel(req.Name+" · "+scopeLabel(scope), maxLabelLength)
	}
	if tooLong(poolName, maxLabelLength) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "流量池名称不能超过 100 个字符")
		return
	}
	quota := req.Pool.QuotaGB
	if quota <= 0 {
		quota = defaultQuota(scope)
	}
	warning := req.Pool.WarningGB
	if warning <= 0 {
		warning = quota * 0.8
	}
	stop := req.Pool.StopGB
	if stop <= 0 {
		stop = quota * 0.9
	}
	if err := validatePoolThresholds(quota, warning, stop); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_thresholds", err.Error())
		return
	}
	guardMode := req.Pool.GuardMode
	if guardMode == "" {
		guardMode = domain.GuardModeStop
	}
	if guardMode != domain.GuardModeStop && guardMode != domain.GuardModeNotifyOnly && guardMode != domain.GuardModeOff {
		writeError(w, r, http.StatusBadRequest, "invalid_guard_mode", "保护模式无效")
		return
	}
	ids := make([]string, 0, len(req.Instances))
	seen := map[string]bool{}
	for _, input := range req.Instances {
		id := strings.TrimSpace(input.InstanceID)
		if id == "" || len(id) > 128 || strings.ContainsAny(id, " \t\r\n") {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "实例 ID 为空、格式无效或重复")
			return
		}
		if seen[id] {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "实例 ID 为空或重复")
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	infos, err := s.engine.VerifyInstances(r.Context(), req.SiteType, req.AccessKeyID, req.AccessKeySecret, req.RegionID, ids)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusBadGateway, "aliyun_error", err.Error())
		}
		return
	}
	infoByID := map[string]aliyun.InstanceInfo{}
	for _, info := range infos {
		infoByID[info.InstanceID] = info
	}

	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
		return
	}
	pools, instancesCount, err := s.store.CountActiveInstances(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取配置失败")
		return
	}
	if settings.PanelMode == domain.PanelSingle {
		if pools > 0 || instancesCount > 0 {
			writeError(w, r, http.StatusConflict, "single_mode_violation", "单机模式只能管理 1 个账号、1 个流量池和 1 个实例，请先删除现有配置或切换到多机模式")
			return
		}
		if len(req.Instances) != 1 {
			writeError(w, r, http.StatusBadRequest, "single_mode_violation", "单机模式只能选择 1 个主实例")
			return
		}
	}
	now := time.Now().UTC()
	acc, err := s.store.CreateAccount(r.Context(), req.SiteType, req.Name, req.AccessKeyID, req.AccessKeySecret)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, r, http.StatusConflict, "account_exists", "该站点下已存在相同的 AccessKey ID")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "account_create_failed", "保存账号失败")
		return
	}
	cleanup := func() { _ = s.store.SoftDeleteAccount(context.Background(), acc.ID) }
	pool, err := s.store.CreatePool(r.Context(), domain.TrafficPool{
		AccountID: acc.ID, Scope: scope, Name: poolName, QuotaGB: quota, WarningGB: warning, StopGB: stop,
		GuardMode: guardMode, AutoRecover: req.Pool.AutoRecover,
	})
	if err != nil {
		cleanup()
		if errors.Is(err, store.ErrConflict) {
			writeError(w, r, http.StatusConflict, "pool_exists", "该账号的流量池已存在")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "pool_create_failed", "创建流量池失败")
		return
	}
	createdIDs := make([]int64, 0, len(req.Instances))
	for order, input := range req.Instances {
		cloudID := strings.TrimSpace(input.InstanceID)
		info, ok := infoByID[cloudID]
		if !ok {
			cleanup()
			writeError(w, r, http.StatusBadRequest, "instance_not_found", "阿里云未返回实例 "+cloudID)
			return
		}
		name := strings.TrimSpace(input.Name)
		if name == "" {
			name = info.Name
			if name == "" {
				name = cloudID
			}
		}
		// Aliyun allows instance names up to 128 characters; panel labels cap at
		// 100. Truncate default/instance names instead of rejecting valid ECS.
		if tooLong(name, maxLabelLength) {
			name = truncateLabel(name, maxLabelLength)
		}
		if tooLong(strings.TrimSpace(input.PublicAlias), maxLabelLength) {
			cleanup()
			writeError(w, r, http.StatusBadRequest, "invalid_request", fmt.Sprintf("实例 %s 的名称或公开别名过长", cloudID))
			return
		}
		autoStop := true
		if input.GuardAutoStop != nil {
			autoStop = *input.GuardAutoStop
		}
		if autoStop && !info.CDTEligible {
			cleanup()
			writeError(w, r, http.StatusUnprocessableEntity, "cdt_not_eligible", fmt.Sprintf("实例 %s 不适用 CDT 流量保护：%s", name, info.EligibilityReason))
			return
		}
		stopMode := validStopMode(input.StopMode)
		schedule := domain.Instance{
			PoolID: pool.ID, RegionID: req.RegionID, InstanceID: cloudID, Name: name, PublicAlias: strings.TrimSpace(input.PublicAlias),
			DisplayOrder: order, StopMode: stopMode, GuardAutoStop: autoStop,
			KeepAliveEnabled: input.KeepAliveEnabled != nil && *input.KeepAliveEnabled,
			ScheduleEnabled:  input.ScheduleEnabled != nil && *input.ScheduleEnabled,
			ScheduleMode:     strings.TrimSpace(input.ScheduleMode), StartTime: strings.TrimSpace(input.StartTime), StopTime: strings.TrimSpace(input.StopTime),
			StartCron: strings.TrimSpace(input.StartCron), StopCron: strings.TrimSpace(input.StopCron),
		}
		if schedule.ScheduleMode == "" {
			schedule.ScheduleMode = domain.ScheduleSimple
		}
		if err = engine.ValidateSchedule(schedule); err != nil {
			cleanup()
			writeError(w, r, http.StatusBadRequest, "invalid_schedule", fmt.Sprintf("实例 %s 计划无效: %s", name, err.Error()))
			return
		}
		inst, createErr := s.store.CreateInstance(r.Context(), schedule)
		if createErr != nil {
			cleanup()
			writeError(w, r, http.StatusInternalServerError, "instance_create_failed", "创建实例失败")
			return
		}
		createdIDs = append(createdIDs, inst.ID)
		rt := domain.InstanceRuntime{
			InstanceID: inst.ID, Status: info.Status, PublicIP: info.PublicIP, PublicIPv6: info.PublicIPv6,
			IPUpdatedAt: &now, InstanceType: info.InstanceType, ChargeType: info.ChargeType,
			InternetChargeType: info.InternetChargeType, NetworkType: info.NetworkType,
			CDTEligible: info.CDTEligible, EligibilityReason: info.EligibilityReason, StatusUpdatedAt: &now,
		}
		if err = s.store.SaveInstanceRuntime(r.Context(), rt); err != nil {
			cleanup()
			writeError(w, r, http.StatusInternalServerError, "instance_runtime_failed", "保存实例状态失败")
			return
		}
	}
	_ = s.store.UpdateAccountHealth(r.Context(), acc.ID, &now, "")
	s.audit(r, "admin", "account_created", "account", acc.ID, fmt.Sprintf("添加云账号 %s，创建流量池 %s，绑定 %d 个实例", req.Name, poolName, len(createdIDs)))
	var refreshJob domain.Job
	if job, jobErr := s.engine.EnqueuePoolRefresh(r.Context(), pool.ID); jobErr == nil {
		refreshJob = job
	}
	_, _ = s.engine.EnqueueBillingRefresh(r.Context(), acc.ID)
	writeJSON(w, r, http.StatusCreated, map[string]any{"success": true, "account_id": acc.ID, "pool_id": pool.ID, "job": refreshJob})
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "账号 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	acc, err := s.store.GetAccount(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "账号不存在")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "账号名称不能为空")
		return
	}
	if tooLong(req.Name, maxLabelLength) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "账号名称不能超过 100 个字符")
		return
	}
	if err = s.store.UpdateAccount(r.Context(), id, req.Name, acc.SiteType, acc.AccessKeyID, nil); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "not_found", "账号不存在")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "update_failed", "更新账号失败")
		return
	}
	s.audit(r, "admin", "account_updated", "account", id, "更新账号名称为 "+req.Name)
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "账号 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	acc, err := s.store.GetAccount(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "账号不存在")
		return
	}
	if err = s.store.SoftDeleteAccount(r.Context(), id); err != nil {
		writeError(w, r, http.StatusInternalServerError, "delete_failed", "删除账号失败")
		return
	}
	s.audit(r, "admin", "account_deleted", "account", id, "删除云账号 "+acc.Name+" 及其流量池/实例，停止监控与控制")
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) discoverAccountInstances(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "账号 ID 无效")
		return
	}
	if !s.allowRate("discovery:"+s.clientIP(r), 30, 10*time.Minute) {
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "操作过于频繁，请稍后再试")
		return
	}
	acc, err := s.store.GetAccount(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "账号不存在")
		return
	}
	var req struct {
		RegionID string `json:"region_id"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	region := strings.TrimSpace(req.RegionID)
	if !aliyun.ValidRegion(region) {
		writeError(w, r, http.StatusBadRequest, "invalid_region", "地域 ID 格式无效")
		return
	}
	instances, err := s.engine.DiscoverInstances(r.Context(), acc.SiteType, acc.AccessKeyID, acc.AccessKeySecret, region)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusBadGateway, "aliyun_error", err.Error())
		}
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"region_id": region, "scope": aliyun.TrafficClass(region), "instances": instances})
}

// ---------- pools ----------

// createPool adds a second CDT traffic pool (the other scope) to an existing
// account. Single mode is limited to one pool per account and one instance.
func (s *Server) createPool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	accountID, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "账号 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	acc, err := s.store.GetAccount(r.Context(), accountID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "云账号不存在")
		return
	}
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
		return
	}
	if settings.PanelMode == domain.PanelSingle {
		writeError(w, r, http.StatusConflict, "single_mode_violation", "单机模式只能有 1 个账号、1 个流量池和 1 个实例，请先切换到多机模式")
		return
	}
	var req struct {
		Scope       string  `json:"scope"`
		Name        string  `json:"name"`
		QuotaGB     float64 `json:"quota_gb"`
		WarningGB   float64 `json:"warning_gb"`
		StopGB      float64 `json:"stop_gb"`
		GuardMode   string  `json:"guard_mode"`
		AutoRecover bool    `json:"auto_recover"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	if req.Scope != domain.ScopeChina && req.Scope != domain.ScopeInternational {
		writeError(w, r, http.StatusBadRequest, "invalid_scope", "流量池类型必须为中国内地或非中国内地")
		return
	}
	quota := req.QuotaGB
	if quota <= 0 {
		quota = defaultQuota(req.Scope)
	}
	warning := req.WarningGB
	if warning <= 0 {
		warning = quota * 0.8
	}
	stop := req.StopGB
	if stop <= 0 {
		stop = quota * 0.9
	}
	if err = validatePoolThresholds(quota, warning, stop); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_thresholds", err.Error())
		return
	}
	guardMode := req.GuardMode
	if guardMode == "" {
		guardMode = domain.GuardModeStop
	}
	if guardMode != domain.GuardModeStop && guardMode != domain.GuardModeNotifyOnly && guardMode != domain.GuardModeOff {
		writeError(w, r, http.StatusBadRequest, "invalid_guard_mode", "保护模式无效")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = truncateLabel(acc.Name+" · "+scopeLabel(req.Scope), maxLabelLength)
	}
	if tooLong(name, maxLabelLength) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "流量池名称不能超过 100 个字符")
		return
	}
	pool, err := s.store.CreatePool(r.Context(), domain.TrafficPool{
		AccountID: acc.ID, Scope: req.Scope, Name: name, QuotaGB: quota, WarningGB: warning, StopGB: stop,
		GuardMode: guardMode, AutoRecover: req.AutoRecover,
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, r, http.StatusConflict, "pool_exists", "该账号已存在此类型的流量池")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "pool_create_failed", "创建流量池失败")
		return
	}
	// Fetch traffic right away so the new pool does not sit with empty runtime
	// until the next scheduled tick happens to pick it up.
	_, _ = s.engine.EnqueuePoolRefresh(r.Context(), pool.ID)
	s.audit(r, "admin", "pool_created", "pool", pool.ID, fmt.Sprintf("为云账号 %s 创建流量池 %s（%s）", acc.Name, pool.Name, scopeLabel(pool.Scope)))
	writeJSON(w, r, http.StatusCreated, map[string]any{"success": true, "pool_id": pool.ID})
}

func (s *Server) deletePool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "流量池 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	pool, err := s.store.GetPool(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	pools, err := s.store.ListPools(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取流量池失败")
		return
	}
	count := 0
	for _, p := range pools {
		if p.AccountID == pool.AccountID {
			count++
		}
	}
	if count <= 1 {
		writeError(w, r, http.StatusConflict, "last_pool", "这是该账号的最后一个流量池；如需移除，请删除整个云账号")
		return
	}
	if err = s.store.SoftDeletePool(r.Context(), pool.ID); err != nil {
		writeError(w, r, http.StatusInternalServerError, "delete_failed", "删除流量池失败")
		return
	}
	s.audit(r, "admin", "pool_deleted", "pool", pool.ID, "删除流量池 "+pool.Name+" 及其下实例，停止监控与控制")
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) updatePool(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "流量池 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	pool, err := s.store.GetPool(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	var req struct {
		Name        *string  `json:"name"`
		QuotaGB     *float64 `json:"quota_gb"`
		WarningGB   *float64 `json:"warning_gb"`
		StopGB      *float64 `json:"stop_gb"`
		GuardMode   *string  `json:"guard_mode"`
		AutoRecover *bool    `json:"auto_recover"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	if req.Name != nil {
		pool.Name = strings.TrimSpace(*req.Name)
		if pool.Name == "" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "流量池名称不能为空")
			return
		}
		if tooLong(pool.Name, maxLabelLength) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "流量池名称不能超过 100 个字符")
			return
		}
	}
	if req.QuotaGB != nil {
		pool.QuotaGB = *req.QuotaGB
	}
	if req.WarningGB != nil {
		pool.WarningGB = *req.WarningGB
	}
	if req.StopGB != nil {
		pool.StopGB = *req.StopGB
	}
	if err = validatePoolThresholds(pool.QuotaGB, pool.WarningGB, pool.StopGB); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_thresholds", err.Error())
		return
	}
	if req.GuardMode != nil {
		mode := *req.GuardMode
		if mode != domain.GuardModeStop && mode != domain.GuardModeNotifyOnly && mode != domain.GuardModeOff {
			writeError(w, r, http.StatusBadRequest, "invalid_guard_mode", "保护模式无效")
			return
		}
		pool.GuardMode = mode
	}
	if req.AutoRecover != nil {
		pool.AutoRecover = *req.AutoRecover
	}
	if err = s.store.UpdatePool(r.Context(), pool); err != nil {
		writeError(w, r, http.StatusInternalServerError, "update_failed", "更新流量池失败")
		return
	}
	_ = s.engine.ResolveLatchAfterConfig(r.Context(), pool.ID)
	// Re-evaluate immediately with the new thresholds/mode instead of waiting
	// for the next polling interval.
	_, _ = s.engine.EnqueuePoolRecheck(r.Context(), pool.ID)
	s.audit(r, "admin", "pool_updated", "pool", pool.ID, fmt.Sprintf("更新流量池 %s：额度 %.2fGB，预警 %.2fGB，停机 %.2fGB，保护 %s", pool.Name, pool.QuotaGB, pool.WarningGB, pool.StopGB, pool.GuardMode))
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) refreshPool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "流量池 ID 无效")
		return
	}
	job, err := s.engine.EnqueuePoolRefresh(r.Context(), id)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusInternalServerError, "enqueue_failed", "创建刷新任务失败")
		}
		return
	}
	s.audit(r, "admin", "refresh_pool", "pool", id, "请求刷新流量池")
	writeJSON(w, r, http.StatusAccepted, job)
}

func (s *Server) guardAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "流量池 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	op := r.PathValue("op")
	pool, err := s.store.GetPool(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	switch op {
	case "pause":
		pool.GuardPaused = true
		if err = s.store.UpdatePool(r.Context(), pool); err != nil {
			writeError(w, r, http.StatusInternalServerError, "update_failed", "暂停保护失败")
			return
		}
		s.addSystemEvent(r.Context(), "guard_paused", "info", "已暂停流量保护", fmt.Sprintf("管理员暂停了流量池 %s 的流量保护评估；已有熔断锁存仍保持。", pool.Name), pool.ID)
		s.audit(r, "admin", "guard_paused", "pool", pool.ID, "暂停流量保护: "+pool.Name)
		writeJSON(w, r, http.StatusOK, map[string]any{"success": true, "guard_paused": true})
	case "resume":
		pool.GuardPaused = false
		if err = s.store.UpdatePool(r.Context(), pool); err != nil {
			writeError(w, r, http.StatusInternalServerError, "update_failed", "恢复保护失败")
			return
		}
		s.addSystemEvent(r.Context(), "guard_resumed", "info", "已恢复流量保护", fmt.Sprintf("管理员恢复了流量池 %s 的流量保护评估。", pool.Name), pool.ID)
		s.audit(r, "admin", "guard_resumed", "pool", pool.ID, "恢复流量保护: "+pool.Name)
		// Evaluate immediately instead of waiting for the next polling interval;
		// the pool may have crossed the stop line while evaluation was paused.
		_, _ = s.engine.EnqueuePoolRecheck(r.Context(), pool.ID)
		writeJSON(w, r, http.StatusOK, map[string]any{"success": true, "guard_paused": false})
	case "reset":
		var req struct {
			OverrideMonth bool `json:"override_month"`
		}
		if err = decodeOptionalJSON(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
			return
		}
		rt, _, _ := s.store.GetPoolRuntime(r.Context(), pool.ID)
		// Latch state is always shown for the current calendar billing month;
		// rt.BillingMonth may still point to an older month before a fresh sample.
		month := time.Now().In(domain.BillingZone).Format("2006-01")
		latch, has, _ := s.store.GetLatch(r.Context(), pool.ID, month)
		if !has || latch.State != domain.LatchActive {
			writeError(w, r, http.StatusConflict, "no_active_latch", "当前没有生效的熔断锁存")
			return
		}
		stillOver := rt.UsedGB >= pool.StopGB
		if stillOver && !req.OverrideMonth {
			writeError(w, r, http.StatusConflict, "still_over_threshold", "当前用量仍高于停机线：请提高额度/停机线，或选择“本月临时放行”")
			return
		}
		state := domain.LatchResolved
		by := "admin_reset"
		title := "熔断锁存已解除"
		msg := fmt.Sprintf("管理员解除了流量池 %s 的熔断锁存。已停机的实例不会自动开机。", pool.Name)
		if stillOver {
			state = domain.LatchOverridden
			by = "admin_override"
			title = "本月已临时放行"
			msg = fmt.Sprintf("管理员对流量池 %s 选择了本月临时放行：本账期剩余时间不再自动熔断，重新布防后恢复。", pool.Name)
		}
		if err = s.store.SetLatchState(r.Context(), pool.ID, month, state, by); err != nil {
			writeError(w, r, http.StatusInternalServerError, "update_failed", "解除熔断失败")
			return
		}
		s.addSystemEvent(r.Context(), "guard_reset", "warning", title, msg, pool.ID)
		s.audit(r, "admin", "guard_reset", "pool", pool.ID, fmt.Sprintf("解除熔断 %s（%s）", pool.Name, by))
		writeJSON(w, r, http.StatusOK, map[string]any{"success": true, "state": state})
	case "rearm":
		month := time.Now().In(domain.BillingZone).Format("2006-01")
		latch, has, _ := s.store.GetLatch(r.Context(), pool.ID, month)
		if !has || latch.State != domain.LatchOverridden {
			writeError(w, r, http.StatusConflict, "no_active_override", "当前没有可重新布防的临时放行")
			return
		}
		if err = s.store.SetLatchState(r.Context(), pool.ID, month, domain.LatchResolved, "admin_rearm"); err != nil {
			writeError(w, r, http.StatusInternalServerError, "update_failed", "重新布防失败")
			return
		}
		s.addSystemEvent(r.Context(), "guard_rearmed", "warning", "已重新布防流量保护", fmt.Sprintf("管理员对流量池 %s 重新布防，若仍高于停机线将在下次评估时再次熔断。", pool.Name), pool.ID)
		s.audit(r, "admin", "guard_rearm", "pool", pool.ID, "重新布防流量保护: "+pool.Name)
		// Always queue a fresh evaluation so a re-latch happens promptly even if
		// a monitor job was already in flight when the override was cleared.
		_, _ = s.engine.EnqueuePoolRecheck(r.Context(), pool.ID)
		writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
	default:
		writeError(w, r, http.StatusNotFound, "not_found", "未知的保护操作")
	}
}

// ---------- instances ----------

func (s *Server) addInstance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	poolID, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "流量池 ID 无效")
		return
	}
	pool, err := s.store.GetPool(r.Context(), poolID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	var req struct {
		RegionID         string `json:"region_id"`
		InstanceID       string `json:"instance_id"`
		Name             string `json:"name"`
		PublicAlias      string `json:"public_alias"`
		StopMode         string `json:"stop_mode"`
		GuardAutoStop    *bool  `json:"guard_auto_stop"`
		KeepAliveEnabled *bool  `json:"keepalive_enabled"`
		ScheduleEnabled  *bool  `json:"schedule_enabled"`
		ScheduleMode     string `json:"schedule_mode"`
		StartTime        string `json:"start_time"`
		StopTime         string `json:"stop_time"`
		StartCron        string `json:"start_cron"`
		StopCron         string `json:"stop_cron"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	req.RegionID = strings.TrimSpace(req.RegionID)
	req.InstanceID = strings.TrimSpace(req.InstanceID)
	if req.RegionID == "" || req.InstanceID == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "地域和实例 ID 不能为空")
		return
	}
	if !aliyun.ValidRegion(req.RegionID) {
		writeError(w, r, http.StatusBadRequest, "invalid_region", "地域 ID 格式无效")
		return
	}
	if len(req.InstanceID) > 128 || strings.ContainsAny(req.InstanceID, " \t\r\n") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "实例 ID 格式无效")
		return
	}
	if aliyun.TrafficClass(req.RegionID) != pool.Scope {
		writeError(w, r, http.StatusBadRequest, "scope_mismatch", "该实例地域属于另一个 CDT 流量池，请添加到对应的流量池")
		return
	}
	acc, err := s.store.GetAccount(r.Context(), pool.AccountID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "云账号不存在")
		return
	}
	infos, err := s.engine.VerifyInstances(r.Context(), acc.SiteType, acc.AccessKeyID, acc.AccessKeySecret, req.RegionID, []string{req.InstanceID})
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusBadGateway, "aliyun_error", err.Error())
		}
		return
	}
	var matched *aliyun.InstanceInfo
	for i := range infos {
		if infos[i].InstanceID == req.InstanceID {
			matched = &infos[i]
			break
		}
	}
	if matched == nil {
		writeError(w, r, http.StatusNotFound, "instance_not_found", "阿里云未找到该实例")
		return
	}
	info := *matched
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = info.Name
	}
	if tooLong(name, maxLabelLength) {
		name = truncateLabel(name, maxLabelLength)
	}
	if tooLong(strings.TrimSpace(req.PublicAlias), maxLabelLength) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "实例名称或公开别名不能超过 100 个字符")
		return
	}
	autoStop := true
	if req.GuardAutoStop != nil {
		autoStop = *req.GuardAutoStop
	}
	if autoStop && !info.CDTEligible {
		writeError(w, r, http.StatusUnprocessableEntity, "cdt_not_eligible", "该实例不适用 CDT 流量保护: "+info.EligibilityReason)
		return
	}
	inst := domain.Instance{
		PoolID: pool.ID, RegionID: req.RegionID, InstanceID: req.InstanceID, Name: name, PublicAlias: strings.TrimSpace(req.PublicAlias),
		StopMode: validStopMode(req.StopMode), GuardAutoStop: autoStop,
		KeepAliveEnabled: req.KeepAliveEnabled != nil && *req.KeepAliveEnabled,
		ScheduleEnabled:  req.ScheduleEnabled != nil && *req.ScheduleEnabled,
		ScheduleMode:     strings.TrimSpace(req.ScheduleMode), StartTime: strings.TrimSpace(req.StartTime), StopTime: strings.TrimSpace(req.StopTime),
		StartCron: strings.TrimSpace(req.StartCron), StopCron: strings.TrimSpace(req.StopCron),
	}
	if inst.ScheduleMode == "" {
		inst.ScheduleMode = domain.ScheduleSimple
	}
	if err = engine.ValidateSchedule(inst); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_schedule", err.Error())
		return
	}

	// Re-check mutable state under resourceMu only for the short DB transaction;
	// the slow Aliyun verification above deliberately runs outside this lock.
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	pool, err = s.store.GetPool(r.Context(), poolID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "流量池不存在")
		return
	}
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
		return
	}
	if settings.PanelMode == domain.PanelSingle {
		existing, listErr := s.store.ListInstances(r.Context())
		if listErr != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "读取实例失败")
			return
		}
		if len(existing) > 0 {
			writeError(w, r, http.StatusConflict, "single_mode_violation", "单机模式只能有 1 个实例，请先切换到多机模式")
			return
		}
	}
	created, err := s.store.CreateInstance(r.Context(), inst)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, r, http.StatusConflict, "instance_exists", "该实例已绑定到此流量池")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "instance_create_failed", "添加实例失败")
		return
	}
	now := time.Now().UTC()
	_ = s.store.SaveInstanceRuntime(r.Context(), domain.InstanceRuntime{
		InstanceID: created.ID, Status: info.Status, PublicIP: info.PublicIP, PublicIPv6: info.PublicIPv6, IPUpdatedAt: &now,
		InstanceType: info.InstanceType, ChargeType: info.ChargeType, InternetChargeType: info.InternetChargeType,
		NetworkType: info.NetworkType, CDTEligible: info.CDTEligible, EligibilityReason: info.EligibilityReason, StatusUpdatedAt: &now,
	})
	s.audit(r, "admin", "instance_created", "instance", created.ID, fmt.Sprintf("向流量池 %s 添加实例 %s (%s)", pool.Name, created.Name, req.InstanceID))
	_, _ = s.engine.EnqueuePoolRefresh(r.Context(), pool.ID)
	writeJSON(w, r, http.StatusCreated, map[string]any{"success": true, "id": created.ID})
}

func (s *Server) updateInstance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "实例 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	inst, err := s.store.GetInstance(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
		return
	}
	var req struct {
		Name             *string `json:"name"`
		PublicAlias      *string `json:"public_alias"`
		DisplayOrder     *int    `json:"display_order"`
		StopMode         *string `json:"stop_mode"`
		GuardAutoStop    *bool   `json:"guard_auto_stop"`
		KeepAliveEnabled *bool   `json:"keepalive_enabled"`
		ScheduleEnabled  *bool   `json:"schedule_enabled"`
		ScheduleMode     *string `json:"schedule_mode"`
		StartTime        *string `json:"start_time"`
		StopTime         *string `json:"stop_time"`
		StartCron        *string `json:"start_cron"`
		StopCron         *string `json:"stop_cron"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误: "+err.Error())
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "实例名称不能为空")
			return
		}
		if tooLong(name, maxLabelLength) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "实例名称不能超过 100 个字符")
			return
		}
		inst.Name = name
	}
	if req.PublicAlias != nil {
		inst.PublicAlias = strings.TrimSpace(*req.PublicAlias)
		if tooLong(inst.PublicAlias, maxLabelLength) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "公开别名不能超过 100 个字符")
			return
		}
	}
	if req.DisplayOrder != nil {
		inst.DisplayOrder = *req.DisplayOrder
	}
	if req.StopMode != nil {
		if *req.StopMode != domain.StopModeCharging && *req.StopMode != domain.StopModeStopCharging {
			writeError(w, r, http.StatusBadRequest, "invalid_stop_mode", "停机模式无效")
			return
		}
		inst.StopMode = *req.StopMode
	}
	if req.GuardAutoStop != nil {
		if *req.GuardAutoStop {
			rt, _, _ := s.store.GetInstanceRuntime(r.Context(), id)
			if !rt.CDTEligible {
				writeError(w, r, http.StatusUnprocessableEntity, "cdt_not_eligible", "该实例不适用 CDT 流量保护，不能开启熔断自动关机")
				return
			}
		}
		inst.GuardAutoStop = *req.GuardAutoStop
	}
	if req.KeepAliveEnabled != nil {
		inst.KeepAliveEnabled = *req.KeepAliveEnabled
	}
	if req.ScheduleEnabled != nil {
		inst.ScheduleEnabled = *req.ScheduleEnabled
	}
	if req.ScheduleMode != nil {
		if *req.ScheduleMode != domain.ScheduleSimple && *req.ScheduleMode != domain.ScheduleAdvanced {
			writeError(w, r, http.StatusBadRequest, "invalid_schedule", "计划模式无效")
			return
		}
		inst.ScheduleMode = *req.ScheduleMode
	}
	if req.StartTime != nil {
		inst.StartTime = strings.TrimSpace(*req.StartTime)
	}
	if req.StopTime != nil {
		inst.StopTime = strings.TrimSpace(*req.StopTime)
	}
	if req.StartCron != nil {
		inst.StartCron = strings.TrimSpace(*req.StartCron)
	}
	if req.StopCron != nil {
		inst.StopCron = strings.TrimSpace(*req.StopCron)
	}
	if err = engine.ValidateSchedule(inst); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_schedule", err.Error())
		return
	}
	patch := store.InstancePatch{}
	if req.Name != nil {
		v := inst.Name
		patch.Name = &v
	}
	if req.PublicAlias != nil {
		v := inst.PublicAlias
		patch.PublicAlias = &v
	}
	if req.DisplayOrder != nil {
		v := inst.DisplayOrder
		patch.DisplayOrder = &v
	}
	if req.StopMode != nil {
		v := inst.StopMode
		patch.StopMode = &v
	}
	if req.GuardAutoStop != nil {
		v := inst.GuardAutoStop
		patch.GuardAutoStop = &v
	}
	if req.KeepAliveEnabled != nil {
		v := inst.KeepAliveEnabled
		patch.KeepAliveEnabled = &v
	}
	if req.ScheduleEnabled != nil {
		v := inst.ScheduleEnabled
		patch.ScheduleEnabled = &v
	}
	if req.ScheduleMode != nil {
		v := inst.ScheduleMode
		patch.ScheduleMode = &v
	}
	if req.StartTime != nil {
		v := inst.StartTime
		patch.StartTime = &v
	}
	if req.StopTime != nil {
		v := inst.StopTime
		patch.StopTime = &v
	}
	if req.StartCron != nil {
		v := inst.StartCron
		patch.StartCron = &v
	}
	if req.StopCron != nil {
		v := inst.StopCron
		patch.StopCron = &v
	}
	if err = s.store.UpdateInstancePatch(r.Context(), inst.ID, patch); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "update_failed", "更新实例失败")
		return
	}
	if !inst.KeepAliveEnabled {
		_ = s.store.UpdateKeepAliveState(r.Context(), inst.ID, 0, nil)
	}
	s.audit(r, "admin", "instance_updated", "instance", inst.ID, "更新实例设置: "+inst.Name)
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) deleteInstance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "实例 ID 无效")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	inst, err := s.store.GetInstance(r.Context(), id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
		return
	}
	if err = s.store.SoftDeleteInstance(r.Context(), id); err != nil {
		writeError(w, r, http.StatusInternalServerError, "delete_failed", "删除实例失败")
		return
	}
	s.audit(r, "admin", "instance_deleted", "instance", id, "删除实例 "+inst.Name+"（仅移除面板管理，不影响云上实例）")
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) instanceAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := pathID(r)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "实例 ID 无效")
		return
	}
	action := strings.ToLower(r.PathValue("action"))
	if action == "refresh" {
		inst, err := s.store.GetInstance(r.Context(), id)
		if err != nil {
			writeError(w, r, http.StatusNotFound, "not_found", "实例不存在")
			return
		}
		job, err := s.engine.EnqueuePoolRefresh(r.Context(), inst.PoolID)
		if err != nil {
			if !mapActionError(w, r, err) {
				writeError(w, r, http.StatusInternalServerError, "enqueue_failed", "创建刷新任务失败")
			}
			return
		}
		s.audit(r, "admin", "refresh_instance", "instance", id, "请求刷新实例: "+inst.Name)
		writeJSON(w, r, http.StatusAccepted, job)
		return
	}
	if action != domain.ActionStart && action != domain.ActionStop {
		writeError(w, r, http.StatusNotFound, "invalid_action", "不支持的动作")
		return
	}
	var req struct {
		AllowStale bool `json:"allow_stale"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	job, err := s.engine.EnqueueInstanceAction(r.Context(), id, action, req.AllowStale)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusInternalServerError, "enqueue_failed", "创建动作任务失败")
		}
		return
	}
	inst, _ := s.store.GetInstance(r.Context(), id)
	s.audit(r, "admin", "instance_action", "instance", id, fmt.Sprintf("请求%s实例: %s", map[string]string{domain.ActionStart: "开机", domain.ActionStop: "关机"}[action], inst.Name))
	writeJSON(w, r, http.StatusAccepted, job)
}

func (s *Server) createBatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req engine.BatchRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误: "+err.Error())
		return
	}
	job, err := s.engine.EnqueueBatch(r.Context(), req)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusInternalServerError, "enqueue_failed", "创建批量任务失败")
		}
		return
	}
	s.audit(r, "admin", "batch_action", "batch", 0, fmt.Sprintf("批量操作 %s，共 %d 个实例", req.Action, len(req.InstanceIDs)))
	writeJSON(w, r, http.StatusAccepted, job)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	job, err := s.store.GetJob(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	writeJSON(w, r, http.StatusOK, job)
}

// ---------- billing / events ----------

func (s *Server) billing(w http.ResponseWriter, r *http.Request) {
	data, err := s.store.BuildBillingView(r.Context(), time.Now())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "billing_failed", "读取账单失败")
		return
	}
	writeJSONConditional(w, r, "private, no-cache", data)
}

func (s *Server) refreshBilling(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		AccountID int64 `json:"account_id"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	if req.AccountID < 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "账号 ID 无效")
		return
	}
	jobs, err := s.engine.EnqueueBillingRefresh(r.Context(), req.AccountID)
	if err != nil {
		if !mapActionError(w, r, err) {
			writeError(w, r, http.StatusInternalServerError, "enqueue_failed", "创建账单刷新任务失败")
		}
		return
	}
	s.audit(r, "admin", "billing_refresh", "billing", req.AccountID, fmt.Sprintf("请求刷新账单，加入 %d 个任务", len(jobs)))
	writeJSON(w, r, http.StatusAccepted, map[string]any{"jobs": jobs})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	poolID, err := queryOptionalID(r, "pool_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "pool_id 参数无效")
		return
	}
	instanceID, err := queryOptionalID(r, "instance_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "instance_id 参数无效")
		return
	}
	items, err := s.store.ListEventsFiltered(r.Context(), queryLimit(r, 100, 500), poolID, instanceID)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "events_failed", "读取事件失败")
		return
	}
	if items == nil {
		items = []domain.Event{}
	}
	writeJSONConditional(w, r, "private, no-cache", map[string]any{"events": items})
}

func (s *Server) auditLogs(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAuditLogs(r.Context(), queryLimit(r, 100, 500))
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "audit_failed", "读取审计日志失败")
		return
	}
	if items == nil {
		items = []domain.AuditLog{}
	}
	writeJSONConditional(w, r, "private, no-cache", map[string]any{"logs": items})
}

func (s *Server) addSystemEvent(ctx context.Context, typ, severity, title, message string, poolID int64) {
	_, _ = s.store.AddEvent(ctx, domain.Event{Type: typ, Severity: severity, Title: title, Message: message, PoolID: poolID})
}

// ---------- helpers ----------

func queryOptionalID(r *http.Request, key string) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}

func decodeOptionalJSON(r *http.Request, target any) error {
	raw, err := readLimitedBody(r)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

func mapActionError(w http.ResponseWriter, r *http.Request, err error) bool {
	var aerr *engine.ActionError
	if !errors.As(err, &aerr) {
		return false
	}
	status := http.StatusBadRequest
	switch aerr.Code {
	case "not_found":
		status = http.StatusNotFound
	case "guard_latched", "data_stale_confirmation_required", "instance_transitioning", "instance_action_pending", "already_running", "batch_in_progress", "still_over_threshold", "no_active_latch", "no_active_override", "single_mode_violation", "mode_switch_conflict", "account_exists", "instance_exists", "pool_exists", "last_pool":
		status = http.StatusConflict
	case "cdt_not_eligible":
		status = http.StatusUnprocessableEntity
	case "aliyun_error":
		status = http.StatusBadGateway
	}
	writeError(w, r, status, aerr.Code, aerr.Message)
	return true
}
