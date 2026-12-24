#!/usr/bin/env bash
# CDT Guard — one-click installer & manager for Linux + systemd (amd64 / arm64)
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash
#   curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --mode single
#   sudo ./install.sh --mode multi --access domain --domain panel.example.com --email you@example.com
#   sudo ./install.sh --from-file ./cdt-guard_1.0.0_linux_amd64.tar.gz --sha256 <hex>
#   sudo ./install.sh --reconfigure-access
#   curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --uninstall [--purge]
#
# Interactive installs (when a terminal is available) ask for panel mode and
# access method: a domain with automatic Nginx + Let's Encrypt HTTPS, or direct
# local/IP HTTP access. After installation, run `sudo cdt-guard` to open the
# management menu (status, restart, logs, access mode, upgrade, uninstall, etc).
#
# Environment overrides:
#   CDT_GUARD_REPO=owner/repo            GitHub repository for release downloads
#   CDT_GUARD_VERSION=1.0.0              Release version (default: latest)
#   CDT_GUARD_DOWNLOAD_BASE=https://...  Full directory URL containing the release assets
#   CDT_GUARD_DOMAIN=panel.example.com   Domain for automatic HTTPS
#   CDT_GUARD_EMAIL=you@example.com      Let's Encrypt notification email (optional)
#   CDT_GUARD_ALLOW_UNVERIFIED=1         Local --from-file only: skip checksum if no sidecar exists (not recommended)
#
# Security notes:
#   - Release archives are always verified against checksums.txt for remote installs.
#   - Domain mode forces the panel backend to 127.0.0.1 and exposes it only via HTTPS.
#   - Local mode uses plain HTTP; use a firewall or SSH tunnel if not using a domain.

set -euo pipefail

APP="cdt-guard"
SERVICE="${APP}.service"
SERVICE_USER="cdt-guard"
SERVICE_GROUP="cdt-guard"
INSTALL_DIR="/opt/cdt-guard"
BIN_DIR="${INSTALL_DIR}/bin"
BIN="${BIN_DIR}/cdt-guard"
MENU_BIN="${BIN_DIR}/cdt-guard-menu"
INSTALLER_COPY="${INSTALL_DIR}/install.sh"
DATA_DIR="/var/lib/cdt-guard"
CONFIG_DIR="/etc/cdt-guard"
CONFIG_FILE="${CONFIG_DIR}/config.toml"
DOMAIN_FILE="${CONFIG_DIR}/domain"
UNIT_FILE="/etc/systemd/system/${SERVICE}"
BACKUP_DIR="/var/backups/cdt-guard"
ACME_WEBROOT="/var/www/cdt-guard-acme"
REPO="${CDT_GUARD_REPO:-YCJE/CDTGuard}"
VERSION="${CDT_GUARD_VERSION:-latest}"
DOWNLOAD_BASE="${CDT_GUARD_DOWNLOAD_BASE:-}"
ALLOW_UNVERIFIED="${CDT_GUARD_ALLOW_UNVERIFIED:-0}"

MODE="single"
MODE_SET=0
ACCESS=""
DOMAIN="${CDT_GUARD_DOMAIN:-}"
EMAIL="${CDT_GUARD_EMAIL:-}"
LISTEN=""
EXPLICIT_ACCESS_CHANGE=0
TRUSTED_PROXIES=()
ARCHIVE=""
EXPECTED_SHA=""
ACTION="install"
PURGE=0
NON_INTERACTIVE=0

TTY_FD=""
LISTEN_HOST=""
LISTEN_PORT=""
BACKEND_PORT=""
EFFECTIVE_LISTEN=""
EFFECTIVE_PROXIES=()
NGINX_CONF=""
NGINX_LINK=""

log()  { printf '[cdt-guard] %s\n' "$*"; }
warn() { printf '[cdt-guard] WARN: %s\n' "$*" >&2; }
die()  { printf '[cdt-guard] ERROR: %s\n' "$*" >&2; exit 1; }
require_arg() { [[ $# -ge 2 ]] || die "$1 requires a value"; }

usage() {
  cat <<'EOF'
CDT Guard 安装与管理脚本

用法:
  curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash
  sudo bash install.sh [选项]

安装选项:
  --mode single|multi        面板初始模式（默认 single，可稍后在设置中切换）
  --access local|domain      面板访问方式：本地/IP HTTP 或 域名自动 HTTPS
  --domain DOMAIN            绑定域名（隐含 --access domain）
  --email EMAIL              Let's Encrypt 通知邮箱（可留空）
  --listen ADDR              监听地址（本地默认 127.0.0.1:43210；域名模式后端强制 127.0.0.1）
  --trusted-proxy CIDR       信任来自该代理 CIDR 的转发头（可重复指定）
  --non-interactive          不询问交互问题，使用默认值/参数（自动化安装）
  --version X.Y.Z            安装/升级指定版本（默认 latest）
  --from-file PATH|URL       从本地/远端发布包安装（需校验 --sha256 或同目录 checksums.txt）
  --sha256 HEX               --from-file 的预期 SHA-256

管理选项:
  --reconfigure-access       仅修改面板访问方式（域名 HTTPS / 本地 IP），不重新安装程序
  --uninstall                停止并移除服务、程序与 Nginx 站点（数据保留）
  --purge                    与 --uninstall 一起使用：同时删除数据、配置、备份与证书
  -h, --help                 显示帮助

安装后管理:
  sudo cdt-guard             打开交互式管理菜单（状态/重启/日志/访问方式/升级/卸载/密码/令牌）
  sudo cdt-guard status      查看状态、访问地址与初始化令牌
  sudo cdt-guard reconfigure 修改域名 HTTPS 或本地访问方式
  sudo cdt-guard upgrade     升级面板
  sudo cdt-guard uninstall   卸载面板（--purge 彻底删除）

示例:
  # 交互式安装：自动询问单机/多机以及域名 HTTPS 或本地访问
  curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash

  # 自动化安装（域名 + 自动 Nginx + Let's Encrypt）
  sudo bash install.sh --non-interactive --mode single --access domain --domain panel.example.com --email you@example.com

  # 自动化安装（本地 SSH 隧道访问）
  sudo bash install.sh --non-interactive --mode single --access local --listen 127.0.0.1:43210

  # 无本地脚本时卸载（数据保留）
  curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --uninstall
  curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --uninstall --purge
EOF
}

normalize_domain() {
  local value="$1"
  value="${value//[[:space:]]/}"
  value="${value,,}"
  value="${value%.}"
  printf '%s' "$value"
}

validate_domain() {
  local value="$1"
  (( ${#value} <= 253 )) || return 1
  [[ "$value" =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{1,62}$ ]]
}

validate_email() {
  local value="$1"
  [[ "$value" =~ ^[^[:space:]@]+@[^[:space:]@]+\.[^[:space:]@]+$ ]]
}

parse_listen() {
  local addr="$1" port=""
  LISTEN_HOST=""
  LISTEN_PORT=""
  if [[ "$addr" =~ ^\[([0-9A-Fa-f:.]+)\]:([0-9]{1,5})$ ]]; then
    LISTEN_HOST="[${BASH_REMATCH[1]}]"
    port="${BASH_REMATCH[2]}"
  elif [[ "$addr" =~ ^([A-Za-z0-9._-]*):([0-9]{1,5})$ ]]; then
    LISTEN_HOST="${BASH_REMATCH[1]}"
    port="${BASH_REMATCH[2]}"
  else
    return 1
  fi
  [[ "$port" =~ ^[0-9]+$ ]] || return 1
  (( 10#$port >= 1 && 10#$port <= 65535 )) || return 1
  LISTEN_PORT="$((10#$port))"
  return 0
}

is_loopback_host() {
  local host="${1:-}"
  host="${host#[}"
  host="${host%]}"
  host="${host,,}"
  [[ "$host" == "localhost" || "$host" == "::1" || "$host" == 127.* ]]
}

add_proxy_unique() {
  local candidate="$1" existing=""
  if [[ ${#EFFECTIVE_PROXIES[@]} -gt 0 ]]; then
    for existing in "${EFFECTIVE_PROXIES[@]}"; do
      [[ "$existing" == "$candidate" ]] && return 0
    done
  fi
  EFFECTIVE_PROXIES+=("$candidate")
}

toml_array_for_effective() {
  local out="[" sep="" p
  if [[ ${#EFFECTIVE_PROXIES[@]} -gt 0 ]]; then
    for p in "${EFFECTIVE_PROXIES[@]}"; do
      out="${out}${sep}\"${p}\""
      sep=", "
    done
  fi
  out="${out}]"
  printf '%s' "$out"
}

setup_tty() {
  TTY_FD=""
  if [[ -t 0 ]]; then
    TTY_FD=0
  elif [[ -e /dev/tty ]] && ( : < /dev/tty ) 2>/dev/null && ( : > /dev/tty ) 2>/dev/null; then
    exec 3<>/dev/tty 2>/dev/null || true
    TTY_FD=3
  fi
}

interactive_enabled() {
  [[ -n "$TTY_FD" && "$NON_INTERACTIVE" -eq 0 ]]
}

prompt() {
  local __out="$1" __text="$2" __default="${3:-}" __answer=""
  if [[ -z "$TTY_FD" ]]; then
    printf -v "$__out" '%s' "$__default"
    return 0
  fi
  if [[ -n "$__default" ]]; then
    printf '%s [%s]: ' "$__text" "$__default" >&2
  else
    printf '%s: ' "$__text" >&2
  fi
  if [[ "$TTY_FD" == "0" ]]; then
    IFS= read -r __answer || __answer=""
  else
    IFS= read -r __answer <&3 || __answer=""
  fi
  __answer="${__answer%$'\r'}"
  if [[ -z "$__answer" ]]; then
    __answer="$__default"
  fi
  printf -v "$__out" '%s' "$__answer"
}

need_root() {
  [[ "$(id -u)" -eq 0 ]] || die "please run as root (for example: sudo bash install.sh ...)"
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

config_get() {
  local key="$1"
  [[ -f "$CONFIG_FILE" ]] || return 0
  awk -v key="$key" '
    $0 ~ "^[[:space:]]*" key "[[:space:]]*=" {
      line=$0; sub("^[^=]*=", "", line);
      sub(/^[[:space:]]+/, "", line); sub(/[[:space:]]+$/, "", line);
      if (line ~ /^".*"$/) line=substr(line,2,length(line)-2);
      print line; exit
    }' "$CONFIG_FILE" 2>/dev/null || true
}

# validate_safe_data_dir checks an absolute path is suitable for panel data and
# safe to pass to chown/rm/tar without touching system directories or /home.
validate_safe_data_dir() {
  local p="$1"
  [[ "$p" == /* && ${#p} -le 200 && "$p" != *[$' \t\r\n']* ]] || return 1
  [[ "$p" != "/" ]] || return 1
  case "/$p/" in *"/../"*) return 1 ;; esac
  case "$p" in
    /etc|/etc/*|/usr|/usr/*|/bin|/bin/*|/sbin|/sbin/*|/lib|/lib/*|/lib64|/lib64/*|/boot|/dev|/proc|/sys|/var|/var/lib|/opt|/opt/cdt-guard|/opt/cdt-guard/*|/home|/home/*|/root|/root/*) return 1 ;;
  esac
  return 0
}

runtime_data_dir() {
  local raw="" d=""
  raw="$(config_get data_dir || true)"
  if [[ -n "$raw" ]] && validate_safe_data_dir "$raw"; then
    d="${raw%/}"
    printf '%s' "$d"
    return 0
  fi
  if [[ -n "$raw" ]]; then
    warn "忽略 config.toml 中不安全或不受支持的 data_dir（$raw），使用默认 ${DATA_DIR}"
  fi
  printf '%s' "$DATA_DIR"
}

# disable_cert_renewal removes only certbot's renewal descriptor so timer runs stop
# retrying HTTP-01 for domains no longer served, while keeping cert files on disk.
disable_cert_renewal() {
  local domain="${1:-}"
  [[ -n "$domain" ]] || return 0
  if [[ "$domain" =~ ^[a-z0-9][a-z0-9.-]{0,252}$ ]]; then
    rm -f "/etc/letsencrypt/renewal/${domain}.conf" 2>/dev/null || true
  fi
}

# purge_managed_certs deletes every cert lineage recorded by this installer.
purge_managed_certs() {
  [[ "$PURGE" -eq 1 ]] || return 0
  command -v certbot >/dev/null 2>&1 || return 0
  local names="" d=""
  if [[ -f "${CONFIG_DIR}/domain" ]]; then
    d="$(tr -d '[:space:]' < "${CONFIG_DIR}/domain" || true)"
    [[ -n "$d" ]] && names="${d}"$'\n'
  fi
  if [[ -f "${CONFIG_DIR}/cert-names" ]]; then
    names="${names}$(cat "${CONFIG_DIR}/cert-names" 2>/dev/null || true)"$'\n'
  fi
  local seen=" "
  while IFS= read -r d; do
    [[ -n "$d" ]] || continue
    [[ "$d" =~ ^[a-z0-9][a-z0-9.-]{0,252}$ ]] || continue
    case "$seen" in *" ${d} "*) continue ;; esac
    seen="${seen}${d} "
    certbot delete --cert-name "$d" --non-interactive >/dev/null 2>&1 || true
  done <<< "$names"
}

read_existing_proxies() {
  [[ -f "$CONFIG_FILE" ]] || return 0
  awk '
    /^[[:space:]]*trusted_proxies[[:space:]]*=/ { in_arr=1 }
    in_arr==1 {
      buf = buf " " $0
      if ($0 ~ /\]/) { print buf; exit }
    }
  ' "$CONFIG_FILE" 2>/dev/null | awk '{
    s=$0
    while (match(s, /"[^"]*"/)) {
      print substr(s, RSTART+1, RLENGTH-2)
      s=substr(s, RSTART+RLENGTH)
    }
  }'
}

detect_nginx_site_paths() {
  if [[ -d /etc/nginx/sites-available && -d /etc/nginx/sites-enabled ]]; then
    NGINX_CONF="/etc/nginx/sites-available/cdt-guard.conf"
    NGINX_LINK="/etc/nginx/sites-enabled/cdt-guard.conf"
  elif [[ -d /etc/nginx/http.d ]]; then
    NGINX_CONF="/etc/nginx/http.d/cdt-guard.conf"
    NGINX_LINK=""
  else
    NGINX_CONF="/etc/nginx/conf.d/cdt-guard.conf"
    NGINX_LINK=""
  fi
}

remove_nginx_site() {
  local f target
  for f in /etc/nginx/sites-enabled/cdt-guard.conf /etc/nginx/sites-available/cdt-guard.conf /etc/nginx/conf.d/cdt-guard.conf /etc/nginx/http.d/cdt-guard.conf; do
    if [[ -L "$f" ]]; then
      target="$(readlink "$f" 2>/dev/null || true)"
      case "$target" in
        cdt-guard.conf|*/cdt-guard.conf) rm -f "$f" 2>/dev/null || true ;;
      esac
    elif [[ -f "$f" ]] && grep -q "Managed by CDT Guard installer" "$f" 2>/dev/null; then
      rm -f "$f" 2>/dev/null || true
    fi
  done
  if command -v nginx >/dev/null 2>&1; then
    if nginx -t >/dev/null 2>&1; then
      if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet nginx 2>/dev/null; then
        systemctl reload nginx >/dev/null 2>&1 || true
      fi
    fi
  fi
}

install_nginx_config() {
  local content_file="$1" backup="" temp_backup=0
  if [[ -z "$NGINX_CONF" ]]; then
    detect_nginx_site_paths
  fi
  install -d -m 0755 "$(dirname "$NGINX_CONF")" || return 1
  if [[ -f "$NGINX_CONF" ]]; then
    if grep -q "Managed by CDT Guard installer" "$NGINX_CONF" 2>/dev/null; then
      backup="$(mktemp)" || return 1
      temp_backup=1
      cp -p "$NGINX_CONF" "$backup" || { rm -f "$backup" 2>/dev/null || true; return 1; }
    else
      backup="${NGINX_CONF}.bak.$(date +%Y%m%d-%H%M%S)"
      cp -p "$NGINX_CONF" "$backup" || return 1
      warn "已备份现有 Nginx 配置到 ${backup}"
    fi
  fi
  if ! install -m 0644 "$content_file" "$NGINX_CONF"; then
    if [[ -n "$backup" && -f "$backup" ]]; then cp -p "$backup" "$NGINX_CONF" 2>/dev/null || true; fi
    if [[ "$temp_backup" -eq 1 && -n "$backup" ]]; then rm -f "$backup" 2>/dev/null || true; fi
    return 1
  fi
  if [[ -n "$NGINX_LINK" ]]; then
    install -d -m 0755 "$(dirname "$NGINX_LINK")" || return 1
    ln -sf "$NGINX_CONF" "$NGINX_LINK" || return 1
  fi
  if ! nginx -t >/dev/null 2>&1; then
    nginx -t >&2 || true
    if [[ -n "$backup" && -f "$backup" ]]; then
      cp -p "$backup" "$NGINX_CONF" 2>/dev/null || true
    else
      rm -f "$NGINX_CONF" 2>/dev/null || true
      if [[ -n "$NGINX_LINK" ]]; then rm -f "$NGINX_LINK" 2>/dev/null || true; fi
    fi
    if [[ "$temp_backup" -eq 1 && -n "$backup" ]]; then rm -f "$backup" 2>/dev/null || true; fi
    return 1
  fi
  if [[ "$temp_backup" -eq 1 && -n "$backup" ]]; then rm -f "$backup" 2>/dev/null || true; fi
  return 0
}

reload_nginx() {
  if systemctl is-active --quiet nginx 2>/dev/null; then
    systemctl reload nginx || return 1
  else
    systemctl enable --now nginx >/dev/null 2>&1 || return 1
  fi
  return 0
}

open_firewall_port() {
  local port="$1" svc=""
  if command -v ufw >/dev/null 2>&1; then
    if [[ "$(ufw status 2>/dev/null || true)" == *"Status: active"* ]]; then
      if ufw allow "${port}/tcp" >/dev/null 2>&1; then
        log "已放行防火墙端口 ${port}/tcp (ufw)"
      fi
    fi
  fi
  if command -v firewall-cmd >/dev/null 2>&1; then
    if firewall-cmd --state >/dev/null 2>&1; then
      case "$port" in
        80) svc="http" ;;
        443) svc="https" ;;
      esac
      if [[ -n "$svc" ]]; then
        firewall-cmd --permanent --add-service="$svc" >/dev/null 2>&1 || true
      else
        firewall-cmd --permanent --add-port="${port}/tcp" >/dev/null 2>&1 || true
      fi
      firewall-cmd --reload >/dev/null 2>&1 || true
      log "已放行防火墙端口 ${port}/tcp (firewalld)"
    fi
  fi
}

enable_selinux_proxy() {
  if command -v getenforce >/dev/null 2>&1 && [[ "$(getenforce 2>/dev/null || true)" == "Enforcing" ]]; then
    if command -v setsebool >/dev/null 2>&1; then
      setsebool -P httpd_can_network_connect 1 >/dev/null 2>&1 || warn "设置 SELinux httpd_can_network_connect 失败，Nginx 反向代理可能被拒绝"
    fi
  fi
}

# verify_acme_local confirms Nginx is actually serving our webroot challenge on
# port 80 for this Host before certbot is called. Catches conflicting server_name
# blocks or nginx.conf include layouts that never load our config file.
verify_acme_local() {
  local domain="$1" acme_dir="$2"
  local token_dir="${acme_dir}/.well-known/acme-challenge"
  local name="cdt-selftest-$$-${RANDOM}" expected="cdt-ok-${RANDOM}-$$" got="" _
  mkdir -p "$token_dir" || return 1
  printf '%s' "$expected" > "${token_dir}/${name}" || return 1
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    got="$(curl -fsS --noproxy '*' --max-time 5 -H "Host: ${domain}" "http://127.0.0.1/.well-known/acme-challenge/${name}" 2>/dev/null || true)"
    if [[ "$got" == "$expected" ]]; then
      rm -f "${token_dir}/${name}" 2>/dev/null || true
      return 0
    fi
    sleep 1
  done
  rm -f "${token_dir}/${name}" 2>/dev/null || true
  return 1
}

# verify_https_local confirms Nginx actually bound port 443 and serves a valid
# certificate for the domain (nginx -t and async reload cannot prove bind success).
verify_https_local() {
  local domain="$1" code=""
  local _i
  for _i in 1 2 3 4 5 6 7 8 9 10; do
    code="$(curl -sS -o /dev/null -w '%{http_code}' --noproxy '*' --max-time 5 --resolve "${domain}:443:127.0.0.1" "https://${domain}/healthz" 2>/dev/null || true)"
    if [[ "$code" == "200" ]]; then
      return 0
    fi
    sleep 1
  done
  return 1
}

install_nginx_certbot() {
  if ! command -v nginx >/dev/null 2>&1 || ! command -v certbot >/dev/null 2>&1 || ! command -v curl >/dev/null 2>&1; then
    log "正在安装 Nginx、Certbot 与 curl ..."
    if command -v apt-get >/dev/null 2>&1; then
      DEBIAN_FRONTEND=noninteractive apt-get update -y >/dev/null || return 1
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends nginx certbot curl >/dev/null || return 1
    elif command -v dnf >/dev/null 2>&1; then
      if ! dnf install -y nginx certbot curl >/dev/null 2>&1; then
        dnf install -y epel-release >/dev/null 2>&1 || true
        dnf install -y nginx certbot curl >/dev/null || return 1
      fi
    elif command -v yum >/dev/null 2>&1; then
      if ! yum install -y nginx certbot curl >/dev/null 2>&1; then
        yum install -y epel-release >/dev/null 2>&1 || true
        yum install -y nginx certbot curl >/dev/null || return 1
      fi
    elif command -v apk >/dev/null 2>&1; then
      apk add --no-cache nginx certbot curl >/dev/null || return 1
    elif command -v zypper >/dev/null 2>&1; then
      zypper --non-interactive install -y nginx certbot curl >/dev/null || return 1
    else
      warn "未识别的包管理器，请手动安装 nginx、certbot 与 curl"
      return 1
    fi
  fi
  command -v nginx >/dev/null 2>&1 || { warn "nginx 安装失败"; return 1; }
  command -v certbot >/dev/null 2>&1 || { warn "certbot 安装失败"; return 1; }
  command -v curl >/dev/null 2>&1 || { warn "curl 安装失败"; return 1; }
  return 0
}

configure_domain_https() {
  local domain="$1" email="$2" backend_port="$3"
  local acme="$ACME_WEBROOT" cert_dir tmp_cfg ipv6_80="" ipv6_443=""
  install_nginx_certbot || return 1
  detect_nginx_site_paths
  mkdir -p "$acme" || return 1
  chmod 0755 "$acme" || return 1
  remove_nginx_site || true
  open_firewall_port 80 || true
  open_firewall_port 443 || true
  enable_selinux_proxy || true
  if [[ -s /proc/net/if_inet6 ]]; then
    ipv6_80="    listen [::]:80;"
    ipv6_443="    listen [::]:443 ssl http2;"
  fi
  tmp_cfg="$(mktemp)" || return 1
  cat > "$tmp_cfg" <<EOF || { rm -f "$tmp_cfg"; return 1; }
# Managed by CDT Guard installer. Use "sudo cdt-guard reconfigure" to change access mode.
server {
    listen 80;
${ipv6_80}
    server_name ${domain};

    location ^~ /.well-known/acme-challenge/ {
        root ${acme};
        default_type text/plain;
    }

    location / {
        return 404;
    }
}
EOF
  if ! install_nginx_config "$tmp_cfg"; then
    rm -f "$tmp_cfg"
    warn "Nginx HTTP 配置校验失败"
    return 1
  fi
  rm -f "$tmp_cfg"
  if ! reload_nginx; then
    warn "Nginx 启动或重载失败"
    remove_nginx_site || true
    return 1
  fi
  if ! verify_acme_local "$domain" "$acme"; then
    warn "本机 Nginx ACME 自检失败：80 端口未返回挑战文件（可能存在同名 server_name 冲突、Nginx include 未加载本配置，或 80 端口被其他服务占用）。"
    remove_nginx_site || true
    return 1
  fi
  if command -v getent >/dev/null 2>&1 && ! getent ahosts "$domain" >/dev/null 2>&1; then
    warn "域名 ${domain} 当前无法解析；请确认 DNS A/AAAA 记录已指向本机，否则证书申请可能失败。"
  fi
  log "正在通过 Let's Encrypt 申请证书（需要公网可访问本机 80 端口）..."
  local -a certbot_args=(certonly --webroot -w "$acme" -d "$domain" --cert-name "$domain" --non-interactive --agree-tos --keep-until-expiring --expand)
  if [[ -n "$email" ]]; then
    certbot_args+=(-m "$email" --no-eff-email)
  else
    certbot_args+=(--register-unsafely-without-email)
  fi
  if ! certbot "${certbot_args[@]}"; then
    warn "Certbot 申请证书失败；最近日志："
    tail -n 20 /var/log/letsencrypt/letsencrypt.log >&2 2>/dev/null || true
    remove_nginx_site || true
    return 1
  fi
  cert_dir="/etc/letsencrypt/live/${domain}"
  if [[ ! -s "${cert_dir}/fullchain.pem" || ! -s "${cert_dir}/privkey.pem" ]]; then
    warn "未找到证书文件: ${cert_dir}"
    remove_nginx_site || true
    return 1
  fi
  tmp_cfg="$(mktemp)" || return 1
  cat > "$tmp_cfg" <<EOF || { rm -f "$tmp_cfg"; return 1; }
# Managed by CDT Guard installer. Use "sudo cdt-guard reconfigure" to change access mode.
server {
    listen 80;
${ipv6_80}
    server_name ${domain};

    location ^~ /.well-known/acme-challenge/ {
        root ${acme};
        default_type text/plain;
    }

    location / {
        return 301 https://\$host\$request_uri;
    }
}

server {
    listen 443 ssl http2;
${ipv6_443}
    server_name ${domain};

    ssl_certificate     ${cert_dir}/fullchain.pem;
    ssl_certificate_key ${cert_dir}/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_prefer_server_ciphers off;
    ssl_session_cache shared:SSL:10m;
    ssl_session_timeout 1d;

    client_max_body_size 2m;
    gzip on;
    gzip_types text/css application/javascript application/json image/svg+xml;

    location / {
        proxy_pass http://127.0.0.1:${backend_port};
        proxy_http_version 1.1;
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_read_timeout 120s;
        proxy_send_timeout 120s;
    }
}
EOF
  if ! install_nginx_config "$tmp_cfg"; then
    rm -f "$tmp_cfg"
    warn "Nginx HTTPS 配置校验失败"
    remove_nginx_site || true
    return 1
  fi
  rm -f "$tmp_cfg"
  if ! reload_nginx; then
    warn "Nginx 重载失败"
    remove_nginx_site || true
    return 1
  fi
  if ! verify_https_local "$domain"; then
    warn "Nginx HTTPS 自检未通过（443 端口未返回有效 TLS 响应，可能被其他进程占用或重载未生效）。"
    remove_nginx_site || true
    return 1
  fi
  install -d -m 0755 /etc/letsencrypt/renewal-hooks/deploy || return 1
  cat > /etc/letsencrypt/renewal-hooks/deploy/cdt-guard-nginx.sh <<'EOF' || return 1
#!/bin/sh
# Validate configuration first and propagate reload failures to certbot.
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet nginx 2>/dev/null; then
  nginx -t && systemctl reload nginx
else
  nginx -t && nginx -s reload
fi
EOF
  chmod 0755 /etc/letsencrypt/renewal-hooks/deploy/cdt-guard-nginx.sh || return 1
  log "HTTPS 配置完成：https://${domain}"
  return 0
}

set_config_access() {
  local listen="$1" proxies_toml="$2" tmp="${CONFIG_FILE}.tmp.$$"
  if ! awk -v listen="$listen" -v proxies="$proxies_toml" '
    BEGIN { fl=0; fp=0; skip_t=0 }
    skip_t==1 { if ($0 ~ /\]/) skip_t=0; next }
    /^[[:space:]]*listen[[:space:]]*=/ && !fl { print "listen = \"" listen "\""; fl=1; next }
    /^[[:space:]]*trusted_proxies[[:space:]]*=/ && !fp {
      print "trusted_proxies = " proxies; fp=1
      if ($0 !~ /\]/) skip_t=1
      next
    }
    { print }
    END {
      if (!fl) print "listen = \"" listen "\""
      if (!fp) print "trusted_proxies = " proxies
    }
  ' "$CONFIG_FILE" > "$tmp"; then
    rm -f "$tmp" 2>/dev/null || true
    return 1
  fi
  chmod 0644 "$tmp" || { rm -f "$tmp" 2>/dev/null || true; return 1; }
  mv -f "$tmp" "$CONFIG_FILE" || { rm -f "$tmp" 2>/dev/null || true; return 1; }
  return 0
}

write_fresh_config() {
  local proxies_toml
  proxies_toml="$(toml_array_for_effective)"
  cat > "$CONFIG_FILE" <<EOF
# CDT Guard service configuration (read on start; restart service after editing).
# Application settings (pools, notifications, public access, admin password) live in the encrypted database via Web UI.

listen = "${EFFECTIVE_LISTEN}"
data_dir = "${DATA_DIR}"
initial_mode = "${MODE}"
# Only trust X-Forwarded-For / X-Forwarded-Proto from these proxy addresses.
# Domain mode automatically trusts the local Nginx proxy on loopback.
trusted_proxies = ${proxies_toml}
EOF
  chmod 0644 "$CONFIG_FILE"
}

print_access_urls() {
  if [[ -s "$DOMAIN_FILE" ]]; then
    printf '    https://%s\n' "$(tr -d '[:space:]' < "$DOMAIN_FILE")"
    return 0
  fi
  local listen host port ip ips
  local -a ip_list=()
  listen="$(config_get listen || true)"
  listen="${listen:-${EFFECTIVE_LISTEN:-127.0.0.1:43210}}"
  if [[ "$listen" =~ ^\[([0-9A-Fa-f:.]+)\]:([0-9]+)$ ]]; then
    host="[${BASH_REMATCH[1]}]"
    port="${BASH_REMATCH[2]}"
  elif [[ "$listen" =~ ^([A-Za-z0-9._-]*):([0-9]+)$ ]]; then
    host="${BASH_REMATCH[1]}"
    port="${BASH_REMATCH[2]}"
  else
    host="127.0.0.1"
    port="43210"
  fi
  if [[ -z "$host" || "$host" == "0.0.0.0" || "$host" == "::" || "$host" == "[::]" ]]; then
    ips="$(hostname -I 2>/dev/null || true)"
    if [[ -n "$ips" ]]; then
      read -r -a ip_list <<< "$ips" || true
      if [[ ${#ip_list[@]} -gt 0 ]]; then
        for ip in "${ip_list[@]}"; do
          if [[ "$ip" == *:* ]]; then
            printf '    http://[%s]:%s\n' "$ip" "$port"
          else
            printf '    http://%s:%s\n' "$ip" "$port"
          fi
        done
      fi
    fi
    printf '    http://127.0.0.1:%s（SSH 隧道）\n' "$port"
    printf '    SSH 隧道: ssh -N -L %s:127.0.0.1:%s <user>@<server>\n' "$port" "$port"
  elif is_loopback_host "$host"; then
    printf '    http://127.0.0.1:%s\n' "$port"
    printf '    SSH 隧道: ssh -N -L %s:127.0.0.1:%s <user>@<server>\n' "$port" "$port"
  else
    printf '    http://%s:%s\n' "$host" "$port"
  fi
}

resolve_access_settings() {
  local existing_domain="${1:-}" existing_listen="${2:-}"
  local answer="" default_choice="2" default_listen="" raw_listen="" p=""
  ACCESS="${ACCESS,,}"
  if [[ -z "$ACCESS" ]]; then
    if interactive_enabled; then
      if [[ -n "$existing_domain" ]]; then default_choice="1"; fi
      while true; do
        prompt answer "请选择面板访问方式：1) 域名 + 自动 HTTPS（Nginx + Let's Encrypt） 2) 本地/服务器 IP 直接访问（HTTP）" "$default_choice"
        case "${answer,,}" in
          1|domain|https) ACCESS="domain"; break ;;
          2|local|http) ACCESS="local"; break ;;
          *)
            if [[ -z "$TTY_FD" ]]; then ACCESS="local"; break; fi
            warn "请输入 1 或 2"
            ;;
        esac
      done
    else
      ACCESS="local"
    fi
  fi

  BACKEND_PORT=""
  if [[ "$ACCESS" == "domain" ]]; then
    if [[ -z "$DOMAIN" ]]; then
      if interactive_enabled; then
        while true; do
          prompt answer "请输入要绑定 HTTPS 的域名（例如 panel.example.com）" "$existing_domain"
          DOMAIN="$(normalize_domain "$answer")"
          if [[ -n "$DOMAIN" ]] && validate_domain "$DOMAIN"; then break; fi
          warn "域名格式无效，请输入完整域名（不含 http://、端口和路径）"
        done
      elif [[ -n "$existing_domain" ]]; then
        DOMAIN="$(normalize_domain "$existing_domain")"
      else
        die "域名模式需要 --domain（例如 --access domain --domain panel.example.com）"
      fi
    fi
    DOMAIN="$(normalize_domain "$DOMAIN")"
    validate_domain "$DOMAIN" || die "域名格式无效: ${DOMAIN}"

    EMAIL="${EMAIL//[[:space:]]/}"
    if [[ -z "$EMAIL" ]] && interactive_enabled; then
      while true; do
        prompt answer "Let's Encrypt 证书通知邮箱（可留空跳过）" ""
        EMAIL="${answer//[[:space:]]/}"
        if [[ -z "$EMAIL" ]] || validate_email "$EMAIL"; then break; fi
        warn "邮箱格式无效，请重新输入或直接回车跳过"
      done
    fi
    if [[ -n "$EMAIL" ]]; then
      validate_email "$EMAIL" || die "邮箱格式无效: ${EMAIL}"
    fi

    raw_listen="${LISTEN:-}"
    if [[ -z "$raw_listen" ]]; then
      if [[ -n "$existing_listen" ]] && parse_listen "$existing_listen"; then
        raw_listen="127.0.0.1:${LISTEN_PORT}"
      else
        raw_listen="127.0.0.1:43210"
      fi
    fi
    parse_listen "$raw_listen" || die "监听地址格式无效: ${raw_listen}"
    BACKEND_PORT="$LISTEN_PORT"
    EFFECTIVE_LISTEN="127.0.0.1:${BACKEND_PORT}"
    EFFECTIVE_PROXIES=()
    while IFS= read -r p; do
      [[ "$p" =~ ^[0-9A-Fa-f:.]+(/[0-9]{1,3})?$ ]] && add_proxy_unique "$p"
    done < <(read_existing_proxies)
    if [[ ${#TRUSTED_PROXIES[@]} -gt 0 ]]; then
      for p in "${TRUSTED_PROXIES[@]}"; do add_proxy_unique "$p"; done
    fi
    add_proxy_unique "127.0.0.1/32"
    add_proxy_unique "::1/128"
    log "域名模式：后端仅监听 ${EFFECTIVE_LISTEN}，由 Nginx 对外提供 https://${DOMAIN}"
  else
    if [[ -z "$LISTEN" ]]; then
      if interactive_enabled; then
        if [[ -n "$existing_listen" ]]; then
          if parse_listen "$existing_listen"; then
            if [[ -n "$existing_domain" ]]; then
              default_listen="0.0.0.0:${LISTEN_PORT}"
            else
              default_listen="$existing_listen"
            fi
          else
            default_listen="0.0.0.0:43210"
          fi
        else
          default_listen="0.0.0.0:43210"
        fi
        while true; do
          prompt answer "面板监听地址（直接 IP 访问填 0.0.0.0:43210；仅 SSH 隧道填 127.0.0.1:43210）" "$default_listen"
          LISTEN="$answer"
          if parse_listen "$LISTEN"; then break; fi
          warn "监听地址格式无效，例如 0.0.0.0:43210 或 [::1]:43210"
        done
      else
        if [[ -n "$existing_listen" ]]; then
          if [[ -n "$existing_domain" ]] && parse_listen "$existing_listen"; then
            LISTEN="127.0.0.1:${LISTEN_PORT}"
          else
            LISTEN="$existing_listen"
          fi
        else
          LISTEN="127.0.0.1:43210"
        fi
      fi
    fi
    parse_listen "$LISTEN" || die "监听地址格式无效: ${LISTEN}"
    EFFECTIVE_LISTEN="$LISTEN"
    EFFECTIVE_PROXIES=()
    while IFS= read -r p; do
      [[ "$p" =~ ^[0-9A-Fa-f:.]+(/[0-9]{1,3})?$ ]] && add_proxy_unique "$p"
    done < <(read_existing_proxies)
    if [[ ${#TRUSTED_PROXIES[@]} -gt 0 ]]; then
      for p in "${TRUSTED_PROXIES[@]}"; do add_proxy_unique "$p"; done
    fi
    log "本地访问模式：监听 ${EFFECTIVE_LISTEN}"
  fi
}

uninstall() {
  need_root
  local custom_data_dir=""
  if [[ -f "$CONFIG_FILE" ]]; then
    custom_data_dir="$(config_get data_dir || true)"
  fi
  log "正在停止并移除 ${SERVICE} ..."
  if command -v systemctl >/dev/null 2>&1; then
    systemctl stop "$SERVICE" >/dev/null 2>&1 || true
    systemctl disable "$SERVICE" >/dev/null 2>&1 || true
  fi
  rm -f "$UNIT_FILE" || true
  if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    systemctl reset-failed "$SERVICE" >/dev/null 2>&1 || true
  fi
  rm -f /usr/local/bin/cdt-guard /usr/local/bin/cdt-guard-passwd /usr/local/bin/cdt-guard-setup-token /usr/local/bin/cdt-guard-menu || true
  remove_nginx_site || true
  purge_managed_certs
  rm -f "$DOMAIN_FILE" || true
  rm -f /etc/letsencrypt/renewal-hooks/deploy/cdt-guard-nginx.sh || true
  rm -rf "$ACME_WEBROOT" || true
  rm -rf "$INSTALL_DIR" || true
  if [[ "$PURGE" -eq 1 ]]; then
    warn "purging data, configuration, backups and certificates (this cannot be undone)"
    rm -rf "$DATA_DIR" "$CONFIG_DIR" "$BACKUP_DIR" || true
    if [[ -n "$custom_data_dir" && "$custom_data_dir" != "$DATA_DIR" ]] && validate_safe_data_dir "$custom_data_dir"; then
      rm -rf "${custom_data_dir%/}" || true
    fi
    if id -u "$SERVICE_USER" >/dev/null 2>&1; then userdel "$SERVICE_USER" >/dev/null 2>&1 || true; fi
    if getent group "$SERVICE_GROUP" >/dev/null 2>&1; then groupdel "$SERVICE_GROUP" >/dev/null 2>&1 || true; fi
    log "CDT Guard and its data, configuration and certificates were removed."
  else
    log "CDT Guard binaries, service and Nginx site were removed. Data kept at ${DATA_DIR}, config kept at ${CONFIG_DIR}."
    log "Run with --purge to delete data, configuration, backups and certificates too."
  fi
}

save_installer_copy() {
  local target="$INSTALLER_COPY"
  install -d -m 0755 "$INSTALL_DIR" >/dev/null 2>&1 || true
  if [[ -f "$0" && "$0" != /dev/* && "$0" != "bash" && "$0" != "-bash" ]]; then
    if cp -f "$0" "$target" 2>/dev/null; then
      chmod 0755 "$target" 2>/dev/null || true
      return 0
    fi
  fi
  if command -v curl >/dev/null 2>&1; then
    if curl -fsSL "https://raw.githubusercontent.com/${REPO}/main/scripts/install.sh" -o "$target" 2>/dev/null; then
      chmod 0755 "$target" 2>/dev/null || true
      return 0
    fi
  fi
  warn "未能保存安装脚本到 ${target}；管理菜单的升级/重配将在需要时尝试在线下载。"
  return 0
}

restart_and_check() {
  systemctl enable "$SERVICE" >/dev/null 2>&1 || true
  systemctl restart "$SERVICE" >/dev/null 2>&1 || true
  for _ in $(seq 1 20); do
    if "$BIN" healthcheck --config "$CONFIG_FILE" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

print_install_summary() {
  local context="$1"
  printf '\n'
  log "=============================================="
  if [[ "$context" == "upgrade" ]]; then
    log "CDT Guard 已升级并运行。"
  elif [[ "$context" == "reconfigure" ]]; then
    log "CDT Guard 访问方式已更新并运行。"
  else
    log "CDT Guard 已安装并运行。"
  fi
  log "  服务:      systemctl status ${SERVICE}"
  log "  日志:      journalctl -u ${SERVICE} -f"
  log "  数据:      ${DATA_DIR}"
  log "  配置:      ${CONFIG_FILE}"
  log "  访问地址:"
  print_access_urls
  if [[ "$context" == "fresh" ]]; then
    if [[ -s "${DATA_DIR}/setup.token" ]]; then
      log ""
      log "首次初始化令牌（一次性）:"
      printf '\n    %s\n\n' "$(cat "${DATA_DIR}/setup.token")"
      log "  令牌保存在 ${DATA_DIR}/setup.token（0600，${SERVICE_USER}）。"
    else
      log "  初始化令牌不存在（可能已完成初始化）；如忘记密码可执行: sudo cdt-guard-passwd"
    fi
  fi
  log ""
  log "管理菜单与常用命令:"
  log "  sudo cdt-guard                 打开管理菜单（状态/访问方式/升级/卸载/密码/令牌）"
  log "  sudo cdt-guard reconfigure     修改域名 HTTPS 或本地访问方式"
  log "  sudo cdt-guard upgrade         升级到最新版"
  log "  sudo cdt-guard uninstall       卸载面板（数据保留；加 --purge 彻底删除）"
  log "  sudo cdt-guard-passwd          本机重置管理员密码"
  log "  sudo cdt-guard-setup-token --rotate  重新生成初始化令牌"
  log "=============================================="
}

reconfigure_access_flow() {
  need_root
  [[ -x "$BIN" && -f "$CONFIG_FILE" ]] || die "未检测到已安装的 CDT Guard，请先执行安装"
  local existing_domain="" current_listen="" proxies_toml="" bk_dir=""
  if [[ -f "$DOMAIN_FILE" ]]; then
    existing_domain="$(tr -d '[:space:]' < "$DOMAIN_FILE" || true)"
  fi
  current_listen="$(config_get listen || true)"
  resolve_access_settings "$existing_domain" "$current_listen"
  proxies_toml="$(toml_array_for_effective)"

  # Snapshot everything touched so a failed reconfigure restores prior access.
  bk_dir="$(mktemp -d)" || return 1
  if ! cp -p "$CONFIG_FILE" "${bk_dir}/config.toml"; then
    rm -rf "$bk_dir"
    return 1
  fi
  if [[ -f "$DOMAIN_FILE" ]]; then cp -p "$DOMAIN_FILE" "${bk_dir}/domain" || true; fi
  NGINX_CONF=""; NGINX_LINK=""
  detect_nginx_site_paths
  local old_nginx_conf="$NGINX_CONF" old_nginx_link="$NGINX_LINK"
  if [[ -n "$old_nginx_conf" && -f "$old_nginx_conf" ]]; then
    cp -p "$old_nginx_conf" "${bk_dir}/nginx.conf" || true
  fi
  if [[ -n "$old_nginx_link" && -L "$old_nginx_link" ]]; then
    touch "${bk_dir}/nginx.link" || true
  fi

  restore_reconfigure_backup() {
    cp -p "${bk_dir}/config.toml" "$CONFIG_FILE" || true
    if [[ -f "${bk_dir}/domain" ]]; then
      cp -p "${bk_dir}/domain" "$DOMAIN_FILE" || true
    else
      rm -f "$DOMAIN_FILE" 2>/dev/null || true
    fi
    remove_nginx_site || true
    if [[ -f "${bk_dir}/nginx.conf" && -n "$old_nginx_conf" ]]; then
      install -d -m 0755 "$(dirname "$old_nginx_conf")" || true
      cp -p "${bk_dir}/nginx.conf" "$old_nginx_conf" || true
      if [[ -f "${bk_dir}/nginx.link" && -n "$old_nginx_link" ]]; then
        install -d -m 0755 "$(dirname "$old_nginx_link")" || true
        ln -sf "$old_nginx_conf" "$old_nginx_link" || true
      fi
      if command -v nginx >/dev/null 2>&1 && nginx -t >/dev/null 2>&1; then
        reload_nginx || true
      fi
    fi
    restart_and_check || warn "回滚后健康检查未通过，请查看 journalctl -u ${SERVICE}"
  }

  log "更新配置: listen=${EFFECTIVE_LISTEN}"
  if ! set_config_access "$EFFECTIVE_LISTEN" "$proxies_toml"; then
    warn "更新配置文件失败，正在恢复原配置"
    cp -p "${bk_dir}/config.toml" "$CONFIG_FILE" || true
    rm -rf "$bk_dir"
    return 1
  fi
  if ! restart_and_check; then
    warn "服务重启后健康检查失败，正在回滚到原配置..."
    restore_reconfigure_backup
    rm -rf "$bk_dir"
    return 1
  fi

  if [[ "$ACCESS" == "local" ]]; then
    remove_nginx_site || true
    disable_cert_renewal "$existing_domain"
    rm -f "$DOMAIN_FILE" 2>/dev/null || true
    if [[ -n "$LISTEN_HOST" ]] && ! is_loopback_host "$LISTEN_HOST"; then
      open_firewall_port "$LISTEN_PORT" || true
    fi
  else
    if ! configure_domain_https "$DOMAIN" "$EMAIL" "$BACKEND_PORT"; then
      warn "域名 HTTPS 配置失败，正在回滚到原有访问配置..."
      restore_reconfigure_backup
      rm -rf "$bk_dir"
      return 1
    fi
    if ! printf '%s\n' "$DOMAIN" > "$DOMAIN_FILE"; then
      warn "写入域名标记失败，正在回滚..."
      restore_reconfigure_backup
      rm -rf "$bk_dir"
      return 1
    fi
    chmod 0644 "$DOMAIN_FILE" || true
    touch "${CONFIG_DIR}/cert-names" 2>/dev/null || true
    if ! grep -qxF "$DOMAIN" "${CONFIG_DIR}/cert-names" 2>/dev/null; then
      printf '%s\n' "$DOMAIN" >> "${CONFIG_DIR}/cert-names" 2>/dev/null || true
    fi
    if [[ -n "$existing_domain" && "$existing_domain" != "$DOMAIN" ]]; then
      disable_cert_renewal "$existing_domain"
    fi
  fi
  rm -rf "$bk_dir"
  print_install_summary "reconfigure"
  return 0
}

# ---------- argument parsing ----------

setup_tty

while [[ $# -gt 0 ]]; do
  case "$1" in
    --mode) require_arg "$@"; MODE="$2"; MODE_SET=1; shift 2 ;;
    --mode=*) MODE="${1#*=}"; MODE_SET=1; shift ;;
    --access) require_arg "$@"; ACCESS="${2,,}"; EXPLICIT_ACCESS_CHANGE=1; shift 2 ;;
    --access=*) ACCESS="${1#*=}"; ACCESS="${ACCESS,,}"; EXPLICIT_ACCESS_CHANGE=1; shift ;;
    --domain) require_arg "$@"; DOMAIN="$2"; EXPLICIT_ACCESS_CHANGE=1; shift 2 ;;
    --domain=*) DOMAIN="${1#*=}"; EXPLICIT_ACCESS_CHANGE=1; shift ;;
    --email) require_arg "$@"; EMAIL="$2"; shift 2 ;;
    --email=*) EMAIL="${1#*=}"; shift ;;
    --listen) require_arg "$@"; LISTEN="$2"; EXPLICIT_ACCESS_CHANGE=1; shift 2 ;;
    --listen=*) LISTEN="${1#*=}"; EXPLICIT_ACCESS_CHANGE=1; shift ;;
    --trusted-proxy) require_arg "$@"; TRUSTED_PROXIES+=("$2"); shift 2 ;;
    --trusted-proxy=*) TRUSTED_PROXIES+=("${1#*=}"); shift ;;
    --version) require_arg "$@"; VERSION="$2"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --from-file) require_arg "$@"; ARCHIVE="$2"; shift 2 ;;
    --from-file=*) ARCHIVE="${1#*=}"; shift ;;
    --sha256) require_arg "$@"; EXPECTED_SHA="$2"; shift 2 ;;
    --sha256=*) EXPECTED_SHA="${1#*=}"; shift ;;
    --non-interactive|--yes|-y) NON_INTERACTIVE=1; shift ;;
    --reconfigure-access|--reconfigure) ACTION="reconfigure"; shift ;;
    --uninstall) ACTION="uninstall"; shift ;;
    --purge) PURGE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown option: $1 (use --help)" ;;
  esac
done

if [[ "$ACTION" == "uninstall" ]]; then
  uninstall
  exit 0
fi
if [[ "$PURGE" -eq 1 ]]; then
  die "--purge 只能与 --uninstall 一起使用"
fi

# Env-provided domain/listen also imply an access mode when --access is omitted.
if [[ -n "$DOMAIN" && -z "$ACCESS" ]]; then
  ACCESS="domain"
  EXPLICIT_ACCESS_CHANGE=1
fi
if [[ -n "$LISTEN" && -z "$ACCESS" && -z "$DOMAIN" ]]; then
  ACCESS="local"
  EXPLICIT_ACCESS_CHANGE=1
fi

[[ "$MODE" == "single" || "$MODE" == "multi" ]] || die "--mode must be single or multi"
if [[ -n "$ACCESS" ]]; then
  [[ "$ACCESS" == "local" || "$ACCESS" == "domain" ]] || die "--access must be local or domain"
fi
if [[ -n "$LISTEN" ]]; then
  parse_listen "$LISTEN" || die "--listen 格式无效: ${LISTEN}（示例 127.0.0.1:43210 或 [::1]:43210）"
fi
if [[ ${#TRUSTED_PROXIES[@]} -gt 0 ]]; then
  for p in "${TRUSTED_PROXIES[@]}"; do
    [[ "$p" =~ ^[0-9A-Fa-f:.]+(/[0-9]{1,3})?$ ]] || die "invalid --trusted-proxy value: ${p}"
  done
fi

if [[ "$ACTION" == "reconfigure" ]]; then
  if reconfigure_access_flow; then
    exit 0
  fi
  exit 1
fi

# ---------- install / upgrade ----------

if [[ -n "$EXPECTED_SHA" ]]; then
  [[ "$EXPECTED_SHA" =~ ^[0-9A-Fa-f]{64}$ ]] || die "--sha256 must be a 64-character hex digest"
fi
[[ "$REPO" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || die "CDT_GUARD_REPO must look like owner/repo"
[[ "$VERSION" == "latest" || "$VERSION" =~ ^[A-Za-z0-9._-]+$ ]] || die "--version contains unsupported characters"

need_root
[[ "$(uname -s)" == "Linux" ]] || die "this installer only supports Linux"
require_cmd systemctl
require_cmd tar
require_cmd sha256sum
require_cmd install
require_cmd useradd
require_cmd runuser
if [[ -d /run/systemd/system ]] || systemctl list-units >/dev/null 2>&1; then
  :
else
  die "systemd does not appear to be running; use a systemd-based VPS or run the binary manually"
fi

ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) die "unsupported architecture: ${ARCH_RAW} (supported: amd64, arm64)" ;;
esac

FRESH=1
if [[ -f "$CONFIG_FILE" || -f "$BIN" ]]; then FRESH=0; fi

UPGRADE_RECONFIGURE=0
if [[ "$FRESH" -eq 0 && "$EXPLICIT_ACCESS_CHANGE" -eq 1 ]]; then
  UPGRADE_RECONFIGURE=1
fi

if [[ "$FRESH" -eq 1 ]]; then
  if interactive_enabled && [[ "$MODE_SET" -eq 0 ]]; then
    while true; do
      prompt MODE_ANSWER "请选择面板模式：1) 单机模式（单 ECS） 2) 多机模式（多流量池/实例）" "1"
      case "${MODE_ANSWER,,}" in
        1|single) MODE="single"; break ;;
        2|multi) MODE="multi"; break ;;
        *) warn "请输入 1 或 2" ;;
      esac
    done
  fi
  resolve_access_settings "" ""
  if [[ "$ACCESS" == "domain" ]]; then
    log "安装配置：模式=${MODE}，访问方式=域名 HTTPS (${DOMAIN})，后端监听=${EFFECTIVE_LISTEN}"
  else
    log "安装配置：模式=${MODE}，访问方式=本地/HTTP (${EFFECTIVE_LISTEN})"
  fi
else
  if [[ "$UPGRADE_RECONFIGURE" -eq 1 ]]; then
    log "检测到已有安装；将先升级程序，再应用新的访问方式配置。"
  else
    log "检测到已有安装；将执行升级并保留现有配置与访问方式。"
  fi
fi

TMP_DIR="$(mktemp -d)"
PREV_BIN=""
cleanup() {
  rm -rf "$TMP_DIR"
  if [[ -n "$PREV_BIN" && -f "$PREV_BIN" ]]; then rm -f "$PREV_BIN"; fi
}
trap cleanup EXIT

sha256_of() {
  sha256sum "$1" | awk '{print $1}'
}

lookup_checksum() {
  local file_name="$1" checksums_file="$2"
  awk -v f="$file_name" '$2 == f || $2 == ("*" f) { print $1; exit }' "$checksums_file"
}

prepare_archive() {
  local archive_path="$1" archive_name extract_dir found
  archive_name="$(basename "$archive_path")"
  extract_dir="${TMP_DIR}/extract"
  mkdir -p "$extract_dir"
  tar -xzf "$archive_path" -C "$extract_dir"
  found="$(find "$extract_dir" -type f -name cdt-guard | head -n 1 || true)"
  [[ -n "$found" ]] || die "archive does not contain a cdt-guard binary"
  chmod 0755 "$found"
  printf '%s' "$found" > "${TMP_DIR}/binary_path"
  printf '%s' "$archive_name" > "${TMP_DIR}/archive_name"
}

if [[ -n "$ARCHIVE" ]]; then
  log "preparing release from ${ARCHIVE}"
  if [[ "$ARCHIVE" =~ ^https?:// ]]; then
    require_cmd curl
    curl -fsSL "$ARCHIVE" -o "${TMP_DIR}/release.tar.gz" || die "failed to download ${ARCHIVE}"
    archive_local="${TMP_DIR}/release.tar.gz"
    if [[ -z "$EXPECTED_SHA" ]]; then
      checksums_url="$(dirname "$ARCHIVE")/checksums.txt"
      if curl -fsSL "$checksums_url" -o "${TMP_DIR}/checksums.txt" 2>/dev/null; then
        EXPECTED_SHA="$(lookup_checksum "$(basename "$ARCHIVE")" "${TMP_DIR}/checksums.txt" || true)"
      fi
    fi
    [[ -n "$EXPECTED_SHA" ]] || die "no checksum available for remote --from-file; pass --sha256 HEX"
  else
    [[ -f "$ARCHIVE" ]] || die "archive not found: ${ARCHIVE}"
    archive_local="$ARCHIVE"
    archive_dir="$(cd "$(dirname "$ARCHIVE")" && pwd)"
    if [[ -z "$EXPECTED_SHA" ]]; then
      if [[ -f "${archive_dir}/checksums.txt" ]]; then
        EXPECTED_SHA="$(lookup_checksum "$(basename "$ARCHIVE")" "${archive_dir}/checksums.txt" || true)"
      elif [[ -f "${ARCHIVE}.sha256" ]]; then
        EXPECTED_SHA="$(awk '{print $1; exit}' "${ARCHIVE}.sha256")"
      fi
    fi
    if [[ -z "$EXPECTED_SHA" && "$ALLOW_UNVERIFIED" == "1" ]]; then
      warn "no checksum found for local archive; proceeding because CDT_GUARD_ALLOW_UNVERIFIED=1"
    fi
    [[ -n "$EXPECTED_SHA" || "$ALLOW_UNVERIFIED" == "1" ]] || die "no checksum found for ${ARCHIVE}; pass --sha256 HEX or provide checksums.txt next to the archive"
  fi
  if [[ -n "$EXPECTED_SHA" ]]; then
    actual="$(sha256_of "$archive_local")"
    [[ "${actual,,}" == "${EXPECTED_SHA,,}" ]] || die "checksum mismatch for $(basename "$archive_local"): expected ${EXPECTED_SHA}, got ${actual}"
    log "checksum verified"
  fi
  prepare_archive "$archive_local"
else
  require_cmd curl
  if [[ "$VERSION" == "latest" ]]; then
    log "resolving latest release from ${REPO}"
    latest_json="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" || true)"
    VERSION="$(printf '%s' "$latest_json" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"v\{0,1\}\([^"]*\)".*/\1/p' | head -n 1)"
    [[ -n "$VERSION" ]] || die "failed to resolve latest version; pass --version X.Y.Z or set CDT_GUARD_DOWNLOAD_BASE"
  fi
  VERSION="${VERSION#v}"
  [[ "$VERSION" =~ ^[A-Za-z0-9._-]+$ ]] || die "resolved release version contains unsupported characters"
  TAG="v${VERSION}"
  ASSET="cdt-guard_${VERSION}_linux_${ARCH}.tar.gz"
  BASE="${DOWNLOAD_BASE:-https://github.com/${REPO}/releases/download/${TAG}}"
  BASE="${BASE%/}"
  log "downloading ${ASSET} from ${BASE}"
  curl -fsSL "${BASE}/${ASSET}" -o "${TMP_DIR}/${ASSET}" || die "failed to download ${BASE}/${ASSET}"
  curl -fsSL "${BASE}/checksums.txt" -o "${TMP_DIR}/checksums.txt" || die "failed to download checksums.txt; refusing unverified install"
  EXPECTED_SHA="$(lookup_checksum "${ASSET}" "${TMP_DIR}/checksums.txt" || true)"
  [[ -n "$EXPECTED_SHA" ]] || die "checksums.txt has no entry for ${ASSET}"
  ACTUAL_SHA="$(sha256_of "${TMP_DIR}/${ASSET}")"
  [[ "${ACTUAL_SHA,,}" == "${EXPECTED_SHA,,}" ]] || die "checksum mismatch for ${ASSET}: expected ${EXPECTED_SHA}, got ${ACTUAL_SHA}"
  log "checksum verified"
  prepare_archive "${TMP_DIR}/${ASSET}"
fi

NEW_BIN="$(cat "${TMP_DIR}/binary_path")"
ARCHIVE_NAME="$(cat "${TMP_DIR}/archive_name")"

# ---------- user, directories, backup ----------
if ! getent group "$SERVICE_GROUP" >/dev/null 2>&1; then
  groupadd --system "$SERVICE_GROUP"
fi
if ! id -u "$SERVICE_USER" >/dev/null 2>&1; then
  useradd --system --gid "$SERVICE_GROUP" --home-dir "$DATA_DIR" --shell /usr/sbin/nologin "$SERVICE_USER"
fi

install -d -m 0755 -o root -g root "$INSTALL_DIR" "$BIN_DIR" "$CONFIG_DIR"
printf '%s\n' "$REPO" > "${CONFIG_DIR}/repo" 2>/dev/null || true
chmod 0644 "${CONFIG_DIR}/repo" 2>/dev/null || true
if [[ -d "$DATA_DIR" ]]; then
  chown "$SERVICE_USER:$SERVICE_GROUP" "$DATA_DIR"
else
  install -d -m 0750 -o "$SERVICE_USER" -g "$SERVICE_GROUP" "$DATA_DIR"
fi

if [[ "$FRESH" -eq 0 ]]; then
  log "stopping existing service before upgrade"
  systemctl stop "$SERVICE" >/dev/null 2>&1 || true
  install -d -m 0700 "$BACKUP_DIR"
  BACKUP_FILE="${BACKUP_DIR}/pre-upgrade-$(date +%Y%m%d-%H%M%S).tar.gz"
  BK_DATA_DIR="$(runtime_data_dir)"
  TAR_TARGETS=()
  [[ -d "$BK_DATA_DIR" ]] && TAR_TARGETS+=("${BK_DATA_DIR#/}")
  [[ -d "$CONFIG_DIR" ]] && TAR_TARGETS+=("${CONFIG_DIR#/}")
  if [[ ${#TAR_TARGETS[@]} -gt 0 ]]; then
    if ! tar -czf "$BACKUP_FILE" -C / "${TAR_TARGETS[@]}" 2>/dev/null || [[ ! -s "$BACKUP_FILE" ]]; then
      warn "升级前备份失败，已中止升级并尝试恢复原服务"
      systemctl start "$SERVICE" >/dev/null 2>&1 || true
      die "failed to create pre-upgrade backup"
    fi
    chmod 0600 "$BACKUP_FILE"
    log "pre-upgrade backup: ${BACKUP_FILE}"
  fi
fi

# ---------- config ----------
if [[ "$FRESH" -eq 1 ]]; then
  write_fresh_config
  log "wrote ${CONFIG_FILE}"
else
  log "keeping existing ${CONFIG_FILE}"
fi

# Ensure the actual data_dir from config.toml is owned by the service user and
# writable under the systemd sandbox (also heals root-owned files from CLI runs).
RUNTIME_DATA_DIR="$(runtime_data_dir)"
install -d -m 0750 -o "$SERVICE_USER" -g "$SERVICE_GROUP" "$RUNTIME_DATA_DIR"
chown -R "$SERVICE_USER:$SERVICE_GROUP" "$RUNTIME_DATA_DIR" "$DATA_DIR" 2>/dev/null || chown -R "$SERVICE_USER:$SERVICE_GROUP" "$RUNTIME_DATA_DIR"
chmod 0750 "$RUNTIME_DATA_DIR" "$DATA_DIR"

# ---------- install binary atomically ----------
PREV_BIN="${BIN_DIR}/.cdt-guard.prev.$$"
if [[ -f "$BIN" ]]; then
  cp -p "$BIN" "$PREV_BIN"
fi
install -m 0755 -o root -g root "$NEW_BIN" "${BIN_DIR}/.cdt-guard.new.$$"
mv -f "${BIN_DIR}/.cdt-guard.new.$$" "$BIN"
log "installed ${BIN} (${ARCHIVE_NAME})"

# ---------- systemd unit ----------
RW_PATHS="$DATA_DIR"
if [[ "$RUNTIME_DATA_DIR" != "$DATA_DIR" ]]; then
  RW_PATHS="${RW_PATHS} ${RUNTIME_DATA_DIR}"
fi
cat > "$UNIT_FILE" <<EOF
[Unit]
Description=CDT Guard - Aliyun CDT traffic guard for ECS
Documentation=https://github.com/YCJE/CDTGuard
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=cdt-guard
Group=cdt-guard
ExecStart=/opt/cdt-guard/bin/cdt-guard serve --config /etc/cdt-guard/config.toml
Restart=on-failure
RestartSec=3
TimeoutStopSec=20
StateDirectory=cdt-guard
StateDirectoryMode=0750
UMask=0027

# Hardening: the service only needs outbound HTTPS and its data directory.
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_INET AF_INET6
LockPersonality=true
MemoryDenyWriteExecute=true
ReadWritePaths=${RW_PATHS}

[Install]
WantedBy=multi-user.target
EOF
chmod 0644 "$UNIT_FILE"
systemctl daemon-reload

# ---------- management menu & wrappers ----------
cat > "$MENU_BIN" <<'CDT_GUARD_MENU_EOF'
#!/usr/bin/env bash
set -uo pipefail

SERVICE="cdt-guard.service"
INSTALL_DIR="/opt/cdt-guard"
BIN="/opt/cdt-guard/bin/cdt-guard"
INSTALLER="/opt/cdt-guard/install.sh"
DATA_DIR="/var/lib/cdt-guard"
CONFIG_DIR="/etc/cdt-guard"
CONFIG_FILE="/etc/cdt-guard/config.toml"
DOMAIN_FILE="/etc/cdt-guard/domain"
UNIT_FILE="/etc/systemd/system/cdt-guard.service"
BACKUP_DIR="/var/backups/cdt-guard"
ACME_WEBROOT="/var/www/cdt-guard-acme"
REPO="${CDT_GUARD_REPO:-}"
if [[ -z "$REPO" && -r /etc/cdt-guard/repo ]]; then
  REPO="$(tr -d '[:space:]' < /etc/cdt-guard/repo 2>/dev/null || true)"
fi
REPO="${REPO:-YCJE/CDTGuard}"

log()  { printf '[cdt-guard] %s\n' "$*"; }
warn() { printf '[cdt-guard] WARN: %s\n' "$*" >&2; }
die()  { printf '[cdt-guard] ERROR: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
CDT Guard 管理菜单

用法:
  sudo cdt-guard                      打开交互式管理菜单
  sudo cdt-guard status               查看状态、访问地址与初始化令牌
  sudo cdt-guard reconfigure          修改访问方式（域名 HTTPS / 本地 IP）
  sudo cdt-guard upgrade [版本号]     升级面板（留空升级到最新版）
  sudo cdt-guard uninstall [--purge]  卸载面板（--purge 同时删除数据/配置/证书）
  sudo cdt-guard serve ...            前台运行服务端（自动以 cdt-guard 服务用户运行）
  sudo cdt-guard admin reset-password 重置管理员密码
  sudo cdt-guard setup-token --rotate 重新生成初始化令牌
  cdt-guard version                   查看版本
EOF
}

need_root() {
  [[ "$(id -u)" -eq 0 ]] || die "请使用 sudo cdt-guard 执行管理操作"
}

config_get() {
  local key="$1"
  [[ -f "$CONFIG_FILE" ]] || return 0
  awk -v key="$key" '
    $0 ~ "^[[:space:]]*" key "[[:space:]]*=" {
      line=$0; sub("^[^=]*=", "", line);
      sub(/^[[:space:]]+/, "", line); sub(/[[:space:]]+$/, "", line);
      if (line ~ /^".*"$/) line=substr(line,2,length(line)-2);
      print line; exit
    }' "$CONFIG_FILE" 2>/dev/null || true
}

is_loopback_host() {
  local host="${1:-}"
  host="${host#[}"
  host="${host%]}"
  host="${host,,}"
  [[ "$host" == "localhost" || "$host" == "::1" || "$host" == 127.* ]]
}

print_access_urls() {
  if [[ -s "$DOMAIN_FILE" ]]; then
    printf '    https://%s\n' "$(tr -d '[:space:]' < "$DOMAIN_FILE")"
    return 0
  fi
  local listen host port ip ips
  local -a ip_list=()
  listen="$(config_get listen || true)"
  listen="${listen:-127.0.0.1:43210}"
  if [[ "$listen" =~ ^\[([0-9A-Fa-f:.]+)\]:([0-9]+)$ ]]; then
    host="[${BASH_REMATCH[1]}]"
    port="${BASH_REMATCH[2]}"
  elif [[ "$listen" =~ ^([A-Za-z0-9._-]*):([0-9]+)$ ]]; then
    host="${BASH_REMATCH[1]}"
    port="${BASH_REMATCH[2]}"
  else
    host="127.0.0.1"
    port="43210"
  fi
  if [[ -z "$host" || "$host" == "0.0.0.0" || "$host" == "::" || "$host" == "[::]" ]]; then
    ips="$(hostname -I 2>/dev/null || true)"
    if [[ -n "$ips" ]]; then
      read -r -a ip_list <<< "$ips" || true
      if [[ ${#ip_list[@]} -gt 0 ]]; then
        for ip in "${ip_list[@]}"; do
          if [[ "$ip" == *:* ]]; then
            printf '    http://[%s]:%s\n' "$ip" "$port"
          else
            printf '    http://%s:%s\n' "$ip" "$port"
          fi
        done
      fi
    fi
    printf '    http://127.0.0.1:%s（SSH 隧道）\n' "$port"
    printf '    SSH 隧道: ssh -N -L %s:127.0.0.1:%s <user>@<server>\n' "$port" "$port"
  elif is_loopback_host "$host"; then
    printf '    http://127.0.0.1:%s\n' "$port"
    printf '    SSH 隧道: ssh -N -L %s:127.0.0.1:%s <user>@<server>\n' "$port" "$port"
  else
    printf '    http://%s:%s\n' "$host" "$port"
  fi
}

show_status() {
  echo "CDT Guard 管理面板"
  echo "=================="
  if systemctl is-active --quiet "$SERVICE" 2>/dev/null; then
    echo "服务状态: 运行中 (active)"
  else
    echo "服务状态: 未运行 (systemctl status ${SERVICE} 查看详情)"
  fi
  if [[ -x "$BIN" ]]; then
    echo "版本: $("$BIN" version 2>/dev/null || echo unknown)"
  else
    echo "版本: 未安装（缺少 $BIN）"
  fi
  if [[ -s "$DOMAIN_FILE" ]]; then
    if systemctl is-active --quiet nginx 2>/dev/null; then
      echo "Nginx: 运行中"
    else
      echo "Nginx: 未运行（域名模式需要 Nginx）"
    fi
  fi
  echo "访问地址:"
  print_access_urls
  echo "配置文件: ${CONFIG_FILE}"
  echo "数据目录: ${DATA_DIR}"
  if [[ -s "${DATA_DIR}/setup.token" ]]; then
    echo "初始化令牌: $(cat "${DATA_DIR}/setup.token")"
  else
    echo "初始化令牌: 无（已完成初始化，或令牌文件不存在；忘记密码可选择「重置管理员密码」）"
  fi
}

run_installer() {
  local tmp="" rc=0
  if command -v curl >/dev/null 2>&1; then
    tmp="$(mktemp 2>/dev/null || true)"
    if [[ -n "$tmp" ]] && curl -fsSL "https://raw.githubusercontent.com/${REPO}/main/scripts/install.sh" -o "$tmp" 2>/dev/null; then
      bash "$tmp" "$@"
      rc=$?
      rm -f "$tmp" 2>/dev/null || true
      return "$rc"
    fi
    if [[ -n "$tmp" ]]; then rm -f "$tmp" 2>/dev/null || true; fi
  fi
  if [[ -f "$INSTALLER" ]]; then
    bash "$INSTALLER" "$@"
    return $?
  fi
  warn "无法获取安装脚本（网络不可用且未找到 ${INSTALLER}）"
  return 1
}

pause_menu() {
  if [[ -t 0 ]]; then
    read -r -p "按回车返回主菜单..." _ || true
    echo
  fi
}

menu_validate_safe_data_dir() {
  local p="$1"
  [[ "$p" == /* && ${#p} -le 200 && "$p" != *[$' \t\r\n']* ]] || return 1
  [[ "$p" != "/" ]] || return 1
  case "/$p/" in *"/../"*) return 1 ;; esac
  case "$p" in
    /etc|/etc/*|/usr|/usr/*|/bin|/bin/*|/sbin|/sbin/*|/lib|/lib/*|/lib64|/lib64/*|/boot|/dev|/proc|/sys|/var|/var/lib|/opt|/opt/cdt-guard|/opt/cdt-guard/*|/home|/home/*|/root|/root/*) return 1 ;;
  esac
  return 0
}

menu_purge_certs() {
  command -v certbot >/dev/null 2>&1 || return 0
  local names="" d="" seen=" "
  if [[ -f "$DOMAIN_FILE" ]]; then
    d="$(tr -d '[:space:]' < "$DOMAIN_FILE" || true)"
    [[ -n "$d" ]] && names="${d}"$'\n'
  fi
  if [[ -f "${CONFIG_DIR}/cert-names" ]]; then
    names="${names}$(cat "${CONFIG_DIR}/cert-names" 2>/dev/null || true)"$'\n'
  fi
  while IFS= read -r d; do
    [[ -n "$d" ]] || continue
    [[ "$d" =~ ^[a-z0-9][a-z0-9.-]{0,252}$ ]] || continue
    case "$seen" in *" ${d} "*) continue ;; esac
    seen="${seen}${d} "
    certbot delete --cert-name "$d" --non-interactive >/dev/null 2>&1 || true
  done <<< "$names"
}

remove_nginx_site() {
  local f target
  for f in /etc/nginx/sites-enabled/cdt-guard.conf /etc/nginx/sites-available/cdt-guard.conf /etc/nginx/conf.d/cdt-guard.conf /etc/nginx/http.d/cdt-guard.conf; do
    if [[ -L "$f" ]]; then
      target="$(readlink "$f" 2>/dev/null || true)"
      case "$target" in
        cdt-guard.conf|*/cdt-guard.conf) rm -f "$f" 2>/dev/null || true ;;
      esac
    elif [[ -f "$f" ]] && grep -q "Managed by CDT Guard installer" "$f" 2>/dev/null; then
      rm -f "$f" 2>/dev/null || true
    fi
  done
  if command -v nginx >/dev/null 2>&1; then
    if nginx -t >/dev/null 2>&1; then
      if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet nginx 2>/dev/null; then
        systemctl reload nginx >/dev/null 2>&1 || true
      fi
    fi
  fi
}

uninstall_panel() {
  local purge="$1" custom_data_dir=""
  need_root
  if [[ -f "$CONFIG_FILE" ]]; then
    custom_data_dir="$(config_get data_dir || true)"
  fi
  log "正在停止并移除 CDT Guard 服务..."
  if command -v systemctl >/dev/null 2>&1; then
    systemctl stop "$SERVICE" >/dev/null 2>&1 || true
    systemctl disable "$SERVICE" >/dev/null 2>&1 || true
  fi
  rm -f "$UNIT_FILE" || true
  if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    systemctl reset-failed "$SERVICE" >/dev/null 2>&1 || true
  fi
  rm -f /usr/local/bin/cdt-guard /usr/local/bin/cdt-guard-passwd /usr/local/bin/cdt-guard-setup-token /usr/local/bin/cdt-guard-menu || true
  remove_nginx_site || true
  if [[ "$purge" -eq 1 ]]; then menu_purge_certs; fi
  rm -f "$DOMAIN_FILE" || true
  rm -f /etc/letsencrypt/renewal-hooks/deploy/cdt-guard-nginx.sh || true
  rm -rf "$ACME_WEBROOT" || true
  rm -rf "$INSTALL_DIR" || true
  if [[ "$purge" -eq 1 ]]; then
    warn "正在彻底删除数据、配置、备份与证书（不可恢复）"
    rm -rf "$DATA_DIR" "$CONFIG_DIR" "$BACKUP_DIR" || true
    if [[ -n "$custom_data_dir" && "$custom_data_dir" != "$DATA_DIR" ]] && menu_validate_safe_data_dir "$custom_data_dir"; then
      rm -rf "${custom_data_dir%/}" || true
    fi
    if id -u cdt-guard >/dev/null 2>&1; then userdel cdt-guard >/dev/null 2>&1 || true; fi
    if getent group cdt-guard >/dev/null 2>&1; then groupdel cdt-guard >/dev/null 2>&1 || true; fi
    log "CDT Guard 及其数据、配置、证书已全部删除。"
  else
    log "CDT Guard 程序与服务已移除；数据保留在 ${DATA_DIR}，配置保留在 ${CONFIG_DIR}。"
    log "如需同时删除数据与配置，请运行: sudo cdt-guard uninstall --purge"
  fi
}

if [[ "${1:-}" == "--help" || "${1:-}" == "-h" ]]; then
  usage
  exit 0
fi

if [[ $# -gt 0 ]]; then
  case "$1" in
    --status)
      need_root
      show_status
      exit 0
      ;;
    --uninstall)
      shift
      purge=0
      for arg in "$@"; do
        case "$arg" in
          --purge|-p) purge=1 ;;
          *) die "未知参数: $arg" ;;
        esac
      done
      uninstall_panel "$purge"
      exit 0
      ;;
    --upgrade)
      shift
      ver=""
      if [[ $# -gt 0 ]]; then
        if [[ "$1" == "--version" ]]; then
          shift
          [[ $# -gt 0 ]] || die "--version 需要版本号"
        fi
        ver="$1"
      fi
      need_root
      args=(--non-interactive)
      if [[ -n "$ver" ]]; then args+=(--version "$ver"); fi
      run_installer "${args[@]}"
      exit $?
      ;;
    --reconfigure)
      shift
      need_root
      run_installer --reconfigure-access "$@"
      exit $?
      ;;
    *)
      usage
      exit 2
      ;;
  esac
fi

need_root
if [[ ! -t 0 ]]; then
  die "交互式菜单需要终端；可使用: cdt-guard status | reconfigure | upgrade | uninstall"
fi
if [[ ! -x "$BIN" ]]; then
  warn "未检测到已安装的 CDT Guard 二进制: $BIN"
fi

while true; do
  echo
  echo "================ CDT Guard 管理菜单 ================"
  echo " 1) 查看状态 / 访问地址 / 初始化令牌"
  echo " 2) 启动面板服务"
  echo " 3) 停止面板服务"
  echo " 4) 重启面板服务"
  echo " 5) 查看最近日志"
  echo " 6) 修改访问方式（域名 HTTPS / 本地 IP）"
  echo " 7) 升级面板"
  echo " 8) 重置管理员密码"
  echo " 9) 重新生成初始化令牌"
  echo "10) 卸载面板"
  echo " 0) 退出"
  echo "===================================================="
  IFS= read -r -p "请输入选项 [0-10]: " choice || break
  case "$choice" in
    1)
      show_status
      pause_menu
      ;;
    2)
      systemctl start "$SERVICE" || warn "启动失败"
      show_status
      pause_menu
      ;;
    3)
      systemctl stop "$SERVICE" || warn "停止失败"
      show_status
      pause_menu
      ;;
    4)
      systemctl restart "$SERVICE" || warn "重启失败"
      show_status
      pause_menu
      ;;
    5)
      journalctl -u "$SERVICE" -n 80 --no-pager || true
      pause_menu
      ;;
    6)
      run_installer --reconfigure-access || warn "修改访问方式失败"
      pause_menu
      ;;
    7)
      ver=""
      read -r -p "请输入目标版本号（留空升级到最新版）: " ver || ver=""
      args=(--non-interactive)
      if [[ -n "${ver// /}" ]]; then args+=(--version "$ver"); fi
      run_installer "${args[@]}" || warn "升级失败"
      pause_menu
      ;;
    8)
      if [[ ! -x "$BIN" ]]; then
        warn "未安装 CDT Guard 二进制"
      else
        runuser -u cdt-guard -- "$BIN" admin reset-password --config "$CONFIG_FILE" || warn "重置密码失败"
      fi
      pause_menu
      ;;
    9)
      if [[ ! -x "$BIN" ]]; then
        warn "未安装 CDT Guard 二进制"
      else
        runuser -u cdt-guard -- "$BIN" setup-token --rotate --config "$CONFIG_FILE" || warn "生成初始化令牌失败"
      fi
      pause_menu
      ;;
    10)
      echo "请选择卸载方式："
      echo "  1) 保留数据与配置，仅卸载程序/服务/Nginx 站点"
      echo "  2) 彻底卸载：同时删除数据、配置、备份与证书"
      echo "  0) 取消"
      read -r -p "请输入 [0-2]: " uninstall_mode || uninstall_mode="0"
      case "$uninstall_mode" in
        1) uninstall_panel 0; exit 0 ;;
        2) uninstall_panel 1; exit 0 ;;
        0) : ;;
        *) warn "无效选项" ;;
      esac
      pause_menu
      ;;
    0)
      exit 0
      ;;
    *)
      warn "无效选项: ${choice}"
      pause_menu
      ;;
  esac
done
CDT_GUARD_MENU_EOF
chmod 0755 "$MENU_BIN"

rm -f /usr/local/bin/cdt-guard
cat > /usr/local/bin/cdt-guard <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
BIN="/opt/cdt-guard/bin/cdt-guard"
MENU="/opt/cdt-guard/bin/cdt-guard-menu"
case "${1:-}" in
  "") exec "$MENU" ;;
  menu) shift; exec "$MENU" "$@" ;;
  status) shift; exec "$MENU" --status "$@" ;;
  uninstall) shift; exec "$MENU" --uninstall "$@" ;;
  upgrade) shift; exec "$MENU" --upgrade "$@" ;;
  reconfigure) shift; exec "$MENU" --reconfigure "$@" ;;
  help|-h|--help) exec "$MENU" --help ;;
  admin|setup-token|migrate|serve)
    # Run as the service user so master.key/SQLite/WAL files stay service-owned.
    exec runuser -u cdt-guard -- "$BIN" "$@"
    ;;
  healthcheck|version) exec "$BIN" "$@" ;;
  *) exec "$BIN" "$@" ;;
esac
EOF
chmod 0755 /usr/local/bin/cdt-guard

cat > /usr/local/bin/cdt-guard-passwd <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
exec runuser -u cdt-guard -- /opt/cdt-guard/bin/cdt-guard admin reset-password --config /etc/cdt-guard/config.toml "$@"
EOF
cat > /usr/local/bin/cdt-guard-setup-token <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
exec runuser -u cdt-guard -- /opt/cdt-guard/bin/cdt-guard setup-token --config /etc/cdt-guard/config.toml "$@"
EOF
chmod 0755 /usr/local/bin/cdt-guard-passwd /usr/local/bin/cdt-guard-setup-token
save_installer_copy

# ---------- start & health check ----------
systemctl enable "$SERVICE" >/dev/null 2>&1 || true
# Do not let a start failure bypass the rollback path below.
systemctl restart "$SERVICE" >/dev/null 2>&1 || true

HEALTHY=0
for _ in $(seq 1 20); do
  if "$BIN" healthcheck --config "$CONFIG_FILE" >/dev/null 2>&1; then
    HEALTHY=1
    break
  fi
  sleep 1
done

if [[ "$HEALTHY" -ne 1 ]]; then
  warn "service did not become healthy; recent logs:"
  journalctl -u "$SERVICE" -n 40 --no-pager >&2 || true
  if [[ -f "$PREV_BIN" ]]; then
    warn "rolling back to the previous binary"
    systemctl stop "$SERVICE" >/dev/null 2>&1 || true
    mv -f "$PREV_BIN" "$BIN"
    PREV_BIN=""
    systemctl start "$SERVICE" >/dev/null 2>&1 || true
  else
    systemctl stop "$SERVICE" >/dev/null 2>&1 || true
  fi
  die "installation failed health check"
fi
systemctl is-active --quiet "$SERVICE" || die "service is not active after install"

if [[ "$FRESH" -eq 1 ]]; then
  if [[ "$ACCESS" == "domain" ]]; then
    rm -f "$DOMAIN_FILE" || true
    if ! configure_domain_https "$DOMAIN" "$EMAIL" "$BACKEND_PORT"; then
      warn "域名 HTTPS 自动配置失败；面板已安装并仅在本机 ${EFFECTIVE_LISTEN} 运行。"
      print_install_summary "fresh"
      log "修复后请执行: sudo cdt-guard reconfigure"
      exit 1
    fi
    printf '%s\n' "$DOMAIN" > "$DOMAIN_FILE" || die "写入域名标记失败"
    chmod 0644 "$DOMAIN_FILE" || true
    touch "${CONFIG_DIR}/cert-names" 2>/dev/null || true
    if ! grep -qxF "$DOMAIN" "${CONFIG_DIR}/cert-names" 2>/dev/null; then
      printf '%s\n' "$DOMAIN" >> "${CONFIG_DIR}/cert-names" 2>/dev/null || true
    fi
  else
    remove_nginx_site || true
    rm -f "$DOMAIN_FILE" || true
    if [[ -n "$LISTEN_HOST" ]] && ! is_loopback_host "$LISTEN_HOST"; then
      open_firewall_port "$LISTEN_PORT"
    fi
  fi
  print_install_summary "fresh"
elif [[ "$UPGRADE_RECONFIGURE" -eq 1 ]]; then
  if ! reconfigure_access_flow; then
    warn "升级后的访问方式配置失败，回滚到升级前的二进制..."
    systemctl stop "$SERVICE" >/dev/null 2>&1 || true
    if [[ -n "$PREV_BIN" && -f "$PREV_BIN" ]]; then
      mv -f "$PREV_BIN" "$BIN" || true
      PREV_BIN=""
    fi
    restart_and_check || warn "回滚二进制后健康检查未通过"
    exit 1
  fi
  exit 0
else
  print_install_summary "upgrade"
fi
