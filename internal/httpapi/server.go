package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/engine"
	"cdtguard/internal/security"
	"cdtguard/internal/store"
)

type BuildInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"built_at"`
}

type Config struct {
	TrustedProxies []string
	InitialMode    string
}

type Server struct {
	store    *store.Store
	engine   *engine.Engine
	provider aliyun.Provider
	logger   *slog.Logger
	assets   fs.FS
	cfg      Config
	build    BuildInfo
	handler  http.Handler

	trusted []*net.IPNet

	limitMu        sync.Mutex
	limits         map[string]*rateWindow
	lastLimitSweep time.Time

	loginMu    sync.Mutex
	loginFails map[string][]time.Time

	resourceMu sync.Mutex
}

type rateWindow struct {
	start time.Time
	count int
}

type sessionContextKey string

const sessionHashKey sessionContextKey = "session_hash"

const (
	sessionCookieName = "cg_session"
	csrfCookieName    = "cg_csrf"
	sessionTTL        = 24 * time.Hour
)

func New(st *store.Store, eng *engine.Engine, provider aliyun.Provider, assets fs.FS, logger *slog.Logger, cfg Config, build ...BuildInfo) *Server {
	info := BuildInfo{Version: "dev", Commit: "unknown", BuiltAt: "unknown"}
	if len(build) > 0 {
		info = build[0]
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		store: st, engine: eng, provider: provider, assets: assets, logger: logger, cfg: cfg, build: info,
		limits: make(map[string]*rateWindow), loginFails: make(map[string][]time.Time),
	}
	for _, raw := range cfg.TrustedProxies {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "/") {
			if ip := net.ParseIP(raw); ip != nil {
				if ip.To4() != nil {
					raw += "/32"
				} else {
					raw += "/128"
				}
			}
		}
		_, network, err := net.ParseCIDR(raw)
		if err != nil {
			logger.Warn("ignore invalid trusted proxy", "value", raw, "error", err)
			continue
		}
		s.trusted = append(s.trusted, network)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /api/v1/bootstrap", s.bootstrap)
	mux.HandleFunc("POST /api/v1/setup", s.setup)
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	mux.HandleFunc("GET /api/v1/auth/session", s.sessionInfo)
	mux.HandleFunc("GET /api/public/v1/overview", s.publicOverview)
	mux.HandleFunc("GET /api/public/v1/history", s.publicHistory)

	mux.Handle("POST /api/v1/auth/logout", s.admin(http.HandlerFunc(s.logout)))
	mux.Handle("PUT /api/v1/admin/password", s.admin(http.HandlerFunc(s.updatePassword)))
	mux.Handle("GET /api/v1/overview", s.admin(http.HandlerFunc(s.overview)))
	mux.Handle("GET /api/v1/instances/{id}", s.admin(http.HandlerFunc(s.instanceDetail)))
	mux.Handle("GET /api/v1/instances/{id}/history", s.admin(http.HandlerFunc(s.instanceHistory)))
	mux.Handle("GET /api/v1/instances/{id}/network", s.admin(http.HandlerFunc(s.instanceNetwork)))
	mux.Handle("POST /api/v1/discovery", s.admin(http.HandlerFunc(s.discovery)))
	mux.Handle("POST /api/v1/accounts", s.admin(http.HandlerFunc(s.createAccount)))
	mux.Handle("PATCH /api/v1/accounts/{id}", s.admin(http.HandlerFunc(s.updateAccount)))
	mux.Handle("DELETE /api/v1/accounts/{id}", s.admin(http.HandlerFunc(s.deleteAccount)))
	mux.Handle("POST /api/v1/accounts/{id}/discover", s.admin(http.HandlerFunc(s.discoverAccountInstances)))
	mux.Handle("POST /api/v1/accounts/{id}/pools", s.admin(http.HandlerFunc(s.createPool)))
	mux.Handle("DELETE /api/v1/pools/{id}", s.admin(http.HandlerFunc(s.deletePool)))
	mux.Handle("PATCH /api/v1/pools/{id}", s.admin(http.HandlerFunc(s.updatePool)))
	mux.Handle("POST /api/v1/pools/{id}/refresh", s.admin(http.HandlerFunc(s.refreshPool)))
	mux.Handle("POST /api/v1/pools/{id}/instances", s.admin(http.HandlerFunc(s.addInstance)))
	mux.Handle("POST /api/v1/pools/{id}/guard/{op}", s.admin(http.HandlerFunc(s.guardAction)))
	mux.Handle("PATCH /api/v1/instances/{id}", s.admin(http.HandlerFunc(s.updateInstance)))
	mux.Handle("DELETE /api/v1/instances/{id}", s.admin(http.HandlerFunc(s.deleteInstance)))
	mux.Handle("POST /api/v1/instances/{id}/actions/{action}", s.admin(http.HandlerFunc(s.instanceAction)))
	mux.Handle("POST /api/v1/batches", s.admin(http.HandlerFunc(s.createBatch)))
	mux.Handle("GET /api/v1/jobs/{id}", s.admin(http.HandlerFunc(s.getJob)))
	mux.Handle("GET /api/v1/billing", s.admin(http.HandlerFunc(s.billing)))
	mux.Handle("POST /api/v1/billing/refresh", s.admin(http.HandlerFunc(s.refreshBilling)))
	mux.Handle("GET /api/v1/events", s.admin(http.HandlerFunc(s.events)))
	mux.Handle("GET /api/v1/audit-logs", s.admin(http.HandlerFunc(s.auditLogs)))
	mux.Handle("GET /api/v1/settings", s.admin(http.HandlerFunc(s.getSettings)))
	mux.Handle("PUT /api/v1/settings", s.admin(http.HandlerFunc(s.updateSettings)))
	mux.Handle("POST /api/v1/notifications/test/{channel}", s.admin(http.HandlerFunc(s.testNotification)))
	mux.Handle("POST /api/v1/schedules/preview", s.admin(http.HandlerFunc(s.schedulePreview)))
	mux.Handle("POST /api/v1/system/mode", s.admin(http.HandlerFunc(s.switchMode)))
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "not_found", "接口不存在")
	})
	mux.Handle("/", s.staticHandler())

	s.handler = s.securityHeaders(s.recover(mux))
	return s
}

func (s *Server) Handler() http.Handler { return s.handler }

// ---------- setup token ----------

// EnsureSetupToken returns the plaintext one-time setup token for an
// uninitialized installation, creating it when necessary.
func EnsureSetupToken(ctx context.Context, st *store.Store, dataDir string) (string, error) {
	initialized, err := st.IsInitialized(ctx)
	if err != nil {
		return "", err
	}
	tokenPath := filepath.Join(dataDir, "setup.token")
	if initialized {
		_ = os.Remove(tokenPath)
		return "", nil
	}
	hash, err := st.SetupTokenHash(ctx)
	if err != nil {
		return "", err
	}
	if hash != "" {
		if raw, readErr := os.ReadFile(tokenPath); readErr == nil {
			existing := strings.TrimSpace(string(raw))
			if existing != "" && security.TokenHash(existing) == hash {
				return existing, nil
			}
		}
	}
	return createSetupToken(ctx, st, dataDir)
}

// RotateSetupToken always generates a new setup token. Used by the CLI.
func RotateSetupToken(ctx context.Context, st *store.Store, dataDir string) (string, error) {
	initialized, err := st.IsInitialized(ctx)
	if err != nil {
		return "", err
	}
	if initialized {
		return "", errors.New("system is already initialized; use 'cdt-guard admin reset-password' instead")
	}
	return createSetupToken(ctx, st, dataDir)
}

func createSetupToken(ctx context.Context, st *store.Store, dataDir string) (string, error) {
	token, err := security.NewToken(18)
	if err != nil {
		return "", err
	}
	newHash := security.TokenHash(token)
	tokenPath := filepath.Join(dataDir, "setup.token")
	tmpFile, err := os.CreateTemp(dataDir, ".setup-token-*")
	if err != nil {
		return "", err
	}
	tmp := tmpFile.Name()
	if _, err = tmpFile.WriteString(token + "\n"); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err = tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err = os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	oldHash, err := st.SetupTokenHash(ctx)
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err = st.SetSetupTokenHash(ctx, newHash); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err = os.Rename(tmp, tokenPath); err != nil {
		_ = os.Remove(tmp)
		// Rename failed: restore old DB hash so the token still on disk keeps
		// working instead of leaving an unmatchable hash in settings.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = st.SetSetupTokenHash(rctx, oldHash)
		cancel()
		return "", err
	}
	return token, nil
}

// ---------- HTTP helpers ----------

func writeJSON(w http.ResponseWriter, r *http.Request, status int, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		http.Error(w, `{"error":"internal_error","message":"响应序列化失败"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Vary", "Accept-Encoding")
	if acceptsGzip(r) && len(raw) > 512 {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			gz := gzip.NewWriter(w)
			_, _ = gz.Write(raw)
			_ = gz.Close()
		}
		return
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	// RFC 9110: an explicit gzip entry overrides '*', regardless of order, and
	// parameter names are case-insensitive. Invalid qvalues are unacceptable.
	var gzipQ, starQ *float64
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(header, ",") {
			fields := strings.Split(strings.ToLower(part), ";")
			encoding := strings.TrimSpace(fields[0])
			if encoding == "" {
				continue
			}
			quality := 1.0
			for _, param := range fields[1:] {
				key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || strings.TrimSpace(key) != "q" {
					continue
				}
				parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					quality = 0
				} else {
					quality = parsed
				}
			}
			switch encoding {
			case "gzip":
				q := quality
				gzipQ = &q
			case "*":
				q := quality
				starQ = &q
			}
		}
	}
	if gzipQ != nil {
		return *gzipQ > 0
	}
	if starQ != nil {
		return *starQ > 0
	}
	return false
}

func writeJSONConditional(w http.ResponseWriter, r *http.Request, cacheControl string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "响应序列化失败")
		return
	}
	sum := sha256.Sum256(raw)
	etag := fmt.Sprintf(`W/"%s"`, hex.EncodeToString(sum[:16]))
	w.Header().Set("ETag", etag)
	// Vary must also be present on 304 responses so caches keep encoding
	// variants separate across conditional revalidation.
	w.Header().Set("Vary", "Accept-Encoding")
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if acceptsGzip(r) && len(raw) > 512 {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			gz := gzip.NewWriter(w)
			_, _ = gz.Write(raw)
			_ = gz.Close()
		}
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

func ifNoneMatchMatches(headerValues []string, current string) bool {
	opaque := strings.TrimPrefix(current, "W/")
	for _, header := range headerValues {
		for _, candidate := range strings.Split(header, ",") {
			tag := strings.TrimSpace(candidate)
			if tag == "" {
				continue
			}
			if tag == "*" || strings.TrimPrefix(tag, "W/") == opaque {
				return true
			}
		}
	}
	return false
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, r, status, map[string]any{"error": code, "message": message})
}

const maxRequestBodyBytes = 1 << 20

var errRequestBodyTooLarge = errors.New("request body too large")

// readLimitedBody reads the whole request body and rejects anything over
// maxRequestBodyBytes. Reading limit+1 byte avoids the LimitReader truncation
// bug where a complete JSON value followed by more than 1 MiB of whitespace or
// trailing data could be accepted.
func readLimitedBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxRequestBodyBytes {
		return nil, errRequestBodyTooLarge
	}
	return raw, nil
}

func decodeJSON(r *http.Request, target any) error {
	raw, err := readLimitedBody(r)
	if err != nil {
		return err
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

func pathID(r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

func queryLimit(r *http.Request, fallback, max int) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 {
		return fallback
	}
	if n > max {
		return max
	}
	return n
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ready(r.Context()); err != nil {
		s.logger.Error("readiness check failed", "error", err)
		writeError(w, r, http.StatusServiceUnavailable, "not_ready", "数据库未就绪")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"status": "ready"})
}

// ---------- request metadata / rate limits ----------

func (s *Server) isTrustedProxy(ipStr string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	for _, network := range s.trusted {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *Server) clientIP(r *http.Request) string {
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	remoteHost = strings.TrimSpace(remoteHost)
	remoteIP := net.ParseIP(remoteHost)
	if !s.isTrustedProxy(remoteHost) {
		if remoteIP != nil {
			return remoteIP.String()
		}
		return remoteHost
	}
	// Walk X-Forwarded-For from right to left. Proxies append the address they
	// observed, so entries further left may be supplied by the client (for
	// example nginx $proxy_add_x_forwarded_for preserves client headers). Only
	// the first untrusted address nearest the proxy is trustworthy.
	var chain []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if entry := strings.TrimSpace(part); entry != "" {
				chain = append(chain, entry)
			}
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		ip := net.ParseIP(chain[i])
		if ip == nil {
			// A malformed entry nearest the proxy invalidates everything to its
			// left; fall back to the peer address instead of trusting spoofable data.
			if remoteIP != nil {
				return remoteIP.String()
			}
			return remoteHost
		}
		if !s.isTrustedProxy(ip.String()) {
			return ip.String()
		}
	}
	if len(chain) > 0 {
		if ip := net.ParseIP(chain[0]); ip != nil {
			return ip.String()
		}
	}
	if remoteIP != nil {
		return remoteIP.String()
	}
	return remoteHost
}

func (s *Server) requestSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return s.isTrustedProxy(remoteHost) && strings.EqualFold(proto, "https")
}

const maxRateWindows = 4096

func (s *Server) allowRate(key string, max int, window time.Duration) bool {
	s.limitMu.Lock()
	defer s.limitMu.Unlock()
	now := time.Now()
	if len(s.limits) > 2048 && now.Sub(s.lastLimitSweep) >= time.Minute {
		s.lastLimitSweep = now
		cutoff := now.Add(-30 * time.Minute)
		for k, e := range s.limits {
			if e == nil || e.start.Before(cutoff) {
				delete(s.limits, k)
			}
		}
	}
	if _, exists := s.limits[key]; !exists && len(s.limits) >= maxRateWindows {
		// Hard bound memory under an IP-churn flood and evict a bounded batch so
		// requests never perform an O(N) sweep while holding limitMu.
		removed := 0
		for k := range s.limits {
			delete(s.limits, k)
			removed++
			if removed >= 256 {
				break
			}
		}
	}
	entry := s.limits[key]
	if entry == nil || now.Sub(entry.start) >= window {
		s.limits[key] = &rateWindow{start: now, count: 1}
		return true
	}
	if entry.count >= max {
		return false
	}
	entry.count++
	return true
}

func (s *Server) loginLocked(ip string) bool {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	cutoff := time.Now().Add(-15 * time.Minute)
	if len(s.loginFails) > 1024 {
		for key, list := range s.loginFails {
			if len(list) == 0 || list[len(list)-1].Before(cutoff) {
				delete(s.loginFails, key)
			}
		}
	}
	failures := s.loginFails[ip]
	kept := failures[:0]
	for _, at := range failures {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(s.loginFails, ip)
		return false
	}
	s.loginFails[ip] = kept
	return len(kept) >= 5
}

func (s *Server) recordLoginFailure(ip string) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if _, exists := s.loginFails[ip]; !exists && len(s.loginFails) >= 2048 {
		removed := 0
		for k := range s.loginFails {
			delete(s.loginFails, k)
			removed++
			if removed >= 256 {
				break
			}
		}
	}
	s.loginFails[ip] = append(s.loginFails[ip], time.Now())
	if len(s.loginFails[ip]) > 50 {
		s.loginFails[ip] = s.loginFails[ip][len(s.loginFails[ip])-50:]
	}
}

func (s *Server) clearLoginFailures(ip string) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	delete(s.loginFails, ip)
}

// ---------- session / CSRF ----------

func (s *Server) setAuthCookies(w http.ResponseWriter, r *http.Request, token, csrf string) {
	secure := s.requestSecure(r)
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: token, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
	http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: csrf, Path: "/", HttpOnly: false, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
}

func (s *Server) clearAuthCookies(w http.ResponseWriter, r *http.Request) {
	secure := s.requestSecure(r)
	for _, name := range []string{sessionCookieName, csrfCookieName} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: name == sessionCookieName, Secure: secure, SameSite: http.SameSiteStrictMode})
	}
}

var errPasswordChanged = errors.New("admin password changed during login")

func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, expectedPassHash string) (csrf string, err error) {
	token, err := security.NewToken(32)
	if err != nil {
		return "", err
	}
	csrf, err = security.NewToken(24)
	if err != nil {
		return "", err
	}
	ok, err := s.store.CreateSession(r.Context(), expectedPassHash, security.TokenHash(token), security.TokenHash(csrf), s.clientIP(r), r.UserAgent(), sessionTTL)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errPasswordChanged
	}
	s.setAuthCookies(w, r, token, csrf)
	return csrf, nil
}

func (s *Server) currentSession(r *http.Request) (sessionHash, csrfHash string, ok bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return "", "", false
	}
	hash := security.TokenHash(cookie.Value)
	csrfHash, valid, err := s.store.ValidateSession(r.Context(), hash)
	if err != nil || !valid {
		return "", "", false
	}
	return hash, csrfHash, true
}

func (s *Server) admin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessionHash, csrfHash, ok := s.currentSession(r)
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthorized", "请先登录")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			header := r.Header.Get("X-CSRF-Token")
			cookie, err := r.Cookie(csrfCookieName)
			if err != nil || header == "" || cookie.Value == "" || header != cookie.Value || security.TokenHash(header) != csrfHash {
				writeError(w, r, http.StatusForbidden, "csrf_failed", "CSRF 校验失败")
				return
			}
		}
		ctx := context.WithValue(r.Context(), sessionHashKey, sessionHash)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) audit(r *http.Request, actor, action, targetType string, targetID int64, summary string) {
	_ = s.store.RecordAudit(r.Context(), domain.AuditLog{
		Actor: actor, Action: action, TargetType: targetType, TargetID: targetID, Summary: summary, IP: s.clientIP(r),
	})
}

// ---------- static & headers ----------

func (s *Server) staticHandler() http.Handler {
	fileServer := http.FileServer(http.FS(s.assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, r, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if info, err := fs.Stat(s.assets, path); err != nil || info.IsDir() {
			path = "index.html"
			r.URL.Path = "/"
		}
		if strings.HasPrefix(path, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.Error("request panic", "panic", recovered, "path", r.URL.Path)
				writeError(w, r, http.StatusInternalServerError, "internal_error", "服务暂时不可用")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// encodeBase64 is a tiny helper used in tests.
func encodeBase64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }
