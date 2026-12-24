package httpapi

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"cdtguard/internal/domain"
	"cdtguard/internal/engine"
	"cdtguard/internal/security"
	"cdtguard/internal/store"
)

func passwordPolicyError(password, subject string) string {
	length := utf8.RuneCountInString(password)
	if length < security.MinPasswordLength || length > security.MaxPasswordLength {
		return fmt.Sprintf("%s长度需为 %d～%d 个字符", subject, security.MinPasswordLength, security.MaxPasswordLength)
	}
	return ""
}

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	initialized, err := s.store.IsInitialized(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取系统状态失败")
		return
	}
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取系统设置失败")
		return
	}
	info := domain.BootstrapInfo{Initialized: initialized, PublicEnabled: settings.PublicEnabled, PanelMode: settings.PanelMode}
	if !initialized {
		info.PublicEnabled = false
		if s.cfg.InitialMode == domain.PanelSingle || s.cfg.InitialMode == domain.PanelMulti {
			info.PanelMode = s.cfg.InitialMode
		}
	}
	writeJSON(w, r, http.StatusOK, info)
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowRate("setup:"+s.clientIP(r), 10, time.Minute) {
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "请求过于频繁，请稍后再试")
		return
	}
	initialized, err := s.store.IsInitialized(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取系统状态失败")
		return
	}
	if initialized {
		writeError(w, r, http.StatusConflict, "already_initialized", "系统已经初始化")
		return
	}
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
		Mode     string `json:"mode"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	req.Mode = strings.TrimSpace(req.Mode)
	if req.Mode != domain.PanelSingle && req.Mode != domain.PanelMulti {
		writeError(w, r, http.StatusBadRequest, "invalid_mode", "模式必须为 single 或 multi")
		return
	}
	if msg := passwordPolicyError(req.Password, "管理员密码"); msg != "" {
		writeError(w, r, http.StatusBadRequest, "invalid_password", msg)
		return
	}
	storedHash, err := s.store.SetupTokenHash(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取初始化令牌失败")
		return
	}
	providedHash := security.TokenHash(strings.TrimSpace(req.Token))
	if storedHash == "" || subtle.ConstantTimeCompare([]byte(storedHash), []byte(providedHash)) != 1 {
		writeError(w, r, http.StatusUnauthorized, "setup_token_invalid", "初始化令牌无效")
		return
	}
	cfg := domain.DefaultSettings()
	cfg.PanelMode = req.Mode
	if err = s.store.Initialize(r.Context(), req.Password, cfg); err != nil {
		if errors.Is(err, store.ErrAlreadyInitialized) {
			writeError(w, r, http.StatusConflict, "already_initialized", "系统已经初始化")
			return
		}
		writeError(w, r, http.StatusBadRequest, "setup_failed", "初始化失败: "+err.Error())
		return
	}
	csrf, err := s.issueSession(w, r, "")
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "session_failed", "创建会话失败")
		return
	}
	s.audit(r, "admin", "setup", "system", 0, "系统初始化完成，模式: "+req.Mode)
	writeJSON(w, r, http.StatusCreated, map[string]any{"success": true, "csrf_token": csrf})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ip := s.clientIP(r)
	if !s.allowRate("login:"+ip, 15, 15*time.Minute) {
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "登录尝试过于频繁，请稍后再试")
		return
	}
	initialized, err := s.store.IsInitialized(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "读取系统状态失败")
		return
	}
	if !initialized {
		writeError(w, r, http.StatusConflict, "not_initialized", "系统尚未初始化")
		return
	}
	if s.loginLocked(ip) {
		writeError(w, r, http.StatusTooManyRequests, "login_locked", "登录失败次数过多，请 15 分钟后再试")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	passHash, valid, err := s.store.VerifyAdminPasswordHash(r.Context(), req.Password)
	if err != nil || !valid {
		s.recordLoginFailure(ip)
		s.audit(r, "anonymous", "login_failed", "admin", 0, "管理员登录失败")
		writeError(w, r, http.StatusUnauthorized, "invalid_credentials", "密码错误")
		return
	}
	csrf, err := s.issueSession(w, r, passHash)
	if err != nil {
		if errors.Is(err, errPasswordChanged) {
			s.recordLoginFailure(ip)
			writeError(w, r, http.StatusUnauthorized, "invalid_credentials", "密码已变更，请重新登录")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "session_failed", "创建会话失败")
		return
	}
	s.clearLoginFailures(ip)
	s.audit(r, "admin", "login", "admin", 0, "管理员登录成功")
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true, "csrf_token": csrf})
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, _, ok := s.currentSession(r)
	writeJSON(w, r, http.StatusOK, map[string]any{"authenticated": ok})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hash, _ := r.Context().Value(sessionHashKey).(string)
	if hash != "" {
		_ = s.store.DeleteSession(r.Context(), hash)
	}
	s.clearAuthCookies(w, r)
	s.audit(r, "admin", "logout", "admin", 0, "管理员退出登录")
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func (s *Server) updatePassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	valid, err := s.store.VerifyAdminPassword(r.Context(), req.CurrentPassword)
	if err != nil || !valid {
		writeError(w, r, http.StatusUnauthorized, "invalid_credentials", "当前密码错误")
		return
	}
	if msg := passwordPolicyError(req.NewPassword, "新密码"); msg != "" {
		writeError(w, r, http.StatusBadRequest, "invalid_password", msg)
		return
	}
	hash, _ := r.Context().Value(sessionHashKey).(string)
	if err = s.store.UpdateAdminPassword(r.Context(), req.NewPassword, hash); err != nil {
		writeError(w, r, http.StatusInternalServerError, "password_update_failed", "修改密码失败")
		return
	}
	s.audit(r, "admin", "password_changed", "admin", 0, "管理员修改了密码，其他会话已失效")
	writeJSON(w, r, http.StatusOK, map[string]any{"success": true})
}

func scrubSettings(in domain.Settings) domain.Settings {
	out := in
	out.Notifications.Email.PasswordConfigured = in.Notifications.Email.Password != ""
	out.Notifications.Email.Password = ""
	out.Notifications.Telegram.TokenConfigured = in.Notifications.Telegram.Token != ""
	out.Notifications.Telegram.Token = ""
	out.Notifications.Webhook.SecretConfigured = in.Notifications.Webhook.Secret != ""
	out.Notifications.Webhook.Secret = ""
	return out
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
		return
	}
	writeJSON(w, r, http.StatusOK, scrubSettings(settings))
}

func normalizeNotificationConfig(cfg *domain.NotificationConfig) {
	cfg.Email.Host = strings.TrimSpace(cfg.Email.Host)
	cfg.Email.Username = strings.TrimSpace(cfg.Email.Username)
	cfg.Email.To = strings.TrimSpace(cfg.Email.To)
	cfg.Email.Security = strings.ToLower(strings.TrimSpace(cfg.Email.Security))
	cfg.Telegram.Token = strings.TrimSpace(cfg.Telegram.Token)
	cfg.Telegram.ChatID = strings.TrimSpace(cfg.Telegram.ChatID)
	cfg.Telegram.BaseURL = strings.TrimSpace(cfg.Telegram.BaseURL)
	cfg.Telegram.ProxyURL = strings.TrimSpace(cfg.Telegram.ProxyURL)
	cfg.Webhook.URL = strings.TrimSpace(cfg.Webhook.URL)
}

func validateNotificationConfig(cfg domain.NotificationConfig) error {
	email := cfg.Email
	// Header-injection guard applies whenever the fields are present, even when
	// the channel is currently disabled.
	if strings.ContainsAny(email.Host+email.Username+email.To, "\r\n") {
		return errors.New("SMTP 字段不能包含换行符")
	}
	if email.Port != 0 && (email.Port < 1 || email.Port > 65535) {
		return errors.New("SMTP 端口必须在 1～65535 之间")
	}
	if email.Security != "" && !strings.EqualFold(email.Security, "ssl") && !strings.EqualFold(email.Security, "tls") && !strings.EqualFold(email.Security, "starttls") && !strings.EqualFold(email.Security, "none") {
		return errors.New("SMTP 加密方式仅支持 ssl/tls/starttls/none")
	}
	if email.Enabled {
		if strings.TrimSpace(email.Host) == "" || email.Port < 1 || email.Port > 65535 || strings.TrimSpace(email.Username) == "" || strings.TrimSpace(email.To) == "" {
			return errors.New("SMTP 服务器、端口、用户名和收件人不能为空")
		}
	}
	if strings.ContainsAny(cfg.Telegram.Token+cfg.Telegram.ChatID, "\r\n") {
		return errors.New("Telegram 字段不能包含换行符")
	}
	if tg := cfg.Telegram; tg.Enabled {
		if strings.TrimSpace(tg.Token) == "" || strings.TrimSpace(tg.ChatID) == "" {
			return errors.New("Telegram Bot Token 和 Chat ID 不能为空")
		}
	}
	if tg := cfg.Telegram; strings.TrimSpace(tg.BaseURL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(tg.BaseURL))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("Telegram API 地址无效")
		}
	}
	if tg := cfg.Telegram; strings.TrimSpace(tg.ProxyURL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(tg.ProxyURL))
		if err != nil || parsed.Host == "" {
			return errors.New("Telegram 代理地址无效")
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return errors.New("Telegram 代理仅支持 http/https/socks5")
		}
	}
	if wh := cfg.Webhook; wh.Enabled || strings.TrimSpace(wh.URL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(wh.URL))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("Webhook 地址无效")
		}
	}
	return nil
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Serialize the read-modify-write with switchMode and other resource
	// mutations so panel_mode / pool flags cannot be lost to a stale copy.
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	current, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
		return
	}
	var req struct {
		Timezone          string                    `json:"timezone"`
		PublicEnabled     bool                      `json:"public_enabled"`
		PublicShowHistory bool                      `json:"public_show_history"`
		GuardIntervalSec  int                       `json:"guard_interval_sec"`
		BillingEnabled    bool                      `json:"billing_enabled"`
		Notifications     domain.NotificationConfig `json:"notifications"`
	}
	if err = decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误: "+err.Error())
		return
	}
	req.Timezone = strings.TrimSpace(req.Timezone)
	if req.Timezone == "" {
		req.Timezone = "Asia/Shanghai"
	}
	if _, err = time.LoadLocation(req.Timezone); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_timezone", "时区无效")
		return
	}
	if req.GuardIntervalSec < 60 || req.GuardIntervalSec > 1800 {
		writeError(w, r, http.StatusBadRequest, "invalid_interval", "流量轮询间隔必须在 60～1800 秒之间")
		return
	}
	next := current
	next.Timezone = req.Timezone
	next.PublicEnabled = req.PublicEnabled
	next.PublicShowHistory = req.PublicShowHistory
	next.GuardIntervalSec = req.GuardIntervalSec
	next.BillingEnabled = req.BillingEnabled
	next.Notifications = req.Notifications
	normalizeNotificationConfig(&next.Notifications)
	// Blank secrets mean "keep existing".
	if next.Notifications.Email.Password == "" {
		next.Notifications.Email.Password = current.Notifications.Email.Password
	}
	if next.Notifications.Telegram.Token == "" {
		next.Notifications.Telegram.Token = current.Notifications.Telegram.Token
	}
	if next.Notifications.Telegram.BaseURL == "" {
		next.Notifications.Telegram.BaseURL = "https://api.telegram.org"
	}
	if next.Notifications.Webhook.Secret == "" {
		next.Notifications.Webhook.Secret = current.Notifications.Webhook.Secret
	}
	if err = validateNotificationConfig(next.Notifications); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_settings", err.Error())
		return
	}
	if err = s.store.SaveSettings(r.Context(), next); err != nil {
		writeError(w, r, http.StatusInternalServerError, "save_failed", "保存设置失败")
		return
	}
	s.audit(r, "admin", "settings_updated", "settings", 0, "更新系统设置（公开访问："+map[bool]string{true: "开启", false: "关闭"}[next.PublicEnabled]+"）")
	writeJSON(w, r, http.StatusOK, scrubSettings(next))
}

func (s *Server) switchMode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Mode string `json:"mode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	if req.Mode != domain.PanelSingle && req.Mode != domain.PanelMulti {
		writeError(w, r, http.StatusBadRequest, "invalid_mode", "模式必须为 single 或 multi")
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "settings_failed", "读取设置失败")
		return
	}
	if req.Mode == domain.PanelSingle {
		pools, instances, countErr := s.store.CountActiveInstances(r.Context())
		if countErr != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "读取配置失败")
			return
		}
		if pools != 1 || instances != 1 {
			writeError(w, r, http.StatusConflict, "mode_switch_conflict", "切换为单机模式需要恰好 1 个流量池和 1 个实例，请先删除多余配置")
			return
		}
	}
	settings.PanelMode = req.Mode
	if err = s.store.SaveSettings(r.Context(), settings); err != nil {
		writeError(w, r, http.StatusInternalServerError, "save_failed", "保存模式失败")
		return
	}
	s.audit(r, "admin", "mode_switched", "system", 0, "切换面板模式为 "+req.Mode)
	writeJSON(w, r, http.StatusOK, map[string]any{"panel_mode": req.Mode})
}

func (s *Server) schedulePreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Expression string `json:"expression"`
		Timezone   string `json:"timezone"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "请求格式错误")
		return
	}
	req.Timezone = strings.TrimSpace(req.Timezone)
	if req.Timezone == "" {
		if settings, err := s.store.GetSettings(r.Context()); err == nil {
			req.Timezone = settings.Timezone
		}
	}
	occurrences, err := s.engine.PreviewCron(strings.TrimSpace(req.Expression), req.Timezone, time.Now(), 5)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_cron", "Cron 表达式无效: "+err.Error())
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"occurrences": occurrences})
}

func (s *Server) testNotification(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	channel := r.PathValue("channel")
	job, err := s.engine.EnqueueTestNotification(r.Context(), channel)
	if err != nil {
		var aerr *engine.ActionError
		if errors.As(err, &aerr) {
			writeError(w, r, http.StatusBadRequest, aerr.Code, aerr.Message)
			return
		}
		writeError(w, r, http.StatusInternalServerError, "enqueue_failed", "创建测试任务失败")
		return
	}
	s.audit(r, "admin", "test_notification", "channel", 0, "发送测试通知: "+channel)
	writeJSON(w, r, http.StatusAccepted, job)
}
