#!/usr/bin/env bash
# CDT Guard — one-click installer for Linux + systemd (amd64 / arm64)
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/YCJE/CDTMonitor/main/scripts/install.sh | sudo bash -s -- --mode single
#   sudo ./install.sh --mode multi
#   sudo ./install.sh --from-file ./cdt-guard_1.0.0_linux_amd64.tar.gz --sha256 <hex> --mode single
#   sudo ./install.sh --uninstall [--purge]
#
# Environment overrides:
#   CDT_GUARD_REPO=owner/repo            GitHub repository for release downloads
#   CDT_GUARD_VERSION=1.0.0              Release version (default: latest)
#   CDT_GUARD_DOWNLOAD_BASE=https://...  Full directory URL containing the release assets
#   CDT_GUARD_ALLOW_UNVERIFIED=1         Local --from-file only: skip checksum if no sidecar exists (not recommended)
#
# Security notes:
#   - Release archives are always verified against checksums.txt for remote installs.
#   - The panel listens on 127.0.0.1:43210 by default; expose it via an HTTPS reverse proxy.
#   - This script does not modify firewall rules, nginx, or caddy automatically.

set -euo pipefail

APP="cdt-guard"
SERVICE="${APP}.service"
SERVICE_USER="cdt-guard"
SERVICE_GROUP="cdt-guard"
INSTALL_DIR="/opt/cdt-guard"
BIN_DIR="${INSTALL_DIR}/bin"
BIN="${BIN_DIR}/cdt-guard"
DATA_DIR="/var/lib/cdt-guard"
CONFIG_DIR="/etc/cdt-guard"
CONFIG_FILE="${CONFIG_DIR}/config.toml"
UNIT_FILE="/etc/systemd/system/${SERVICE}"
BACKUP_DIR="/var/backups/cdt-guard"
REPO="${CDT_GUARD_REPO:-YCJE/CDTMonitor}"
VERSION="${CDT_GUARD_VERSION:-latest}"
DOWNLOAD_BASE="${CDT_GUARD_DOWNLOAD_BASE:-}"
ALLOW_UNVERIFIED="${CDT_GUARD_ALLOW_UNVERIFIED:-0}"

MODE="single"
LISTEN=""
LISTEN_SET=0
ARCHIVE=""
EXPECTED_SHA=""
TRUSTED_PROXIES=()
TRUSTED_SET=0
ACTION="install"
PURGE=0
MODE_SET=0

log()  { printf '[cdt-guard] %s\n' "$*"; }
warn() { printf '[cdt-guard] WARN: %s\n' "$*" >&2; }
die()  { printf '[cdt-guard] ERROR: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
CDT Guard installer

Options:
  --mode single|multi      Initial panel mode (default: single; can be changed later in settings)
  --listen ADDR            Listen address for fresh installs (default: 127.0.0.1:43210)
  --trusted-proxy CIDR     Trust X-Forwarded-* headers from this proxy CIDR (repeatable)
  --version X.Y.Z          Release version to install (default: latest)
  --from-file PATH|URL     Install from a local/remote release archive
  --sha256 HEX             Expected SHA-256 for --from-file
  --uninstall              Stop and remove the service and binaries (data is kept)
  --purge                  With --uninstall, also delete /var/lib/cdt-guard and /etc/cdt-guard
  -h, --help               Show this help

Examples:
  curl -fsSL https://raw.githubusercontent.com/YCJE/CDTMonitor/main/scripts/install.sh | sudo bash -s -- --mode single
  sudo bash install.sh --mode multi --trusted-proxy 127.0.0.1/32
  sudo bash install.sh --uninstall
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --mode) MODE="${2:-}"; MODE_SET=1; shift 2 ;;
    --mode=*) MODE="${1#*=}"; MODE_SET=1; shift ;;
    --listen) LISTEN="${2:-}"; LISTEN_SET=1; shift 2 ;;
    --listen=*) LISTEN="${1#*=}"; LISTEN_SET=1; shift ;;
    --trusted-proxy) TRUSTED_PROXIES+=("${2:-}"); TRUSTED_SET=1; shift 2 ;;
    --trusted-proxy=*) TRUSTED_PROXIES+=("${1#*=}"); TRUSTED_SET=1; shift ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --from-file) ARCHIVE="${2:-}"; shift 2 ;;
    --from-file=*) ARCHIVE="${1#*=}"; shift ;;
    --sha256) EXPECTED_SHA="${2:-}"; shift 2 ;;
    --sha256=*) EXPECTED_SHA="${1#*=}"; shift ;;
    --uninstall) ACTION="uninstall"; shift ;;
    --purge) PURGE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown option: $1 (use --help)" ;;
  esac
done

[[ "$MODE" == "single" || "$MODE" == "multi" ]] || die "--mode must be single or multi"
[[ "$ACTION" == "install" || "$ACTION" == "uninstall" ]] || die "invalid action"

need_root() {
  [[ "$(id -u)" -eq 0 ]] || die "please run as root (for example: sudo bash install.sh ...)"
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

uninstall() {
  need_root
  log "stopping and removing ${SERVICE}"
  if command -v systemctl >/dev/null 2>&1; then
    systemctl stop "$SERVICE" >/dev/null 2>&1 || true
    systemctl disable "$SERVICE" >/dev/null 2>&1 || true
    rm -f "$UNIT_FILE"
    systemctl daemon-reload >/dev/null 2>&1 || true
  else
    rm -f "$UNIT_FILE"
  fi
  rm -f /usr/local/bin/cdt-guard-passwd /usr/local/bin/cdt-guard-setup-token /usr/local/bin/cdt-guard
  rm -rf "$INSTALL_DIR"
  if [[ "$PURGE" -eq 1 ]]; then
    warn "purging data and configuration (this cannot be undone)"
    rm -rf "$DATA_DIR" "$CONFIG_DIR"
    log "CDT Guard and its data were removed."
  else
    log "CDT Guard binaries were removed. Data kept at ${DATA_DIR}, config kept at ${CONFIG_DIR}."
    log "Run with --purge to delete data and configuration too."
  fi
}

if [[ "$ACTION" == "uninstall" ]]; then
  uninstall
  exit 0
fi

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
  local archive_path="$1" archive_name expected actual
  archive_name="$(basename "$archive_path")"
  local extract_dir="${TMP_DIR}/extract"
  mkdir -p "$extract_dir"
  tar -xzf "$archive_path" -C "$extract_dir"
  local found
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
    # For remote archives, --sha256 is required unless a checksums URL is derivable.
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
if [[ -d "$DATA_DIR" ]]; then
  chown "$SERVICE_USER:$SERVICE_GROUP" "$DATA_DIR"
  chmod 0750 "$DATA_DIR"
else
  install -d -m 0750 -o "$SERVICE_USER" -g "$SERVICE_GROUP" "$DATA_DIR"
fi

FRESH=1
if [[ -f "$CONFIG_FILE" || -f "$BIN" ]]; then FRESH=0; fi

if [[ "$FRESH" -eq 0 ]]; then
  log "stopping existing service before upgrade"
  systemctl stop "$SERVICE" >/dev/null 2>&1 || true
  install -d -m 0700 "$BACKUP_DIR"
  BACKUP_FILE="${BACKUP_DIR}/pre-upgrade-$(date +%Y%m%d-%H%M%S).tar.gz"
  TAR_TARGETS=()
  [[ -d "$DATA_DIR" ]] && TAR_TARGETS+=("var/lib/cdt-guard")
  [[ -d "$CONFIG_DIR" ]] && TAR_TARGETS+=("etc/cdt-guard")
  if [[ ${#TAR_TARGETS[@]} -gt 0 ]]; then
    tar -czf "$BACKUP_FILE" -C / "${TAR_TARGETS[@]}" 2>/dev/null || warn "failed to create pre-upgrade backup; continuing"
    if [[ -f "$BACKUP_FILE" ]]; then chmod 0600 "$BACKUP_FILE"; log "pre-upgrade backup: ${BACKUP_FILE}"; fi
  fi
fi

# ---------- config ----------
if [[ ! -f "$CONFIG_FILE" ]]; then
  EFFECTIVE_LISTEN="${LISTEN:-127.0.0.1:43210}"
  PROXIES_TOML="[]"
  if [[ ${#TRUSTED_PROXIES[@]} -gt 0 ]]; then
    PROXIES_TOML="["
    sep=""
    for p in "${TRUSTED_PROXIES[@]}"; do
      PROXIES_TOML="${PROXIES_TOML}${sep}\"${p}\""
      sep=", "
    done
    PROXIES_TOML="${PROXIES_TOML}]"
  fi
  cat > "$CONFIG_FILE" <<EOF
# CDT Guard service configuration (read on start; restart service after editing).
# Application settings (pools, notifications, public access, admin password) live in the encrypted database via Web UI.

listen = "${EFFECTIVE_LISTEN}"
data_dir = "${DATA_DIR}"
initial_mode = "${MODE}"
# Only trust X-Forwarded-For / X-Forwarded-Proto from these proxy addresses.
# Example when Caddy/Nginx runs on the same host: ["127.0.0.1/32", "::1/128"]
trusted_proxies = ${PROXIES_TOML}
EOF
  chmod 0644 "$CONFIG_FILE"
  log "wrote ${CONFIG_FILE}"
else
  log "keeping existing ${CONFIG_FILE}"
fi

# ---------- install binary atomically ----------
PREV_BIN="${BIN_DIR}/.cdt-guard.prev.$$"
if [[ -f "$BIN" ]]; then
  cp -p "$BIN" "$PREV_BIN"
fi
install -m 0755 -o root -g root "$NEW_BIN" "${BIN_DIR}/.cdt-guard.new.$$"
mv -f "${BIN_DIR}/.cdt-guard.new.$$" "$BIN"
log "installed ${BIN} (${ARCHIVE_NAME})"

# ---------- systemd unit ----------
cat > "$UNIT_FILE" <<'EOF'
[Unit]
Description=CDT Guard - Aliyun CDT traffic guard for ECS
Documentation=https://github.com/YCJE/CDTMonitor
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
ReadWritePaths=/var/lib/cdt-guard

[Install]
WantedBy=multi-user.target
EOF
chmod 0644 "$UNIT_FILE"
systemctl daemon-reload

# ---------- CLI wrappers (run as the service user to keep file permissions correct) ----------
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
ln -sf "$BIN" /usr/local/bin/cdt-guard

# ---------- start & health check ----------
systemctl enable "$SERVICE" >/dev/null 2>&1 || true
systemctl restart "$SERVICE"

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

EFFECTIVE_LISTEN="$(awk -F'"' '/^listen[[:space:]]*=/{print $2; exit}' "$CONFIG_FILE")"
EFFECTIVE_PORT="${EFFECTIVE_LISTEN##*:}"
EFFECTIVE_PORT="${EFFECTIVE_PORT:-43210}"

printf '\n'
log "=============================================="
log "CDT Guard is installed and running."
log "  Service:   systemctl status ${SERVICE}"
log "  Logs:      journalctl -u ${SERVICE} -f"
log "  Data:      ${DATA_DIR}"
log "  Config:    ${CONFIG_FILE}"
if [[ "$FRESH" -eq 1 ]]; then
  log ""
  log "1) Reach the panel securely. From your computer run:"
  log "     ssh -N -L ${EFFECTIVE_PORT}:127.0.0.1:${EFFECTIVE_PORT} <user>@<this-server>"
  log "   Then open http://127.0.0.1:${EFFECTIVE_PORT} in your browser."
  log "   Or configure an HTTPS reverse proxy (Caddy/Nginx) to 127.0.0.1:${EFFECTIVE_PORT}"
  log "   and add the proxy address to trusted_proxies in ${CONFIG_FILE}."
  log ""
  if [[ -s "${DATA_DIR}/setup.token" ]]; then
    log "2) First-run setup token:"
    printf '\n    %s\n\n' "$(cat "${DATA_DIR}/setup.token")"
    log "   The token is one-time and stored in ${DATA_DIR}/setup.token (0600, ${SERVICE_USER})."
    log "   If it is lost: sudo cdt-guard-setup-token --rotate"
  else
    log "2) Setup token not found; run: sudo cdt-guard-setup-token --rotate"
  fi
else
  log "Upgrade complete; existing data and configuration were preserved."
fi
log ""
log "Useful commands:"
log "  sudo cdt-guard-passwd              reset the admin password locally"
log "  sudo cdt-guard-setup-token --rotate regenerate setup token before initialization"
log "  sudo bash install.sh --version ${VERSION}   upgrade to a pinned release"
log "  sudo bash install.sh --uninstall           remove binaries (data kept)"
log "=============================================="
