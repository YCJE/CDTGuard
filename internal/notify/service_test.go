package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cdtguard/internal/domain"
)

func TestEnabledChannels(t *testing.T) {
	cfg := domain.NotificationConfig{
		Email:    domain.EmailConfig{Enabled: true, Host: "smtp.example.com", To: "ops@example.com"},
		Telegram: domain.TelegramConfig{Enabled: true, Token: "t", ChatID: "1"},
		Webhook:  domain.WebhookConfig{Enabled: true, URL: "https://example.com/hook"},
	}
	channels := EnabledChannels(cfg)
	if len(channels) != 3 {
		t.Fatalf("expected 3 channels, got %#v", channels)
	}
	cfg.Telegram.ChatID = ""
	if got := EnabledChannels(cfg); len(got) != 2 {
		t.Fatalf("telegram without chat id must be disabled, got %#v", got)
	}
	cfg.Telegram.ChatID = "42"
	cfg.Email.Host = "   "
	if got := EnabledChannels(cfg); len(got) != 2 {
		t.Fatalf("whitespace-only host must be treated as unconfigured, got %#v", got)
	}
}

func TestSendEmailImplicitTLSHonorsContextDuringHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	// Accept connections and never speak TLS: simulates a blackholed SMTP server.
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	cfg := domain.EmailConfig{
		Host: "127.0.0.1", Port: port, Username: "user@example.com", Password: "secret",
		To: "ops@example.com", Security: "ssl",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- sendEmail(ctx, cfg, domain.NotificationEvent{Title: "test", Summary: "body"})
	}()
	select {
	case sendErr := <-done:
		if sendErr == nil {
			t.Fatal("expected error from blackholed TLS server")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TLS handshake ignored context cancellation and stalled sendEmail")
	}
}

func TestWebhookSendsJSONAndSignature(t *testing.T) {
	var gotBody []byte
	var gotSignature, gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotSignature = r.Header.Get("X-CDT-Signature")
		gotContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	svc := New()
	event := domain.NotificationEvent{
		ID: "evt_1", Type: "guard_triggered", Title: "触发熔断", Summary: "流量池达到停机线",
		Fields: map[string]string{"当前流量": "19.35 GB"}, CreatedAt: time.Now().UTC(),
	}
	cfg := domain.NotificationConfig{Webhook: domain.WebhookConfig{URL: "  " + srv.URL + "  ", Secret: "topsecret"}}
	if err := svc.Send(context.Background(), domain.ChannelWebhook, event, cfg); err != nil {
		t.Fatalf("send webhook: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("invalid webhook JSON: %v", err)
	}
	if payload["title"] != "触发熔断" || payload["type"] != "guard_triggered" {
		t.Fatalf("unexpected payload: %#v", payload)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Fatalf("unexpected content-type: %s", gotContentType)
	}
	mac := hmac.New(sha256.New, []byte("topsecret"))
	_, _ = mac.Write(gotBody)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSignature != want {
		t.Fatalf("signature mismatch: got %s want %s", gotSignature, want)
	}
}

func TestSOCKS5ProxyHandshakeHonorsContextTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()
	svc := New()
	cfg := domain.NotificationConfig{Telegram: domain.TelegramConfig{
		Token: "1:secret-token", ChatID: "42", BaseURL: "https://api.telegram.org",
		ProxyURL: "socks5://" + listener.Addr().String(),
	}}
	// The fake SOCKS server accepts TCP but never completes the handshake.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.Send(ctx, domain.ChannelTelegram, domain.NotificationEvent{Title: "proxy test"}, cfg)
	}()
	select {
	case sendErr := <-errCh:
		if sendErr == nil {
			t.Fatal("expected SOCKS proxy timeout error")
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("SOCKS dial ignored context deadline, took %s", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SOCKS dial hung despite canceled request context")
	}
	select {
	case conn := <-accepted:
		conn.Close()
	default:
	}
}

func TestTelegramUsesChatAndBaseURL(t *testing.T) {
	var gotPath, gotChat, gotText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotChat, _ = body["chat_id"].(string)
		gotText, _ = body["text"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	svc := New()
	event := domain.NotificationEvent{Type: "guard_warning", Title: "流量预警", Summary: "达到预警线", Fields: map[string]string{"流量池": "杭州"}}
	cfg := domain.NotificationConfig{Telegram: domain.TelegramConfig{Token: " 123:abc ", ChatID: " 98765 ", BaseURL: " " + srv.URL + " "}}
	if err := svc.Send(context.Background(), domain.ChannelTelegram, event, cfg); err != nil {
		t.Fatalf("send telegram: %v", err)
	}
	if gotPath != "/bot123:abc/sendMessage" || gotChat != "98765" || !strings.Contains(gotText, "流量预警") || !strings.Contains(gotText, "流量池: 杭州") {
		t.Fatalf("unexpected telegram request: path=%s chat=%s text=%s", gotPath, gotChat, gotText)
	}
}
