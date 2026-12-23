package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/engine"
	"cdtguard/internal/store"
)

type testProvider struct {
	mu        sync.Mutex
	instances map[string]aliyun.InstanceInfo
	traffic   map[string]float64
	stopped   []string
}

func newTestProvider() *testProvider {
	return &testProvider{instances: map[string]aliyun.InstanceInfo{}, traffic: map[string]float64{domain.ScopeChina: 10}}
}

func (p *testProvider) DiscoverInstances(ctx context.Context, cred aliyun.Credentials, region string) ([]aliyun.InstanceInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []aliyun.InstanceInfo{}
	for _, info := range p.instances {
		if info.RegionID == region {
			out = append(out, info)
		}
	}
	return out, nil
}

func (p *testProvider) GetInstances(ctx context.Context, cred aliyun.Credentials, region string, ids []string) ([]aliyun.InstanceInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []aliyun.InstanceInfo{}
	for _, id := range ids {
		if info, ok := p.instances[id]; ok {
			out = append(out, info)
		}
	}
	return out, nil
}

func (p *testProvider) GetTraffic(ctx context.Context, cred aliyun.Credentials, scope string) (aliyun.TrafficResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	gb := p.traffic[scope]
	return aliyun.TrafficResult{UsedGB: gb, ByRegion: map[string]float64{"cn-hangzhou": gb}, FetchedAt: time.Now().UTC()}, nil
}

func (p *testProvider) ControlInstance(ctx context.Context, cred aliyun.Credentials, region, instanceID, action, stopMode string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = append(p.stopped, action+":"+instanceID)
	return nil
}

func (p *testProvider) GetBalance(ctx context.Context, cred aliyun.Credentials) (aliyun.BillingBalance, error) {
	return aliyun.BillingBalance{Amount: 42, Currency: "CNY"}, nil
}

func (p *testProvider) GetInstanceBills(ctx context.Context, cred aliyun.Credentials, cycle string) (aliyun.BillingCosts, error) {
	return aliyun.BillingCosts{Total: 12.5, ByItem: map[string]float64{"i-test-1": 12.5}, Currency: "CNY"}, nil
}

func (p *testProvider) GetCDTBill(ctx context.Context, cred aliyun.Credentials, cycle string) (aliyun.BillingCosts, error) {
	return aliyun.BillingCosts{Total: 3.5, ByItem: map[string]float64{"cdt": 3.5}, Currency: "CNY"}, nil
}

type testEnv struct {
	t       *testing.T
	st      *store.Store
	prov    *testProvider
	eng     *engine.Engine
	handler http.Handler
	token   string
	cookies map[string]*http.Cookie
	csrf    string
}

func newTestEnv(t *testing.T, trustedProxies ...string) *testEnv {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	token, err := EnsureSetupToken(ctx, st, st.DataDir())
	if err != nil {
		t.Fatalf("ensure token: %v", err)
	}
	prov := newTestProvider()
	prov.instances["i-test-1"] = aliyun.InstanceInfo{RegionID: "cn-hangzhou", InstanceID: "i-test-1", Name: "主实例", Status: domain.StatusRunning, PublicIP: "203.0.113.10", CDTEligible: true, EligibilityReason: "ok"}
	prov.instances["i-test-2"] = aliyun.InstanceInfo{RegionID: "cn-hangzhou", InstanceID: "i-test-2", Name: "第二台", Status: domain.StatusStopped, CDTEligible: true, EligibilityReason: "ok"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, prov, nil, logger, 1)
	assets := fstest.MapFS{
		"index.html":  &fstest.MapFile{Data: []byte("<!doctype html><div id=root></div>")},
		"assets/a.js": &fstest.MapFile{Data: []byte("console.log('ok')")},
	}
	srv := New(st, eng, prov, fs.FS(assets), logger, Config{TrustedProxies: trustedProxies})
	return &testEnv{t: t, st: st, prov: prov, eng: eng, handler: srv.Handler(), token: token, cookies: map[string]*http.Cookie{}}
}

func (te *testEnv) do(method, path string, body any, withAuth bool, withCSRF bool) *httptest.ResponseRecorder {
	te.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			te.t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = "192.0.2.10:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withAuth {
		for _, c := range te.cookies {
			req.AddCookie(c)
		}
	}
	if withCSRF && te.csrf != "" {
		req.Header.Set("X-CSRF-Token", te.csrf)
	}
	rec := httptest.NewRecorder()
	te.handler.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(te.cookies, c.Name)
		} else {
			te.cookies[c.Name] = c
		}
	}
	return rec
}

func (te *testEnv) setup(mode string) {
	te.t.Helper()
	res := te.do(http.MethodPost, "/api/v1/setup", map[string]any{"token": te.token, "password": "password-12345", "mode": mode}, false, false)
	if res.Code != http.StatusCreated {
		te.t.Fatalf("setup status=%d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &payload)
	te.csrf = payload.CSRFToken
}

func (te *testEnv) createAccount(ids []string) *httptest.ResponseRecorder {
	te.t.Helper()
	instances := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		instances = append(instances, map[string]any{
			"instance_id": id, "stop_mode": domain.StopModeStopCharging, "guard_auto_stop": true,
		})
	}
	return te.do(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "测试账号", "site_type": "china", "access_key_id": "AKID-TEST", "access_key_secret": "SECRET-TEST", "region_id": "cn-hangzhou",
		"pool":      map[string]any{"quota_gb": 20, "warning_gb": 16, "stop_gb": 18, "guard_mode": "stop", "auto_recover": false},
		"instances": instances,
	}, true, true)
}

func decodeBody(t *testing.T, res *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode body %q: %v", res.Body.String(), err)
	}
	return out
}

func TestSetupLoginCSRFAndPublicProjection(t *testing.T) {
	te := newTestEnv(t)

	// Wrong setup token is rejected.
	res := te.do(http.MethodPost, "/api/v1/setup", map[string]any{"token": "wrong", "password": "password-12345", "mode": "single"}, false, false)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("wrong setup token: %d", res.Code)
	}
	// Missing setup token.
	res = te.do(http.MethodPost, "/api/v1/setup", map[string]any{"password": "password-12345", "mode": "single"}, false, false)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("missing setup token: %d %s", res.Code, res.Body.String())
	}
	te.setup("single")
	// Repeated setup is rejected.
	res = te.do(http.MethodPost, "/api/v1/setup", map[string]any{"token": te.token, "password": "password-12345", "mode": "single"}, false, false)
	if res.Code != http.StatusConflict {
		t.Fatalf("repeat setup: %d", res.Code)
	}
	// Admin endpoints need authentication.
	if res = te.do(http.MethodGet, "/api/v1/overview", nil, false, false); res.Code != http.StatusUnauthorized {
		t.Fatalf("overview without auth: %d", res.Code)
	}
	// Mutations need CSRF.
	res = te.do(http.MethodPut, "/api/v1/settings", map[string]any{"timezone": "Asia/Shanghai", "guard_interval_sec": 300, "billing_enabled": true, "notifications": map[string]any{}}, true, false)
	if res.Code != http.StatusForbidden {
		t.Fatalf("settings without csrf: %d %s", res.Code, res.Body.String())
	}

	// Single mode onboarding.
	if res = te.createAccount([]string{"i-test-1"}); res.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", res.Code, res.Body.String())
	}
	// Second instance in single mode is rejected.
	if res = te.createAccount([]string{"i-test-2"}); res.Code != http.StatusConflict {
		t.Fatalf("second account in single mode: %d %s", res.Code, res.Body.String())
	}

	// Public view disabled by default.
	if res = te.do(http.MethodGet, "/api/public/v1/overview", nil, false, false); res.Code != http.StatusNotFound {
		t.Fatalf("public overview should be disabled: %d", res.Code)
	}
	// Enable public view and public history.
	res = te.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"timezone": "Asia/Shanghai", "public_enabled": true, "public_show_history": true, "guard_interval_sec": 300, "billing_enabled": true,
		"notifications": map[string]any{},
	}, true, true)
	if res.Code != http.StatusOK {
		t.Fatalf("enable public: %d %s", res.Code, res.Body.String())
	}

	// Seed pool sample and history for the month.
	now := time.Now().In(domain.BillingZone)
	_ = te.st.SavePoolSample(context.Background(), 1, now.Format("2006-01"), 10.5, 52.5, now.Add(-time.Hour), map[string]float64{"cn-hangzhou": 10.5}, "auto")
	_ = te.st.SavePoolSample(context.Background(), 1, now.Format("2006-01"), 10, 50, now, map[string]float64{"cn-hangzhou": 10}, "auto")

	// Public overview must contain only the allowlisted fields and values.
	res = te.do(http.MethodGet, "/api/public/v1/overview", nil, false, false)
	if res.Code != http.StatusOK {
		t.Fatalf("public overview: %d %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	for _, forbidden := range []string{"AKID-TEST", "SECRET-TEST", "i-test-1", "cn-hangzhou", "warning_gb", "stop_gb", "guard_mode", "203.0.113.10", "public_ip", "account_name", "site_type", "billing"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("public overview leaked %q: %s", forbidden, body)
		}
	}
	pub := decodeBody(t, res)
	pools, ok := pub["pools"].([]any)
	if !ok || len(pools) != 1 {
		t.Fatalf("public pools: %#v", pub)
	}
	poolObj := pools[0].(map[string]any)
	for key := range poolObj {
		switch key {
		case "id", "used_gb", "quota_gb", "percentage", "updated_at", "instances":
		default:
			t.Fatalf("unexpected public pool key %q", key)
		}
	}
	if poolObj["percentage"] != float64(50) {
		t.Fatalf("unexpected percentage: %v", poolObj["percentage"])
	}
	pubInstances := poolObj["instances"].([]any)
	instObj := pubInstances[0].(map[string]any)
	for key := range instObj {
		switch key {
		case "id", "name", "status":
		default:
			t.Fatalf("unexpected public instance key %q", key)
		}
	}
	if instObj["name"] != "主实例" || instObj["status"] != domain.StatusRunning {
		t.Fatalf("unexpected public instance: %#v", instObj)
	}
	// ETag conditional request.
	etag := res.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	cond := httptest.NewRequest(http.MethodGet, "/api/public/v1/overview", nil)
	cond.RemoteAddr = "192.0.2.10:12345"
	cond.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	te.handler.ServeHTTP(rec, cond)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rec.Code)
	}

	// Public history exposes only range and points, never thresholds.
	publicPoolID := poolObj["id"].(string)
	res = te.do(http.MethodGet, "/api/public/v1/history?pool="+publicPoolID, nil, false, false)
	if res.Code != http.StatusOK {
		t.Fatalf("public history: %d %s", res.Code, res.Body.String())
	}
	histBody := res.Body.String()
	if strings.Contains(histBody, "warning_gb") || strings.Contains(histBody, "stop_gb") || strings.Contains(histBody, "quota_gb") {
		t.Fatalf("public history leaked thresholds: %s", histBody)
	}

	// IP endpoint requires admin.
	if res = te.do(http.MethodGet, "/api/v1/instances/1/network", nil, false, false); res.Code != http.StatusUnauthorized {
		t.Fatalf("network without auth: %d", res.Code)
	}
	res = te.do(http.MethodGet, "/api/v1/instances/1/network", nil, true, false)
	if res.Code != http.StatusOK {
		t.Fatalf("network as admin: %d %s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), "203.0.113.10") {
		t.Fatalf("expected public ip: %s", res.Body.String())
	}
	// Admin overview must not include public IPs.
	res = te.do(http.MethodGet, "/api/v1/overview", nil, true, false)
	if res.Code != http.StatusOK {
		t.Fatalf("admin overview: %d", res.Code)
	}
	if strings.Contains(res.Body.String(), "203.0.113.10") || strings.Contains(res.Body.String(), "SECRET-TEST") {
		t.Fatalf("admin overview leaked network/secret: %s", res.Body.String())
	}
	// Admin overview must produce stable ETags between state changes so conditional polling gets 304.
	adminETag := res.Header().Get("ETag")
	if adminETag == "" {
		t.Fatal("missing admin ETag")
	}
	condAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	condAdmin.RemoteAddr = "192.0.2.10:12345"
	condAdmin.Header.Set("If-None-Match", adminETag)
	for _, c := range te.cookies {
		condAdmin.AddCookie(c)
	}
	recAdmin := httptest.NewRecorder()
	te.handler.ServeHTTP(recAdmin, condAdmin)
	if recAdmin.Code != http.StatusNotModified {
		t.Fatalf("expected admin 304 on unchanged state, got %d", recAdmin.Code)
	}

	// Logout then login with wrong/right password.
	if res = te.do(http.MethodPost, "/api/v1/auth/logout", nil, true, true); res.Code != http.StatusOK {
		t.Fatalf("logout: %d", res.Code)
	}
	if res = te.do(http.MethodGet, "/api/v1/overview", nil, true, false); res.Code != http.StatusUnauthorized {
		t.Fatalf("overview after logout: %d", res.Code)
	}
	if res = te.do(http.MethodPost, "/api/v1/auth/login", map[string]any{"password": "wrong-password"}, false, false); res.Code != http.StatusUnauthorized {
		t.Fatalf("wrong login: %d", res.Code)
	}
	res = te.do(http.MethodPost, "/api/v1/auth/login", map[string]any{"password": "password-12345"}, false, false)
	if res.Code != http.StatusOK {
		t.Fatalf("login: %d %s", res.Code, res.Body.String())
	}
	te.csrf = decodeBody(t, res)["csrf_token"].(string)
}

func TestMultiModeModeSwitchAndPasswordReset(t *testing.T) {
	te := newTestEnv(t)
	te.setup("multi")
	if res := te.createAccount([]string{"i-test-1", "i-test-2"}); res.Code != http.StatusCreated {
		t.Fatalf("create multi account: %d %s", res.Code, res.Body.String())
	}
	// An existing account can add the other CDT pool scope, but not a duplicate.
	res := te.do(http.MethodPost, "/api/v1/accounts/1/pools", map[string]any{"scope": "international", "quota_gb": 200, "warning_gb": 160, "stop_gb": 180, "guard_mode": "stop"}, true, true)
	if res.Code != http.StatusCreated {
		t.Fatalf("create second pool: %d %s", res.Code, res.Body.String())
	}
	res = te.do(http.MethodPost, "/api/v1/accounts/1/pools", map[string]any{"scope": "international"}, true, true)
	if res.Code != http.StatusConflict {
		t.Fatalf("duplicate pool should conflict: %d %s", res.Code, res.Body.String())
	}
	// The extra pool can be deleted; the last remaining pool of an account cannot.
	if res = te.do(http.MethodDelete, "/api/v1/pools/2", nil, true, true); res.Code != http.StatusOK {
		t.Fatalf("delete extra pool: %d %s", res.Code, res.Body.String())
	}
	if res = te.do(http.MethodDelete, "/api/v1/pools/1", nil, true, true); res.Code != http.StatusConflict {
		t.Fatalf("deleting last pool should conflict: %d %s", res.Code, res.Body.String())
	}
	// Switching to single with 2 instances fails.
	res = te.do(http.MethodPost, "/api/v1/system/mode", map[string]any{"mode": "single"}, true, true)
	if res.Code != http.StatusConflict {
		t.Fatalf("mode switch should conflict: %d %s", res.Code, res.Body.String())
	}
	// Delete one instance, then switch succeeds.
	if res = te.do(http.MethodDelete, "/api/v1/instances/2", nil, true, true); res.Code != http.StatusOK {
		t.Fatalf("delete instance: %d %s", res.Code, res.Body.String())
	}
	res = te.do(http.MethodPost, "/api/v1/system/mode", map[string]any{"mode": "single"}, true, true)
	if res.Code != http.StatusOK {
		t.Fatalf("mode switch: %d %s", res.Code, res.Body.String())
	}
	// CLI password reset revokes existing sessions.
	ctx := context.Background()
	// Re-login so we have a fresh session, then reset.
	res = te.do(http.MethodPost, "/api/v1/auth/login", map[string]any{"password": "password-12345"}, false, false)
	if res.Code != http.StatusOK {
		t.Fatalf("login: %d", res.Code)
	}
	te.csrf = decodeBody(t, res)["csrf_token"].(string)
	if res = te.do(http.MethodGet, "/api/v1/overview", nil, true, false); res.Code != http.StatusOK {
		t.Fatalf("overview before reset: %d", res.Code)
	}
	if err := te.st.ResetAdminPassword(ctx, "new-password-67890"); err != nil {
		t.Fatalf("reset password: %v", err)
	}
	if res = te.do(http.MethodGet, "/api/v1/overview", nil, true, false); res.Code != http.StatusUnauthorized {
		t.Fatalf("old session must be invalid after reset: %d", res.Code)
	}
	res = te.do(http.MethodPost, "/api/v1/auth/login", map[string]any{"password": "new-password-67890"}, false, false)
	if res.Code != http.StatusOK {
		t.Fatalf("login with new password: %d %s", res.Code, res.Body.String())
	}
}

func TestTrustedProxyClientIP(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	prov := newTestProvider()
	eng := engine.New(st, prov, nil, logger, 1)
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}
	// Untrusted remote: ignore X-Forwarded-For.
	srv := New(st, eng, prov, fs.FS(assets), logger, Config{})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.7:9999"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := srv.clientIP(req); got != "198.51.100.7" {
		t.Fatalf("untrusted proxy header was trusted: %s", got)
	}
	// Trusted remote: take first XFF entry.
	srv2 := New(st, eng, prov, fs.FS(assets), logger, Config{TrustedProxies: []string{"127.0.0.1/32"}})
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "127.0.0.1:9999"
	req2.Header.Set("X-Forwarded-For", "203.0.113.55, 127.0.0.1")
	if got := srv2.clientIP(req2); got != "203.0.113.55" {
		t.Fatalf("trusted proxy XFF not honored: %s", got)
	}
	// A client-supplied leading entry must not override the address appended by
	// the trusted proxy (nginx $proxy_add_x_forwarded_for preserves client data).
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.RemoteAddr = "127.0.0.1:9999"
	req3.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.77")
	if got := srv2.clientIP(req3); got != "203.0.113.77" {
		t.Fatalf("spoofed leading XFF entry was trusted: %s", got)
	}
	// Multiple header lines are combined and scanned from the right.
	req4 := httptest.NewRequest(http.MethodGet, "/", nil)
	req4.RemoteAddr = "127.0.0.1:9999"
	req4.Header.Add("X-Forwarded-For", "9.9.9.9")
	req4.Header.Add("X-Forwarded-For", "203.0.113.88")
	if got := srv2.clientIP(req4); got != "203.0.113.88" {
		t.Fatalf("multiple XFF header lines not handled: %s", got)
	}
	// Malformed nearest entry must fall back to the proxy peer, not trust the left side.
	req5 := httptest.NewRequest(http.MethodGet, "/", nil)
	req5.RemoteAddr = "127.0.0.1:9999"
	req5.Header.Set("X-Forwarded-For", "203.0.113.90, not-an-ip")
	if got := srv2.clientIP(req5); got != "127.0.0.1" {
		t.Fatalf("malformed XFF must fall back to peer: %s", got)
	}
}

func TestSingleModeCanReplaceOnlyInstance(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	res := te.createAccount([]string{"i-test-1"})
	if res.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", res.Code, res.Body.String())
	}
	created := decodeBody(t, res)
	poolID := int64(created["pool_id"].(float64))

	ov := decodeBody(t, te.do(http.MethodGet, "/api/v1/overview", nil, true, false))
	instances := ov["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("expected 1 instance, got %#v", instances)
	}
	instID := int64(instances[0].(map[string]any)["id"].(float64))
	if res = te.do(http.MethodDelete, "/api/v1/instances/"+strconv.FormatInt(instID, 10), nil, true, true); res.Code != http.StatusOK {
		t.Fatalf("delete instance: %d %s", res.Code, res.Body.String())
	}

	addBody := map[string]any{
		"region_id": "cn-hangzhou", "instance_id": "i-test-2", "name": "第二台",
		"stop_mode": domain.StopModeStopCharging, "guard_auto_stop": true,
	}
	path := "/api/v1/pools/" + strconv.FormatInt(poolID, 10) + "/instances"
	if res = te.do(http.MethodPost, path, addBody, true, true); res.Code != http.StatusCreated {
		t.Fatalf("single mode should allow adding first instance after deletion: %d %s", res.Code, res.Body.String())
	}
	addBody["instance_id"] = "i-test-1"
	if res = te.do(http.MethodPost, path, addBody, true, true); res.Code != http.StatusConflict {
		t.Fatalf("single mode must reject a second instance: %d %s", res.Code, res.Body.String())
	} else if code := decodeBody(t, res)["error"]; code != "single_mode_violation" {
		t.Fatalf("unexpected error code: %v", code)
	}
}

func TestPublicHistoryHiddenWhenPoolHasNoActiveInstances(t *testing.T) {
	te := newTestEnv(t)
	te.setup("multi")
	res := te.createAccount([]string{"i-test-1"})
	if res.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", res.Code, res.Body.String())
	}
	poolID := int64(decodeBody(t, res)["pool_id"].(float64))
	res = te.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"timezone": "Asia/Shanghai", "public_enabled": true, "public_show_history": true, "guard_interval_sec": 300, "billing_enabled": true,
		"notifications": map[string]any{},
	}, true, true)
	if res.Code != http.StatusOK {
		t.Fatalf("enable public: %d %s", res.Code, res.Body.String())
	}
	ov := decodeBody(t, te.do(http.MethodGet, "/api/v1/overview", nil, true, false))
	instID := int64(ov["instances"].([]any)[0].(map[string]any)["id"].(float64))
	if res = te.do(http.MethodDelete, "/api/v1/instances/"+strconv.FormatInt(instID, 10), nil, true, true); res.Code != http.StatusOK {
		t.Fatalf("delete instance: %d %s", res.Code, res.Body.String())
	}
	path := "/api/public/v1/history?pool=" + store.PublicPoolID(poolID)
	if res = te.do(http.MethodGet, path, nil, false, false); res.Code != http.StatusNotFound {
		t.Fatalf("public history should be hidden for empty pool: %d %s", res.Code, res.Body.String())
	}
}

func TestJSONRejectsTrailingPayload(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"password-12345"}{"extra":true}`))
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	te.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON must be rejected, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAcceptsGzipHonorsQuality(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"gzip", true},
		{"br, gzip", true},
		{"gzip;q=0.8", true},
		{"gzip;q=0", false},
		{"GZIP; q=0.000", false},
		{"*;q=0", false},
		{"*", true},
		{"deflate, br", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.header != "" {
			req.Header.Set("Accept-Encoding", tc.header)
		}
		if got := acceptsGzip(req); got != tc.want {
			t.Fatalf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestConditionalResponsesSetVaryHeaderOn304(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	res := te.do(http.MethodGet, "/api/v1/overview", nil, true, false)
	if res.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("200 response Vary = %q, want Accept-Encoding", got)
	}
	etag := res.Header().Get("ETag")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("If-None-Match", etag)
	req.Header.Set("Accept-Encoding", "gzip")
	for _, c := range te.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	te.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rec.Code)
	}
	if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("304 response Vary = %q, want Accept-Encoding", got)
	}
}

func TestOversizedRequestBodyRejected(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	// Valid JSON followed by enough whitespace to exceed the 1 MiB body limit.
	body := `{"password":"password-12345"}` + strings.Repeat(" ", maxRequestBodyBytes+16)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	te.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized body must be rejected, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestDiscoveryAndAccountRejectInvalidRegion(t *testing.T) {
	te := newTestEnv(t)
	te.setup("multi")
	res := te.do(http.MethodPost, "/api/v1/discovery", map[string]any{
		"site_type": "china", "access_key_id": "AK", "access_key_secret": "SK", "region_id": "cn-hangzhou.evil.com/x",
	}, true, true)
	if res.Code != http.StatusBadRequest || decodeBody(t, res)["error"] != "invalid_region" {
		t.Fatalf("invalid discovery region: %d %s", res.Code, res.Body.String())
	}
	res = te.do(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "测试账号", "site_type": "china", "access_key_id": "AKID-TEST", "access_key_secret": "SECRET-TEST", "region_id": "cn-hangzhou/x",
		"pool": map[string]any{"quota_gb": 20, "warning_gb": 16, "stop_gb": 18, "guard_mode": "stop"},
		"instances": []any{map[string]any{
			"instance_id": "i-test-1", "stop_mode": domain.StopModeStopCharging, "guard_auto_stop": true,
		}},
	}, true, true)
	if res.Code != http.StatusBadRequest || decodeBody(t, res)["error"] != "invalid_region" {
		t.Fatalf("invalid account region: %d %s", res.Code, res.Body.String())
	}
}

func TestInstanceActionConflictReturns409(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	if res := te.createAccount([]string{"i-test-1"}); res.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", res.Code, res.Body.String())
	}
	instID := int64(decodeBody(t, te.do(http.MethodGet, "/api/v1/overview", nil, true, false))["instances"].([]any)[0].(map[string]any)["id"].(float64))
	payload, _ := json.Marshal(map[string]any{"instance_id": instID, "action": "stop", "source": "manual"})
	if _, _, err := te.st.EnqueueJob(context.Background(), domain.Job{
		Type: domain.JobInstanceAction, PoolID: 1, InstanceID: instID, Payload: string(payload),
	}); err != nil {
		t.Fatalf("seed active job: %v", err)
	}
	res := te.do(http.MethodPost, "/api/v1/instances/"+strconv.FormatInt(instID, 10)+"/actions/start", map[string]any{}, true, true)
	if res.Code != http.StatusConflict || decodeBody(t, res)["error"] != "instance_action_pending" {
		t.Fatalf("expected 409 instance_action_pending, got %d %s", res.Code, res.Body.String())
	}
}

func TestSettingsAcceptPlainSMTPAndEnforcePasswordMaxLength(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	res := te.do(http.MethodPut, "/api/v1/settings", map[string]any{
		"timezone": "Asia/Shanghai", "public_enabled": false, "public_show_history": false, "guard_interval_sec": 300, "billing_enabled": true,
		"notifications": map[string]any{
			"email": map[string]any{
				"enabled": true, "host": "smtp.example.com", "port": 587,
				"username": "user@example.com", "to": "ops@example.com", "security": "none",
			},
		},
	}, true, true)
	if res.Code != http.StatusOK {
		t.Fatalf("security=none must be accepted: %d %s", res.Code, res.Body.String())
	}
	res = te.do(http.MethodPut, "/api/v1/admin/password", map[string]any{
		"current_password": "password-12345", "new_password": strings.Repeat("a", 257),
	}, true, true)
	if res.Code != http.StatusBadRequest || decodeBody(t, res)["error"] != "invalid_password" {
		t.Fatalf("over-long password must be rejected: %d %s", res.Code, res.Body.String())
	}
	res = te.do(http.MethodPost, "/api/v1/auth/login", map[string]any{"password": strings.Repeat("a", 100000)}, false, false)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("over-long login password must be rejected cleanly: %d %s", res.Code, res.Body.String())
	}
}

func TestGuardResumeQueuesFreshRecheck(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	if res := te.createAccount([]string{"i-test-1"}); res.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", res.Code, res.Body.String())
	}
	if res := te.do(http.MethodPost, "/api/v1/pools/1/guard/pause", nil, true, true); res.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", res.Code, res.Body.String())
	}
	before, err := te.st.ListActiveJobs(context.Background(), domain.JobRefreshPool)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	res := te.do(http.MethodPost, "/api/v1/pools/1/guard/resume", nil, true, true)
	if res.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", res.Code, res.Body.String())
	}
	after, err := te.st.ListActiveJobs(context.Background(), domain.JobRefreshPool)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(after) <= len(before) {
		t.Fatalf("resuming guard must enqueue an immediate recheck, before=%d after=%d", len(before), len(after))
	}
}

func TestNormalizeNotificationConfigTrimsInputs(t *testing.T) {
	cfg := domain.NotificationConfig{
		Email:    domain.EmailConfig{Enabled: true, Host: " smtp.example.com ", Port: 465, Username: " user@example.com ", To: " ops@example.com ", Password: "secret", Security: " SSL "},
		Telegram: domain.TelegramConfig{Enabled: true, Token: " 1:abc ", ChatID: " 42 ", BaseURL: " https://api.telegram.org ", ProxyURL: " socks5://127.0.0.1:1080 "},
		Webhook:  domain.WebhookConfig{Enabled: true, URL: " https://example.com/hook ", Secret: " keep spaces "},
	}
	normalizeNotificationConfig(&cfg)
	if cfg.Email.Host != "smtp.example.com" || cfg.Email.Username != "user@example.com" || cfg.Email.To != "ops@example.com" || cfg.Email.Security != "ssl" {
		t.Fatalf("email fields not normalized: %#v", cfg.Email)
	}
	if cfg.Telegram.Token != "1:abc" || cfg.Telegram.ChatID != "42" || cfg.Telegram.BaseURL != "https://api.telegram.org" || cfg.Telegram.ProxyURL != "socks5://127.0.0.1:1080" {
		t.Fatalf("telegram fields not normalized: %#v", cfg.Telegram)
	}
	if cfg.Webhook.URL != "https://example.com/hook" || cfg.Webhook.Secret != " keep spaces " {
		t.Fatalf("webhook fields not normalized: %#v", cfg.Webhook)
	}
	if err := validateNotificationConfig(cfg); err != nil {
		t.Fatalf("normalized config should validate: %v", err)
	}
	cfg.Telegram.Token = "bad\nline"
	if err := validateNotificationConfig(cfg); err == nil {
		t.Fatal("Telegram token with newline must be rejected")
	}
}

func TestPoolThresholdsRejectOutOfRangeValues(t *testing.T) {
	te := newTestEnv(t)
	te.setup("multi")
	build := func(quota, warning, stop float64) map[string]any {
		return map[string]any{
			"name": "越界测试", "site_type": "china", "access_key_id": "AKID-TEST", "access_key_secret": "SECRET-TEST", "region_id": "cn-hangzhou",
			"pool":      map[string]any{"quota_gb": quota, "warning_gb": warning, "stop_gb": stop, "guard_mode": "stop"},
			"instances": []any{map[string]any{"instance_id": "i-test-1", "stop_mode": domain.StopModeStopCharging, "guard_auto_stop": true}},
		}
	}
	for _, payload := range []map[string]any{
		build(0.0001, 0.00008, 0.00009),
		build(2e9, 1.6e9, 1.8e9),
	} {
		res := te.do(http.MethodPost, "/api/v1/accounts", payload, true, true)
		if res.Code != http.StatusBadRequest || decodeBody(t, res)["error"] != "invalid_thresholds" {
			t.Fatalf("out-of-range thresholds must be rejected: %d %s", res.Code, res.Body.String())
		}
	}
}

func TestUpdatePoolQueuesFreshRecheck(t *testing.T) {
	te := newTestEnv(t)
	te.setup("single")
	if res := te.createAccount([]string{"i-test-1"}); res.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", res.Code, res.Body.String())
	}
	before, err := te.st.ListActiveJobs(context.Background(), domain.JobRefreshPool)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	res := te.do(http.MethodPatch, "/api/v1/pools/1", map[string]any{"quota_gb": 30, "warning_gb": 24, "stop_gb": 27}, true, true)
	if res.Code != http.StatusOK {
		t.Fatalf("update pool: %d %s", res.Code, res.Body.String())
	}
	after, err := te.st.ListActiveJobs(context.Background(), domain.JobRefreshPool)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(after) <= len(before) {
		t.Fatalf("pool update must queue a fresh recheck job, before=%d after=%d", len(before), len(after))
	}
}
