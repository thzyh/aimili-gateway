#!/usr/bin/env bash
set -euo pipefail

# Aimili Gateway 一键安装 / OS 零成本瘦身 / 卸载脚本（纯 Go 单二进制，零 root 运行）
# 支持：Ubuntu 20.04+/Debian 11+ (linux/amd64, linux/arm64)
# 一键安装（512 MiB 小机默认自动完成 OS 层零成本瘦身 + BBR + Swap）：
#   curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash
# 仅执行 OS 层零成本瘦身（不安装程序）：
#   curl -fsSL https://raw.githubusercontent.com/thzyh/aimili-gateway/main/deploy/vps/install.sh | sudo bash -s -- --os-slim-only
# 可选参数：
#   --domain <DOMAIN>          直连 HTTPS / ACME 域名（留空则使用自签证书 + 公网 IP）
#   --public-host <IP_OR_HOST> 订阅回退公网 IP / 主机名（默认自动探测公网 IPv4）
#   --version <TAG>            指定版本标签（默认拉取最新 Release，如 v2.6.1）
#   --repo <OWNER/REPO>        自定义 GitHub 仓库（默认 thzyh/aimili-gateway）
#   --mem-limit-mib <N>        Go 运行时内存软上限 MiB（默认 95，适合 512 MiB VPS）
#   --token <PAT>              可选 GitHub Token（私有仓库或避开 API 限流时使用）
#   --os-slim-only             仅执行 OS 层零成本瘦身（含 BBR/zswap/Swap）后退出
#   --os-slim                  强制执行 OS 层零成本瘦身（默认对 <=768 MiB 小机自动启用）
#   --skip-os-slim             跳过 OS 层零成本瘦身
#   --skip-bbr                 跳过 BBR 与小机 Swap 优化
#   --skip-firewall            跳过 UFW 防火墙放行配置
#   -y, --non-interactive      非交互模式（跳过域名询问，适合无人值守自动化脚本）
#   --uninstall                卸载服务与程序文件（默认保留 /var/lib/aimili-gateway 数据目录）
#   --purge                    配合 --uninstall 一并删除数据目录与系统用户

REPO="${AIMILI_REPO:-thzyh/aimili-gateway}"
VERSION="${AIMILI_VERSION:-latest}"
DOMAIN="${AIMILI_DOMAIN:-}"
DOMAIN_ARG_SET=0
[[ -n "$DOMAIN" ]] && DOMAIN_ARG_SET=1
PUBLIC_HOST="${AIMILI_PUBLIC_HOST:-}"
MEM_LIMIT_MIB="${AIMILI_MEM_LIMIT_MIB:-95}"
GITHUB_TOKEN="${GITHUB_TOKEN:-}"
OS_SLIM_ONLY=0
FORCE_OS_SLIM=0
SKIP_OS_SLIM=0
SKIP_BBR=0
SKIP_FIREWALL=0
NON_INTERACTIVE=0
BBR_SWAP_DONE=0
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
    --domain)              DOMAIN="${2:-}"; DOMAIN_ARG_SET=1; shift 2 ;;
    --public-host)         PUBLIC_HOST="${2:-}"; shift 2 ;;
    --version)             VERSION="${2:-latest}"; shift 2 ;;
    --repo)                REPO="${2:-$REPO}"; shift 2 ;;
    --mem-limit-mib)       MEM_LIMIT_MIB="${2:-95}"; shift 2 ;;
    --token)               GITHUB_TOKEN="${2:-}"; shift 2 ;;
    --os-slim-only)        OS_SLIM_ONLY=1; FORCE_OS_SLIM=1; shift ;;
    --os-slim)             FORCE_OS_SLIM=1; shift ;;
    --skip-os-slim)        SKIP_OS_SLIM=1; shift ;;
    --skip-bbr)            SKIP_BBR=1; shift ;;
    --skip-firewall)       SKIP_FIREWALL=1; shift ;;
    -y|--non-interactive)  NON_INTERACTIVE=1; shift ;;
    --uninstall)           UNINSTALL=1; shift ;;
    --purge)               PURGE=1; shift ;;
    -h|--help)
      sed -n '3,25p' "$0" | sed 's/^# \?//'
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

setup_bbr_and_swap() {
  if [[ "$SKIP_BBR" -eq 1 || "$BBR_SWAP_DONE" -eq 1 ]]; then
    return 0
  fi
  BBR_SWAP_DONE=1
  modprobe tcp_bbr 2>/dev/null || true
  if sysctl -n net.ipv4.tcp_available_congestion_control 2>/dev/null | grep -qw bbr; then
    cat >/etc/sysctl.d/99-aimili-bbr.conf <<'EOF'
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
vm.swappiness = 20
EOF
    sysctl --system >/dev/null 2>&1 || true
    ok "已启用 TCP BBR + fq 拥塞控制（vm.swappiness=20）"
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

  # 尝试启用内核 zswap 内存压缩池（零额外进程，显著降低小机真实磁盘换页）
  if [[ -w /sys/module/zswap/parameters/enabled ]]; then
    echo 1 >/sys/module/zswap/parameters/enabled 2>/dev/null || true
    [[ -w /sys/module/zswap/parameters/max_pool_percent ]] && echo 20 >/sys/module/zswap/parameters/max_pool_percent 2>/dev/null || true
    if [[ "$(cat /sys/module/zswap/parameters/enabled 2>/dev/null || echo N)" == "Y" ]]; then
      ok "已启用内核 zswap 内存压缩（max_pool_percent=20）"
    fi
  fi
}

setup_os_slim() {
  if [[ "$SKIP_OS_SLIM" -eq 1 ]]; then
    return 0
  fi
  local mem_mb
  mem_mb="$(awk '/MemTotal:/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 1024)"
  if [[ "$FORCE_OS_SLIM" -ne 1 && "$mem_mb" -gt 768 ]]; then
    return 0
  fi

  local before_used before_avail
  before_used="$(free -m | awk '/^Mem:/ {print $3}')"
  before_avail="$(free -m | awk '/^Mem:/ {print $7}')"
  log "开始执行 OS 层零成本瘦身（当前内存：已用 ${before_used} MiB / 可用 ${before_avail} MiB / 总计 ${mem_mb} MiB）..."

  # 安全停用并屏蔽纯冗余后台服务（保留 ssh/networkd/resolved/timesyncd/ufw 与系统安全自动更新）
  local slim_units=(
    multipathd.service multipathd.socket
    ModemManager.service
    udisks2.service
    packagekit.service
    fwupd.service fwupd-refresh.timer
    snapd.service snapd.socket snapd.seeded.service
    polkit.service
    rsyslog.service syslog.socket
    do-agent.service
    motd-news.timer
  )

  local disabled_list=()
  for unit in "${slim_units[@]}"; do
    if systemctl list-unit-files "$unit" --no-legend 2>/dev/null | grep -q .; then
      systemctl stop "$unit" >/dev/null 2>&1 || true
      systemctl disable "$unit" >/dev/null 2>&1 || true
      systemctl mask "$unit" >/dev/null 2>&1 || true
      disabled_list+=("$unit")
    fi
  done

  # 限制 systemd-journald 内存、磁盘上限与 14 天保留周期，防止日志吃满小机内存与根分区
  mkdir -p /etc/systemd/journald.conf.d
  cat >/etc/systemd/journald.conf.d/99-aimili-slim.conf <<'EOF'
[Journal]
Storage=auto
SystemMaxUse=50M
RuntimeMaxUse=16M
RuntimeMaxFileSize=4M
MaxRetentionSec=14day
EOF
  systemctl restart systemd-journald >/dev/null 2>&1 || true
  journalctl --vacuum-time=14d --vacuum-size=50M >/dev/null 2>&1 || true

  # 每周一次轻量级系统日志与缓存定期清理（零常驻内存）
  cat >/etc/systemd/system/aimili-maintenance.service <<'EOF'
[Unit]
Description=Aimili Gateway Weekly Log & Cache Cleanup

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'journalctl --vacuum-time=14d --vacuum-size=50M >/dev/null 2>&1 || true; if command -v apt-get >/dev/null 2>&1; then apt-get -qq clean >/dev/null 2>&1 || true; apt-get -qq autoremove -y >/dev/null 2>&1 || true; fi'
EOF
  cat >/etc/systemd/system/aimili-maintenance.timer <<'EOF'
[Unit]
Description=Run Aimili Gateway Weekly Log & Cache Cleanup

[Timer]
OnCalendar=weekly
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
EOF
  systemctl daemon-reload >/dev/null 2>&1 || true
  systemctl enable --now aimili-maintenance.timer >/dev/null 2>&1 || true

  # 持久化重启后继续生效的 zswap 启动项（通过 systemd tmpfiles 或 rc）
  if [[ -w /sys/module/zswap/parameters/enabled ]]; then
    cat >/etc/systemd/system/aimili-zswap.service <<'EOF'
[Unit]
Description=Enable Linux kernel zswap for low-memory VPS
DefaultDependencies=no
After=local-fs.target

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'echo 1 > /sys/module/zswap/parameters/enabled; echo 20 > /sys/module/zswap/parameters/max_pool_percent'
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
EOF
    systemctl daemon-reload >/dev/null 2>&1 || true
    systemctl enable aimili-zswap.service >/dev/null 2>&1 || true
  fi

  setup_bbr_and_swap
  sleep 1

  local after_used after_avail saved
  after_used="$(free -m | awk '/^Mem:/ {print $3}')"
  after_avail="$(free -m | awk '/^Mem:/ {print $7}')"
  saved=$((before_used - after_used))
  ok "OS 层零成本瘦身完成（已屏蔽 ${#disabled_list[@]} 项冗余单元）"
  if [[ "$saved" -gt 0 ]]; then
    ok "内存对比：已用 ${before_used} MiB -> ${after_used} MiB（释放约 ${saved} MiB），可用 ${before_avail} MiB -> ${after_avail} MiB"
  else
    ok "内存状态：已用 ${after_used} MiB / 可用 ${after_avail} MiB（系统此前已处于精简低水位）"
  fi
}

if [[ "$OS_SLIM_ONLY" -eq 1 ]]; then
  setup_os_slim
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
# 先对小内存 VPS 做 OS 瘦身与 Swap 兜底，避免安装过程内存紧张
setup_os_slim
setup_bbr_and_swap

ARCH="$(detect_arch)"
ASSET_NAME="aimili-gateway-v2-linux-${ARCH}"
log "目标仓库: ${REPO} | 架构: linux/${ARCH} | 版本: ${VERSION}"

API_URL="https://api.github.com/repos/${REPO}/releases/latest"
if [[ "$VERSION" != "latest" ]]; then
  API_URL="https://api.github.com/repos/${REPO}/releases/tags/${VERSION}"
fi

log "正在查询 GitHub Release 信息..."
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

gh_curl "$API_URL" -H "Accept: application/vnd.github+json" -o "${TMP_DIR}/release.json" \
  || die "查询 Release 失败（请确认仓库已发布 Release，私有仓库请设置 GITHUB_TOKEN）"

parse_release_field() {
  local mode="$1" want="${2:-}"
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$mode" "$want" "${TMP_DIR}/release.json" "${GITHUB_TOKEN:+1}" <<'PY'
import json, sys
mode, want, path, has_tok = sys.argv[1], sys.argv[2], sys.argv[3], bool(sys.argv[4])
data = json.load(open(path, 'r', encoding='utf-8'))
if mode == 'tag':
    print(data.get('tag_name', ''))
elif mode == 'asset':
    for a in data.get('assets', []):
        if a.get('name') == want:
            print(a.get('url', '') if has_tok else a.get('browser_download_url', ''))
            break
PY
    return 0
  fi
  if [[ "$mode" == "tag" ]]; then
    grep -oE '"tag_name"[[:space:]]*:[[:space:]]*"[^"]+"' "${TMP_DIR}/release.json" | head -n1 | sed -E 's/.*"([^"]+)"$/\1/'
  elif [[ "$mode" == "asset" && -z "$GITHUB_TOKEN" ]]; then
    # 公开仓库标准 Release 资产直链（无 python3 时零依赖可靠兜底）
    if grep -q "\"${want}\"" "${TMP_DIR}/release.json"; then
      echo "https://github.com/${REPO}/releases/download/${TAG_NAME}/${want}"
    fi
  fi
}

TAG_NAME="$(parse_release_field tag)"
[[ -n "$TAG_NAME" ]] || die "未能解析 Release 版本号"
log "命中版本: ${TAG_NAME}"

BIN_URL="$(parse_release_field asset "$ASSET_NAME")"
CKSUM_URL="$(parse_release_field asset "SHA256SUMS")"
[[ -n "$BIN_URL" ]] || die "Release ${TAG_NAME} 中未找到资产 ${ASSET_NAME}"

DL_EXTRA=()
[[ -n "$GITHUB_TOKEN" ]] && DL_EXTRA=(-H "Accept: application/octet-stream")

log "正在下载 ${ASSET_NAME}..."
gh_curl "$BIN_URL" "${DL_EXTRA[@]}" -o "${TMP_DIR}/${ASSET_NAME}"

[[ -n "$CKSUM_URL" ]] || die "Release ${TAG_NAME} 缺少 SHA256SUMS 校验文件，已中止安装"
log "正在下载并校验 SHA256SUMS..."
gh_curl "$CKSUM_URL" "${DL_EXTRA[@]}" -o "${TMP_DIR}/SHA256SUMS"
EXPECTED_SHA="$(awk -v f="$ASSET_NAME" '{gsub(/^\*/, "", $2); if ($2 == f) {print $1; exit}}' "${TMP_DIR}/SHA256SUMS")"
[[ -n "$EXPECTED_SHA" ]] || die "SHA256SUMS 中未找到 ${ASSET_NAME} 的校验值"
ACTUAL_SHA="$(sha256sum "${TMP_DIR}/${ASSET_NAME}" | awk '{print $1}')"
[[ "${ACTUAL_SHA,,}" == "${EXPECTED_SHA,,}" ]] || die "SHA256 校验失败！预期=${EXPECTED_SHA} 实际=${ACTUAL_SHA}"
ok "SHA256 校验通过 (${ACTUAL_SHA:0:12}...)"

chmod 755 "${TMP_DIR}/${ASSET_NAME}"
"${TMP_DIR}/${ASSET_NAME}" --version || die "二进制冒烟自检失败"

# 若未传入域名/公网主机且此前已安装过，复用原环境文件
EXISTING_DOMAIN=""
EXISTING_PUBLIC_HOST=""
if [[ -f "$ENV_FILE" ]]; then
  # shellcheck disable=SC1090
  source "$ENV_FILE" || true
  EXISTING_DOMAIN="${AIMILI_DOMAIN:-}"
  EXISTING_PUBLIC_HOST="${AIMILI_PUBLIC_HOST:-}"
fi
if [[ "$DOMAIN_ARG_SET" -eq 0 && -n "$EXISTING_DOMAIN" ]]; then
  DOMAIN="$EXISTING_DOMAIN"
fi
if [[ -z "$PUBLIC_HOST" ]]; then
  PUBLIC_HOST="${EXISTING_PUBLIC_HOST:-$(detect_public_ip)}"
fi

# 交互询问是否配置直连域名（兼容 curl ... | sudo bash，直接从 /dev/tty 读取，无 TTY 自动跳过）
prompt_domain_if_interactive() {
  if [[ "$NON_INTERACTIVE" -eq 1 || "$DOMAIN_ARG_SET" -eq 1 ]]; then
    return 0
  fi
  if [[ ! -r /dev/tty || ! -w /dev/tty ]]; then
    return 0
  fi
  local ans="" input_dom=""
  echo "" >/dev/tty
  if [[ -n "$DOMAIN" ]]; then
    printf '\033[1;36m[Aimili]\033[0m 检测到已配置域名: \033[1;32m%s\033[0m，是否保留？[Y/n]: ' "$DOMAIN" >/dev/tty
    IFS= read -r ans </dev/tty || ans="Y"
    if [[ ! "${ans:-Y}" =~ ^[Nn]$ ]]; then
      return 0
    fi
    DOMAIN=""
  fi

  printf '\033[1;36m[Aimili]\033[0m 是否配置直连域名（用于自动申请 Let'\''s Encrypt 正式 HTTPS 与 Hysteria2 证书）？[y/N]: ' >/dev/tty
  IFS= read -r ans </dev/tty || ans="N"
  if [[ "$ans" =~ ^[Yy]$ ]]; then
    while true; do
      printf '\033[1;36m[Aimili]\033[0m 请输入已解析到本机 IP (%s) 的域名（直接回车跳过）: ' "${PUBLIC_HOST:-VPS公网IP}" >/dev/tty
      IFS= read -r input_dom </dev/tty || input_dom=""
      input_dom="$(printf '%s' "$input_dom" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
      input_dom="${input_dom#https://}"
      input_dom="${input_dom#http://}"
      input_dom="${input_dom%%/*}"
      if [[ -z "$input_dom" ]]; then
        warn "未输入域名，将使用自签证书 + 公网 IP 模式（后续可在面板系统设置中补填）"
        break
      fi
      if [[ "$input_dom" == *.* && "$input_dom" != .* && "$input_dom" != *. ]]; then
        DOMAIN="$input_dom"
        ok "已选择直连域名: ${DOMAIN}（请确保其 A 记录已指向 ${PUBLIC_HOST:-本机公网IP} 且未开启 Cloudflare 橙云）"
        break
      fi
      warn "域名格式无效（例如 gw.example.com），请重新输入或直接回车跳过"
    done
  else
    log "已跳过域名配置，将使用自签证书 + 公网 IP 访问（后续可在控制台系统设置中随时补填）"
  fi
}

prompt_domain_if_interactive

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
INIT_USER=""
INIT_PASS=""
if [[ -f "${DATA_DIR}/initial-admin.txt" ]]; then
  INIT_USER="$(awk -F'=' '/^username=/{sub(/^username=/,""); print; exit}' "${DATA_DIR}/initial-admin.txt" | tr -d '\r')"
  INIT_PASS="$(awk -F'=' '/^password=/{sub(/^password=/,""); print; exit}' "${DATA_DIR}/initial-admin.txt" | tr -d '\r')"
fi

echo ""
ok "=========================================================="
ok "Aimili Gateway (${TAG_NAME}) 安装与启动成功！"
ok "控制台地址 : https://${ACCESS_HOST}"
if [[ -n "$INIT_USER" && -n "$INIT_PASS" ]]; then
  ok "管理员账号 : ${INIT_USER}"
  ok "初始密码   : ${INIT_PASS}"
  ok "凭据文件   : ${DATA_DIR}/initial-admin.txt（首次登录后请立即在系统设置中修改密码）"
elif [[ -f "${DATA_DIR}/initial-admin.txt" ]]; then
  ok "初始凭据   : ${DATA_DIR}/initial-admin.txt（首次登录后建议在系统设置中修改密码）"
fi
ok "系统服务   : systemctl status ${SERVICE_NAME}"
ok "在线更新   : 登录面板 → 系统设置 → 检查更新与在线升级（免 Token 一键升级/回滚）"
ok "=========================================================="
