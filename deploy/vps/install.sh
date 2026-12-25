#!/usr/bin/env bash
set -euo pipefail

# Aimili Gateway 一键安装 / 升级 / 卸载脚本（纯 Go 单二进制，零 root 运行）
# 支持：Ubuntu 20.04+/Debian 11+ (linux/amd64, linux/arm64)
# 用法：
#   curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash
# 可选参数：
#   --domain <DOMAIN>          直连 HTTPS / ACME 域名（留空则使用自签证书 + 公网 IP）
#   --public-host <IP_OR_HOST> 订阅回退公网 IP / 主机名（默认自动探测公网 IPv4）
#   --version <TAG>            指定版本标签（默认拉取最新 Release，如 v2.6.0）
#   --repo <OWNER/REPO>        自定义 GitHub 仓库（默认 thzyh/aimili-gateway）
#   --mem-limit-mib <N>        Go 运行时内存软上限 MiB（默认 95，适合 512 MiB VPS）
#   --token <PAT>              可选 GitHub Token（私有仓库或避开 API 限流时使用）
#   --skip-bbr                 跳过 BBR 与小机 Swap 优化
#   --skip-firewall            跳过 UFW 防火墙放行配置
#   --uninstall                卸载服务与程序文件（默认保留 /var/lib/aimili-gateway 数据目录）
#   --purge                    配合 --uninstall 一并删除数据目录与系统用户

REPO="${AIMILI_REPO:-thzyh/aimili-gateway}"
VERSION="${AIMILI_VERSION:-latest}"
DOMAIN="${AIMILI_DOMAIN:-}"
PUBLIC_HOST="${AIMILI_PUBLIC_HOST:-}"
MEM_LIMIT_MIB="${AIMILI_MEM_LIMIT_MIB:-95}"
GITHUB_TOKEN="${GITHUB_TOKEN:-}"
SKIP_BBR=0
SKIP_FIREWALL=0
UNINSTALL=0
PURGE=0

APP_USER="aimili"
APP_GROUP="aimili"
INSTALL_DIR="/opt/aimili-gateway/bin"
BIN_PATH="${INSTALL_DIR}/aimili-gateway-v2"
DATA_DIR="/var/lib/aimili-gateway"
ENV_FILE="/etc/default/aimili-gateway-v2"
SERVICE_FILE="/etc/systemd/system/aimili-gateway-v2.service"
SERVICE_NAME="aimili-gateway-v2.service"

log()  { printf '\033[1;36m[Aimili]\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m[ OK ]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[WARN]\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m[ERR ]\033[0m %s\n' "$*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain)        DOMAIN="${2:-}"; shift 2 ;;
    --public-host)   PUBLIC_HOST="${2:-}"; shift 2 ;;
    --version)       VERSION="${2:-latest}"; shift 2 ;;
    --repo)          REPO="${2:-$REPO}"; shift 2 ;;
    --mem-limit-mib) MEM_LIMIT_MIB="${2:-95}"; shift 2 ;;
    --token)         GITHUB_TOKEN="${2:-}"; shift 2 ;;
    --skip-bbr)      SKIP_BBR=1; shift ;;
    --skip-firewall) SKIP_FIREWALL=1; shift ;;
    --uninstall)     UNINSTALL=1; shift ;;
    --purge)         PURGE=1; shift ;;
    -h|--help)
      sed -n '3,19p' "$0" | sed 's/^# \?//'
      exit 0
      ;;
    *) die "未知参数: $1（使用 --help 查看说明）" ;;
  esac
done

[[ "$(id -u)" -eq 0 ]] || die "请使用 root 或 sudo 运行此脚本"
[[ "$(uname -s)" == "Linux" ]] || die "仅支持 Linux 系统"
command -v systemctl >/dev/null 2>&1 || die "需要 systemd 环境"

if [[ "$UNINSTALL" -eq 1 ]]; then
  log "正在停止并卸载 ${SERVICE_NAME}..."
  systemctl disable --now "${SERVICE_NAME}" >/dev/null 2>&1 || true
  rm -f "${SERVICE_FILE}" "${ENV_FILE}"
  systemctl daemon-reload
  rm -rf "/opt/aimili-gateway"
  if [[ "$PURGE" -eq 1 ]]; then
    warn "已指定 --purge，正在删除数据目录 ${DATA_DIR} 与用户 ${APP_USER}"
    rm -rf "${DATA_DIR}"
    id -u "${APP_USER}" >/dev/null 2>&1 && userdel "${APP_USER}" >/dev/null 2>&1 || true
  else
    warn "已保留数据目录 ${DATA_DIR}（如需彻底清理请附加 --purge）"
  fi
  ok "卸载完成"
  exit 0
fi

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *) die "不支持的 CPU 架构: $(uname -m)" ;;
  esac
}

ensure_deps() {
  local missing=()
  for cmd in curl sha256sum; do
    command -v "$cmd" >/dev/null 2>&1 || missing+=("$cmd")
  done
  if [[ ${#missing[@]} -gt 0 ]]; then
    log "安装基础工具: ${missing[*]}"
    if command -v apt-get >/dev/null 2>&1; then
      apt-get update -qq && apt-get install -y -qq curl ca-certificates coreutils
    elif command -v dnf >/dev/null 2>&1; then
      dnf install -y -q curl ca-certificates coreutils
    elif command -v yum >/dev/null 2>&1; then
      yum install -y -q curl ca-certificates coreutils
    else
      die "缺少依赖 ${missing[*]}，请先手动安装"
    fi
  fi
}

gh_curl() {
  local url="$1"; shift
  local headers=(-H "User-Agent: aimili-gateway-installer")
  if [[ -n "$GITHUB_TOKEN" ]]; then
    headers+=(-H "Authorization: Bearer ${GITHUB_TOKEN}")
  fi
  curl -fsSL --retry 3 --retry-delay 2 --connect-timeout 15 "${headers[@]}" "$@" "$url"
}

detect_public_ip() {
  local ip=""
  for svc in "https://api.ipify.org" "https://ipv4.icanhazip.com" "https://ifconfig.me/ip"; do
    ip="$(curl -fsS --connect-timeout 5 "$svc" 2>/dev/null | tr -d '[:space:]' || true)"
    if [[ "$ip" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      echo "$ip"
      return 0
    fi
  done
  echo ""
}

setup_bbr_and_swap() {
  if [[ "$SKIP_BBR" -eq 1 ]]; then
    return 0
  fi
  if sysctl -n net.ipv4.tcp_available_congestion_control 2>/dev/null | grep -qw bbr; then
    cat >/etc/sysctl.d/99-aimili-bbr.conf <<'EOF'
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
EOF
    sysctl --system >/dev/null 2>&1 || true
    ok "已启用 TCP BBR + fq 拥塞控制"
  fi

  local mem_mb swap_mb
  mem_mb="$(awk '/MemTotal:/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 1024)"
  swap_mb="$(awk '/SwapTotal:/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 0)"
  if [[ "$mem_mb" -le 768 && "$swap_mb" -lt 256 && ! -f /swapfile ]]; then
    log "检测到小内存 VPS (${mem_mb} MiB)，创建 512 MiB Swap 安全兜底..."
    if fallocate -l 512M /swapfile 2>/dev/null || dd if=/dev/zero of=/swapfile bs=1M count=512 status=none; then
      chmod 600 /swapfile
      mkswap /swapfile >/dev/null
      swapon /swapfile
      grep -q '/swapfile' /etc/fstab || echo '/swapfile none swap sw 0 0' >> /etc/fstab
      ok "已启用 512 MiB Swap"
    fi
  fi
}

setup_firewall() {
  if [[ "$SKIP_FIREWALL" -eq 1 ]]; then
    return 0
  fi
  if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
    log "检测到 UFW 已启用，放行 80/tcp、443/tcp 与 24001:24008/tcp+udp..."
    ufw allow 80/tcp >/dev/null 2>&1 || true
    ufw allow 443/tcp >/dev/null 2>&1 || true
    ufw allow 24001:24008/tcp >/dev/null 2>&1 || true
    ufw allow 24001:24008/udp >/dev/null 2>&1 || true
    ok "UFW 端口规则已放行"
  fi
}

ensure_deps
ARCH="$(detect_arch)"
ASSET_NAME="aimili-gateway-v2-linux-${ARCH}"
log "目标仓库: ${REPO} | 架构: linux/${ARCH} | 版本: ${VERSION}"

API_URL="https://api.github.com/repos/${REPO}/releases/latest"
if [[ "$VERSION" != "latest" ]]; then
  API_URL="https://api.github.com/repos/${REPO}/releases/tags/${VERSION}"
fi

log "正在查询 GitHub Release 信息..."
RELEASE_JSON="$(gh_curl "$API_URL" -H "Accept: application/vnd.github+json")" || die "查询 Release 失败（请确认仓库已发布 Release，私有仓库请设置 GITHUB_TOKEN）"

TAG_NAME="$(printf '%s' "$RELEASE_JSON" | grep -m1 '"tag_name"' | sed -E 's/.*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/')"
[[ -n "$TAG_NAME" ]] || die "未能解析 Release 版本号"
log "命中版本: ${TAG_NAME}"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

# 解析二进制与 SHA256SUMS 下载链接（兼容公开仓浏览器链接与私有仓 API 链接）
extract_asset_url() {
  local want="$1"
  if [[ -n "$GITHUB_TOKEN" ]]; then
    printf '%s' "$RELEASE_JSON" | awk -v name="\"name\": \"${want}\"" '
      $0 ~ name { found=1 }
      found && /"url":/ { gsub(/.*"url":[[:space:]]*"|".*/, ""); print; exit }
    '
  else
    printf '%s' "$RELEASE_JSON" | awk -v name="\"name\": \"${want}\"" '
      $0 ~ name { found=1 }
      found && /"browser_download_url":/ { gsub(/.*"browser_download_url":[[:space:]]*"|".*/, ""); print; exit }
    '
  fi
}

BIN_URL="$(extract_asset_url "$ASSET_NAME")"
CKSUM_URL="$(extract_asset_url "SHA256SUMS")"
[[ -n "$BIN_URL" ]] || die "Release ${TAG_NAME} 中未找到资产 ${ASSET_NAME}"

DL_EXTRA=()
[[ -n "$GITHUB_TOKEN" ]] && DL_EXTRA=(-H "Accept: application/octet-stream")

log "正在下载 ${ASSET_NAME}..."
gh_curl "$BIN_URL" "${DL_EXTRA[@]}" -o "${TMP_DIR}/${ASSET_NAME}"

if [[ -n "$CKSUM_URL" ]]; then
  log "正在下载并校验 SHA256SUMS..."
  gh_curl "$CKSUM_URL" "${DL_EXTRA[@]}" -o "${TMP_DIR}/SHA256SUMS"
  EXPECTED_SHA="$(awk -v f="$ASSET_NAME" '{gsub(/^\*/, "", $2); if ($2 == f) {print $1; exit}}' "${TMP_DIR}/SHA256SUMS")"
  [[ -n "$EXPECTED_SHA" ]] || die "SHA256SUMS 中未找到 ${ASSET_NAME} 的校验值"
  ACTUAL_SHA="$(sha256sum "${TMP_DIR}/${ASSET_NAME}" | awk '{print $1}')"
  [[ "${ACTUAL_SHA,,}" == "${EXPECTED_SHA,,}" ]] || die "SHA256 校验失败！预期=${EXPECTED_SHA} 实际=${ACTUAL_SHA}"
  ok "SHA256 校验通过 (${ACTUAL_SHA:0:12}...)"
else
  warn "当前 Release 未提供 SHA256SUMS，跳过哈希校验"
fi

chmod 755 "${TMP_DIR}/${ASSET_NAME}"
"${TMP_DIR}/${ASSET_NAME}" --version || die "二进制冒烟自检失败"

# 若未传入域名/公网主机且此前已安装过，复用原环境文件
if [[ -f "$ENV_FILE" ]]; then
  # shellcheck disable=SC1090
  source "$ENV_FILE" || true
fi
if [[ -z "$PUBLIC_HOST" ]]; then
  PUBLIC_HOST="$(detect_public_ip)"
fi

# 创建零 root 系统用户与目录（/opt/aimili-gateway/bin 属主 aimili 保证面板在线更新可写）
if ! id -u "${APP_USER}" >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin "${APP_USER}"
fi
mkdir -p "${INSTALL_DIR}" "${DATA_DIR}"
chown -R "${APP_USER}:${APP_GROUP}" "/opt/aimili-gateway" "${DATA_DIR}"
chmod 755 "${INSTALL_DIR}"
chmod 700 "${DATA_DIR}"

# 原子安装二进制
install -m 755 -o "${APP_USER}" -g "${APP_GROUP}" "${TMP_DIR}/${ASSET_NAME}" "${BIN_PATH}.new"
mv -f "${BIN_PATH}.new" "${BIN_PATH}"

# 写入环境配置
cat >"${ENV_FILE}" <<EOF
AIMILI_DOMAIN=${DOMAIN}
AIMILI_PUBLIC_HOST=${PUBLIC_HOST}
EOF
chmod 644 "${ENV_FILE}"

# 写入零 root 加固 systemd 单元
cat >"${SERVICE_FILE}" <<EOF
[Unit]
Description=Aimili Gateway v2 (Pure-Go Single-Binary Residential VPN Gateway)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${APP_USER}
Group=${APP_GROUP}
ExecStart=${BIN_PATH} \\
  --data-dir=${DATA_DIR} \\
  --https-addr=:443 \\
  --http-addr=:80 \\
  --domain=\${AIMILI_DOMAIN} \\
  --public-host=\${AIMILI_PUBLIC_HOST} \\
  --mem-limit-mib=${MEM_LIMIT_MIB}
EnvironmentFile=-${ENV_FILE}
Restart=always
RestartSec=3
LimitNOFILE=65535

# 零 root 安全加固（仅授予绑定 80/443 的最小能力）
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${DATA_DIR} ${INSTALL_DIR}

[Install]
WantedBy=multi-user.target
EOF

setup_bbr_and_swap
setup_firewall

systemctl daemon-reload
systemctl enable "${SERVICE_NAME}" >/dev/null 2>&1
systemctl restart "${SERVICE_NAME}"

# 健康探活
log "等待网关启动并核查健康接口..."
HEALTH_OK=0
for _ in $(seq 1 15); do
  if curl -skf --max-time 2 https://127.0.0.1/healthz >/dev/null 2>&1; then
    HEALTH_OK=1
    break
  fi
  sleep 1
done
[[ "$HEALTH_OK" -eq 1 ]] || {
  journalctl -u "${SERVICE_NAME}" -n 25 --no-pager >&2 || true
  die "网关启动探活失败，请查看以上日志"
}

ACCESS_HOST="${DOMAIN:-${PUBLIC_HOST:-你的VPS公网IP}}"
echo ""
ok "=========================================================="
ok "Aimili Gateway (${TAG_NAME}) 安装与启动成功！"
ok "控制台地址 : https://${ACCESS_HOST}"
ok "系统服务   : systemctl status ${SERVICE_NAME}"
if [[ -f "${DATA_DIR}/initial-admin.txt" ]]; then
  ok "初始凭据   : ${DATA_DIR}/initial-admin.txt（首次登录后建议在系统设置中修改密码）"
fi
ok "在线更新   : 登录面板 → 系统设置 → 检查更新与在线升级（免 Token 一键升级/回滚）"
ok "=========================================================="
