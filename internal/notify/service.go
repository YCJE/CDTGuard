package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	xproxy "golang.org/x/net/proxy"

	"cdtguard/internal/domain"
)

type Service struct {
	httpClient *http.Client
}

func New() *Service {
	return &Service{httpClient: &http.Client{Timeout: 12 * time.Second}}
}

func EnabledChannels(cfg domain.NotificationConfig) []string {
	channels := make([]string, 0, 3)
	if cfg.Email.Enabled && strings.TrimSpace(cfg.Email.Host) != "" && strings.TrimSpace(cfg.Email.To) != "" {
		channels = append(channels, domain.ChannelEmail)
	}
	if cfg.Telegram.Enabled && strings.TrimSpace(cfg.Telegram.Token) != "" && strings.TrimSpace(cfg.Telegram.ChatID) != "" {
		channels = append(channels, domain.ChannelTelegram)
	}
	if cfg.Webhook.Enabled && strings.TrimSpace(cfg.Webhook.URL) != "" {
		channels = append(channels, domain.ChannelWebhook)
	}
	return channels
}

func (s *Service) Send(ctx context.Context, channel string, event domain.NotificationEvent, cfg domain.NotificationConfig) error {
	switch channel {
	case domain.ChannelEmail:
		return sendEmail(ctx, cfg.Email, event)
	case domain.ChannelTelegram:
		return s.sendTelegram(ctx, cfg.Telegram, event)
	case domain.ChannelWebhook:
		return s.sendWebhook(ctx, cfg.Webhook, event)
	default:
		return fmt.Errorf("unsupported notification channel %q", channel)
	}
}

func sendEmail(ctx context.Context, cfg domain.EmailConfig, event domain.NotificationEvent) error {
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.To = strings.TrimSpace(cfg.To)
	cfg.Security = strings.TrimSpace(cfg.Security)
	if cfg.Host == "" || cfg.Port == 0 || cfg.Username == "" || cfg.To == "" {
		return errors.New("SMTP host, port, username and recipient are required")
	}
	hostPort := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var client *smtp.Client
	// Explicit security=none must stay plaintext even on port 465; only the
	// default/empty security option relies on the implicit port-465 SSL rule.
	if strings.EqualFold(cfg.Security, "ssl") || (strings.TrimSpace(cfg.Security) == "" && cfg.Port == 465) {
		// Dial and handshake with the caller's context and an explicit deadline.
		// tls.DialWithDialer performs the TLS handshake on context.Background()
		// without a deadline, which could stall the notification worker forever.
		conn, err := dialer.DialContext(ctx, "tcp", hostPort)
		if err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		tlsConn := tls.Client(conn, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12})
		if err = tlsConn.HandshakeContext(ctx); err != nil {
			conn.Close()
			return err
		}
		client, err = smtp.NewClient(tlsConn, cfg.Host)
		if err != nil {
			conn.Close()
			return err
		}
	} else {
		conn, err := dialer.DialContext(ctx, "tcp", hostPort)
		if err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		client, err = smtp.NewClient(conn, cfg.Host)
		if err != nil {
			conn.Close()
			return err
		}
		if strings.EqualFold(cfg.Security, "tls") || strings.EqualFold(cfg.Security, "starttls") {
			if err = client.StartTLS(&tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				client.Close()
				return err
			}
		}
	}
	defer client.Close()
	if cfg.Password != "" {
		if err := client.Auth(smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)); err != nil {
			return err
		}
	}
	if err := client.Mail(cfg.Username); err != nil {
		return err
	}
	if err := client.Rcpt(cfg.To); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	subject := mime.QEncoding.Encode("UTF-8", "CDT Guard · "+event.Title)
	message := "From: CDT Guard <" + cfg.Username + ">\r\n" +
		"To: " + cfg.To + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + encodeBase64MIME(renderEmail(event))
	if _, err = io.WriteString(writer, message); err != nil {
		writer.Close()
		return err
	}
	if err = writer.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func encodeBase64MIME(body string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	var builder strings.Builder
	for len(encoded) > 76 {
		builder.WriteString(encoded[:76])
		builder.WriteString("\r\n")
		encoded = encoded[76:]
	}
	builder.WriteString(encoded)
	builder.WriteString("\r\n")
	return builder.String()
}

func renderEmail(event domain.NotificationEvent) string {
	keys := make([]string, 0, len(event.Fields))
	for k := range event.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var rows strings.Builder
	for _, key := range keys {
		rows.WriteString("<tr><td style=\"padding:12px 0;color:#8e8e93;border-bottom:1px solid #eee\">")
		rows.WriteString(html.EscapeString(key))
		rows.WriteString("</td><td style=\"padding:12px 0;text-align:right;font-weight:700;border-bottom:1px solid #eee\">")
		rows.WriteString(html.EscapeString(event.Fields[key]))
		rows.WriteString("</td></tr>")
	}
	return `<!doctype html><html><body style="margin:0;background:#f2f2f7;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;color:#1c1c1e"><table width="100%"><tr><td align="center" style="padding:40px 20px"><table width="100%" style="max-width:560px;background:#ffffff;border:1px solid #e5e5ea;border-radius:20px"><tr><td style="padding:32px"><div style="font-size:11px;font-weight:800;letter-spacing:.16em;color:#6e6e73">CDT GUARD</div><h1 style="font-size:24px;margin:10px 0">` + html.EscapeString(event.Title) + `</h1><p style="color:#6e6e73;white-space:pre-wrap;line-height:1.6">` + html.EscapeString(event.Summary) + `</p><table width="100%" style="margin-top:24px;border-top:1px solid #eee">` + rows.String() + `</table></td></tr></table></td></tr></table></body></html>`
}

func (s *Service) httpClientFor(rawProxy string) (*http.Client, error) {
	rawProxy = strings.TrimSpace(rawProxy)
	if rawProxy == "" {
		return s.httpClient, nil
	}
	parsed, err := url.Parse(rawProxy)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy url: %w", err)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "socks5", "socks5h":
		addr := parsed.Host
		if parsed.Port() == "" {
			addr = net.JoinHostPort(parsed.Hostname(), "1080")
		}
		var auth *xproxy.Auth
		if parsed.User != nil {
			password, _ := parsed.User.Password()
			auth = &xproxy.Auth{User: parsed.User.Username(), Password: password}
		}
		// Use a bounded forward dialer and propagate the request context so a
		// blackholed proxy cannot block the single notification worker forever.
		// The x/net SOCKS5 dialer implements ContextDialer on its concrete type;
		// its deprecated Dial method would ignore ctx and use context.Background.
		dialer, err := xproxy.SOCKS5("tcp", addr, auth, &net.Dialer{Timeout: 10 * time.Second})
		if err != nil {
			return nil, err
		}
		// These clients are created per notification and must not leave idle
		// connections (and their read-loop goroutines) behind after the request.
		return &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				if contextDialer, ok := dialer.(xproxy.ContextDialer); ok {
					return contextDialer.DialContext(ctx, network, address)
				}
				return dialer.Dial(network, address)
			},
		}}, nil
	case "http", "https":
		return &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(parsed), DisableKeepAlives: true}}, nil
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q", parsed.Scheme)
	}
}

func (s *Service) sendTelegram(ctx context.Context, cfg domain.TelegramConfig, event domain.NotificationEvent) error {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.telegram.org"
	}
	token := strings.TrimSpace(cfg.Token)
	chatID := strings.TrimSpace(cfg.ChatID)
	endpoint := baseURL + "/bot" + token + "/sendMessage"
	payload, _ := json.Marshal(map[string]any{"chat_id": chatID, "text": eventText(event), "disable_web_page_preview": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client, err := s.httpClientFor(cfg.ProxyURL)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("telegram request failed: %s", redactSecret(err.Error(), token))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram HTTP %d: %s", resp.StatusCode, truncateErrorText(redactSecret(strings.TrimSpace(string(body)), token), 300))
	}
	return nil
}

// truncateErrorText keeps remote error bodies short before they are stored in
// job/outbox errors and shown in the UI.
func truncateErrorText(text string, max int) string {
	if max <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}

func redactSecret(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "***")
}

func (s *Service) sendWebhook(ctx context.Context, cfg domain.WebhookConfig, event domain.NotificationEvent) error {
	payload, err := json.Marshal(map[string]any{
		"id":         event.ID,
		"type":       event.Type,
		"title":      event.Title,
		"summary":    event.Summary,
		"fields":     event.Fields,
		"created_at": event.CreatedAt,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(cfg.URL), strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "CDT-Guard/1.0")
	if cfg.Secret != "" {
		mac := hmac.New(sha256.New, []byte(cfg.Secret))
		_, _ = mac.Write(payload)
		req.Header.Set("X-CDT-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook HTTP %d: %s", resp.StatusCode, truncateErrorText(strings.TrimSpace(string(body)), 300))
	}
	return nil
}

func eventText(event domain.NotificationEvent) string {
	var builder strings.Builder
	builder.WriteString("[CDT Guard] ")
	builder.WriteString(event.Title)
	builder.WriteByte('\n')
	builder.WriteString(event.Summary)
	keys := make([]string, 0, len(event.Fields))
	for k := range event.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		builder.WriteByte('\n')
		builder.WriteString(key)
		builder.WriteString(": ")
		builder.WriteString(event.Fields[key])
	}
	return builder.String()
}
