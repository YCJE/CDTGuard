package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/BurntSushi/toml"
	"golang.org/x/term"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/engine"
	"cdtguard/internal/httpapi"
	"cdtguard/internal/notify"
	"cdtguard/internal/security"
	"cdtguard/internal/store"
	"cdtguard/internal/web"
)

var (
	version = "dev"
	commit  = "unknown"
	builtAt = "unknown"
)

type fileConfig struct {
	Listen         string   `toml:"listen"`
	DataDir        string   `toml:"data_dir"`
	TrustedProxies []string `toml:"trusted_proxies"`
	InitialMode    string   `toml:"initial_mode"`
}

type resolvedConfig struct {
	Listen         string
	DataDir        string
	TrustedProxies []string
	InitialMode    string
	ConfigPath     string
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		args = args[1:]
	}
	switch command {
	case "admin":
		if len(args) == 0 || args[0] != "reset-password" {
			fmt.Fprintln(os.Stderr, "用法: cdt-guard admin reset-password [--data DIR] [--config FILE] [--stdin]")
			return 2
		}
		return runResetPassword(args[1:])
	case "setup-token":
		return runSetupToken(args)
	case "serve":
		return runServe(args)
	case "migrate":
		return runMigrate(args)
	case "healthcheck":
		return runHealthcheck(args)
	case "version":
		fmt.Printf("cdt-guard %s (%s, %s, %s/%s)\n", version, commit, builtAt, runtime.GOOS, runtime.GOARCH)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %q\n", command)
		return 2
	}
}

func commonFlags(fs *flag.FlagSet) (configPath, dataDir *string) {
	configPath = fs.String("config", "", "path to config.toml")
	dataDir = fs.String("data", "", "data directory")
	return
}

func resolveConfig(fs *flag.FlagSet, configPath, dataDir, listenOverride string) (resolvedConfig, error) {
	cfg := resolvedConfig{Listen: "127.0.0.1:43210", DataDir: "./data"}
	path := strings.TrimSpace(configPath)
	if path == "" {
		path = strings.TrimSpace(os.Getenv("CDT_GUARD_CONFIG"))
	}
	if path == "" {
		for _, candidate := range []string{"/etc/cdt-guard/config.toml", "config.toml"} {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				path = candidate
				break
			}
		}
	}
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) && os.Getenv("CDT_GUARD_CONFIG") == "" && configPath == "" {
				// default candidates are optional
			} else {
				return cfg, fmt.Errorf("read config %s: %w", path, err)
			}
		} else {
			var fc fileConfig
			if _, err = toml.Decode(string(raw), &fc); err != nil {
				return cfg, fmt.Errorf("parse config %s: %w", path, err)
			}
			if strings.TrimSpace(fc.Listen) != "" {
				cfg.Listen = strings.TrimSpace(fc.Listen)
			}
			if strings.TrimSpace(fc.DataDir) != "" {
				cfg.DataDir = strings.TrimSpace(fc.DataDir)
			}
			cfg.TrustedProxies = fc.TrustedProxies
			cfg.InitialMode = strings.ToLower(strings.TrimSpace(fc.InitialMode))
			cfg.ConfigPath = path
		}
	}
	if v := strings.TrimSpace(os.Getenv("CDT_GUARD_LISTEN")); v != "" {
		cfg.Listen = v
	}
	if v := strings.TrimSpace(os.Getenv("CDT_GUARD_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}
	// Explicit flags win over config/env.
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["listen"] {
		cfg.Listen = listenOverride
	}
	if set["data"] {
		cfg.DataDir = dataDir
	}
	if set["config"] {
		cfg.ConfigPath = configPath
	}
	return cfg, nil
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	configPath, dataDir := commonFlags(fs)
	listen := fs.String("listen", "", "HTTP listen address")
	workers := fs.Int("workers", envInt("CDT_GUARD_WORKERS", 4), "background worker count")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := resolveConfig(fs, *configPath, *dataDir, *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		logger.Error("open data store", "error", err)
		return 1
	}
	defer st.Close()

	if _, tokenErr := httpapi.EnsureSetupToken(context.Background(), st, cfg.DataDir); tokenErr != nil {
		logger.Error("initialize setup token", "error", tokenErr)
		return 1
	}

	provider := aliyun.NewClient()
	eng := engine.New(st, provider, notify.New(), logger, *workers)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	eng.Start(ctx)

	api := httpapi.New(st, eng, provider, web.FS(), logger, httpapi.Config{TrustedProxies: cfg.TrustedProxies, InitialMode: cfg.InitialMode}, httpapi.BuildInfo{Version: version, Commit: commit, BuiltAt: builtAt})
	server := &http.Server{
		Addr: cfg.Listen, Handler: api.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		// Discovery/verification handlers may call the Aliyun API with retries;
		// allow enough write time so a slow upstream does not truncate responses.
		WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20,
	}
	serveErrCh := make(chan error, 1)
	go func() {
		logger.Info("CDT Guard started", "listen", cfg.Listen, "version", version, "data_dir", cfg.DataDir, "trusted_proxies", cfg.TrustedProxies)
		serveErr := server.ListenAndServe()
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("HTTP server stopped", "error", serveErr)
			serveErrCh <- serveErr
			stop()
			return
		}
		serveErrCh <- nil
	}()
	<-ctx.Done()
	shutdownHTTPServer(server, 10*time.Second, logger)
	serveErr := <-serveErrCh
	logger.Info("CDT Guard stopped")
	if serveErr != nil {
		return 1
	}
	return 0
}

// shutdownHTTPServer drains in-flight requests up to timeout and forces open
// connections closed if the deadline expires, so Serve/ListenAndServe always exits.
func shutdownHTTPServer(server *http.Server, timeout time.Duration, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("graceful shutdown deadline exceeded, forcing connection close", "error", err)
		_ = server.Close()
	}
}

func runMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	configPath, dataDir := commonFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := resolveConfig(fs, *configPath, *dataDir, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	st, err := store.OpenCLI(cfg.DataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate failed:", err)
		return 1
	}
	defer st.Close()
	fmt.Println("数据库迁移完成:", cfg.DataDir)
	return 0
}

func runHealthcheck(args []string) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	configPath, dataDir := commonFlags(fs)
	listen := fs.String("listen", "", "HTTP listen address")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := resolveConfig(fs, *configPath, *dataDir, *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(healthcheckURL(cfg.Listen))
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		fmt.Fprintln(os.Stderr, "healthcheck failed")
		return 1
	}
	resp.Body.Close()
	return 0
}

// healthcheckURL probes the same address the server listens on. Wildcard
// listeners are mapped to loopback; specific bind addresses (for example a
// private IP or ::1) are dialed directly instead of assuming 127.0.0.1.
func healthcheckURL(listen string) string {
	listen = strings.TrimSpace(listen)
	if strings.HasPrefix(listen, ":") {
		return "http://127.0.0.1" + listen + "/healthz"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		if strings.HasPrefix(listen, "[") && strings.HasSuffix(listen, "]") {
			return "http://" + listen + ":43210/healthz"
		}
		return "http://127.0.0.1:43210/healthz"
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func runSetupToken(args []string) int {
	fs := flag.NewFlagSet("setup-token", flag.ContinueOnError)
	configPath, dataDir := commonFlags(fs)
	rotate := fs.Bool("rotate", false, "always generate a new token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := resolveConfig(fs, *configPath, *dataDir, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	st, err := store.OpenCLI(cfg.DataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open store:", err)
		return 1
	}
	defer st.Close()
	var token string
	if *rotate {
		token, err = httpapi.RotateSetupToken(context.Background(), st, cfg.DataDir)
	} else {
		token, err = httpapi.EnsureSetupToken(context.Background(), st, cfg.DataDir)
		if err == nil && token == "" {
			err = errors.New("系统已经初始化；如忘记密码请执行 cdt-guard admin reset-password")
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(token)
	return 0
}

func runResetPassword(args []string) int {
	fs := flag.NewFlagSet("admin reset-password", flag.ContinueOnError)
	configPath, dataDir := commonFlags(fs)
	fromStdin := fs.Bool("stdin", false, "read the new password from stdin (for automation)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := resolveConfig(fs, *configPath, *dataDir, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	password, err := readNewPassword(os.Stdin, os.Stdout, *fromStdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := security.ValidatePassword(password); err != nil {
		fmt.Fprintf(os.Stderr, "密码长度需为 %d～%d 个字符\n", security.MinPasswordLength, security.MaxPasswordLength)
		return 1
	}
	st, err := store.OpenCLI(cfg.DataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open store:", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	if err = st.ResetAdminPassword(ctx, password); err != nil {
		fmt.Fprintln(os.Stderr, "重置密码失败:", err)
		return 1
	}
	_ = os.Remove(filepath.Join(cfg.DataDir, "setup.token"))
	_ = st.RecordAudit(ctx, domain.AuditLog{Actor: "cli", Action: "password_reset_cli", TargetType: "admin", Summary: "本机 CLI 重置管理员密码，所有登录会话已失效"})
	fmt.Printf("管理员密码已重置（数据目录: %s），所有登录会话已失效。\n", cfg.DataDir)
	return 0
}

func readNewPassword(in *os.File, out io.Writer, fromStdin bool) (string, error) {
	fd := int(in.Fd())
	if fromStdin || !term.IsTerminal(fd) {
		reader := bufio.NewReader(in)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if strings.TrimSpace(line) == "" {
			return "", errors.New("未从 stdin 读取到密码")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	fmt.Fprint(out, "请输入新的管理员密码（至少 10 位）: ")
	first, err := term.ReadPassword(fd)
	fmt.Fprintln(out)
	if err != nil {
		return "", err
	}
	fmt.Fprint(out, "请再次输入新密码: ")
	second, err := term.ReadPassword(fd)
	fmt.Fprintln(out)
	if err != nil {
		return "", err
	}
	if string(first) != string(second) {
		return "", errors.New("两次输入的密码不一致")
	}
	return string(first), nil
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	var n int
	if _, err := fmt.Sscanf(raw, "%d", &n); err == nil && n > 0 {
		return n
	}
	return fallback
}
