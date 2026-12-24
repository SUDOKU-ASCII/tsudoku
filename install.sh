#!/usr/bin/env bash
# tsudoku-dash: install a tsudoku server, then manage it from a TUI.
#
#	bash install.sh                 install, or open the panel if installed
#	tsudoku-dash                    the panel
#	tsudoku-dash dash               the live dashboard
#	tsudoku-dash status             plain-text status
#	tsudoku-dash link [ALIAS]       the users' links
#	tsudoku-dash user list|add|del|block|unblock|limit|rekey ...
#	tsudoku-dash set port|fallback|outbound|udp|httpht|padding|reverse|host|log VALUE
#	tsudoku-dash restart|start|stop|logs
#	tsudoku-dash upgrade [TAG]
#	tsudoku-dash uninstall [--purge]
#
# As root it installs to /usr/local/bin and /etc/tsudoku and runs under
# systemd or OpenRC; as another user, to ~/.local/bin and ~/.config/tsudoku,
# under systemd --user or a supervised background loop. It runs on Linux,
# amd64 or arm64, in KVM, LXC, OpenVZ or on bare metal. Every question of
# the installer can be answered from the environment; see install_help.
#
# tsudoku-dash is part of tsudoku, GPL-3.0-or-later.

DASH_VERSION=1
REPO=${TSUDOKU_REPO:-SUDOKU-ASCII/tsudoku}
GH_PROXY=${TSUDOKU_GH_PROXY:-}
SELF_URL="https://raw.githubusercontent.com/${REPO}/main/install.sh"

set -o pipefail
umask 077

# ── Locale and style ─────────────────────────────────────────────────────

ZH=0
case "${TSUDOKU_LANG:-${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}}" in zh* | ZH*) ZH=1 ;; esac

# L ZH EN prints the text of the language in use.
L() { if [[ $ZH == 1 ]]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }

UTF8=0
case "${LC_ALL:-${LC_CTYPE:-${LANG:-}}}" in *[Uu][Tt][Ff]-8* | *[Uu][Tt][Ff]8*) UTF8=1 ;; esac
[[ ${TSUDOKU_ASCII:-} == 1 ]] && UTF8=0

TTY=0
if [[ -t 1 ]] && { [[ -t 0 ]] || { : </dev/tty; } 2>/dev/null; }; then TTY=1; fi
[[ ${TSUDOKU_YES:-} == 1 ]] && TTY=0
if [[ $TTY == 1 ]]; then
	if [[ -t 0 ]]; then exec 3<&0; else exec 3</dev/tty; fi
else
	exec 3</dev/null
fi

if [[ $TTY == 1 && -z ${NO_COLOR:-} && ${TERM:-dumb} != dumb ]]; then
	R=$'\e[0m' B=$'\e[1m' D=$'\e[2m' REV=$'\e[7m'
	C_BLUE=$'\e[38;5;117m' C_PINK=$'\e[38;5;218m' C_OK=$'\e[32m' C_WARN=$'\e[33m' C_ERR=$'\e[31m'
	CLR=$'\e[K'
else
	R='' B='' D='' REV='' C_BLUE='' C_PINK='' C_OK='' C_WARN='' C_ERR='' CLR=''
fi
if [[ $UTF8 == 1 ]]; then
	G_ON='●' G_OFF='○' G_X='✕' G_WARN='!' G_PTR='❯' G_DOT='·' G_UP='↑' G_DN='↓' G_H='─' G_BAR='█' G_BAR0='░'
	SPARK=(▁ ▂ ▃ ▄ ▅ ▆ ▇ █)
else
	G_ON='*' G_OFF='o' G_X='x' G_WARN='!' G_PTR='>' G_DOT='|' G_UP='^' G_DN='v' G_H='-' G_BAR='#' G_BAR0='.'
	SPARK=(_ . - - '=' '=' '#' '#')
fi

info() { printf '  %s%s%s %s\n' "$C_BLUE" "$G_PTR" "$R" "$*"; }
ok() { printf '  %s%s%s %s\n' "$C_OK" "$G_ON" "$R" "$*"; }
warn() { printf '  %s%s%s %s\n' "$C_WARN" "$G_WARN" "$R" "$*" >&2; }
err() { printf '  %s%s%s %s\n' "$C_ERR" "$G_X" "$R" "$*" >&2; }
die() {
	ui_restore
	err "$*"
	exit 1
}

# ── Paths and state ──────────────────────────────────────────────────────

if [[ $(id -u) == 0 ]]; then
	ROOT=1
	BIN_DIR=${TSUDOKU_BIN_DIR:-/usr/local/bin}
	CONF_DIR=${TSUDOKU_DIR:-/etc/tsudoku}
	LOG_FILE=/var/log/tsudoku.log
else
	ROOT=0
	BIN_DIR=${TSUDOKU_BIN_DIR:-$HOME/.local/bin}
	CONF_DIR=${TSUDOKU_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/tsudoku}
	LOG_FILE=$CONF_DIR/tsudoku.log
fi
BIN=$BIN_DIR/tsudoku
DASH_BIN=$BIN_DIR/tsudoku-dash
CONF=$CONF_DIR/server.json
STATE=$CONF_DIR/dash.env
SVC=tsudoku
JQ=jq

# State kept between runs, in dash.env. S_PREV is the version of $BIN.bak.
S_HOST='' S_HTTPHT_HOST='' S_LOW_ENTROPY=false S_VERSION='' S_PREV='' S_MODE='' S_FW_PORTS='' S_LANG=''
S_KEYS='S_HOST S_HTTPHT_HOST S_LOW_ENTROPY S_VERSION S_PREV S_MODE S_FW_PORTS S_LANG'

state_load() {
	[[ -f $STATE ]] || return 0
	local k v
	while IFS='=' read -r k v; do
		[[ $k =~ ^S_[A-Z_]+$ && " $S_KEYS " == *" $k "* ]] && printf -v "$k" '%s' "$v"
	done <"$STATE"
	if [[ -z ${TSUDOKU_LANG:-} && -n $S_LANG ]]; then
		if [[ $S_LANG == zh ]]; then ZH=1; else ZH=0; fi
	fi
}

state_save() {
	mkdir -p "$CONF_DIR" || return 1
	{
		local k
		for k in $S_KEYS; do
			printf '%s=%s\n' "$k" "${!k//$'\n'/}"
		done
	} >"$STATE.tmp" && mv "$STATE.tmp" "$STATE"
}

# ── Small helpers ────────────────────────────────────────────────────────

have() { command -v "$1" >/dev/null 2>&1; }
is_port() { [[ $1 =~ ^[0-9]+$ ]] && (($1 >= 1 && $1 <= 65535)); }
is_alias() { [[ $1 =~ ^[A-Za-z0-9._-]{1,32}$ ]]; }
is_number01() { [[ $1 =~ ^(0(\.[0-9]+)?|1(\.0+)?|\.[0-9]+)$ ]]; }
is_nonneg() { [[ $1 =~ ^[0-9]+(\.[0-9]+)?$ ]]; }
is_host() { [[ $1 =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ || $1 =~ ^\[?[0-9A-Fa-f:.]+\]?$ ]]; }
is_hostport() {
	local h=${1%:*} p=${1##*:}
	[[ $1 == *:* ]] && is_port "$p" && is_host "$h"
}
is_fallback() { is_hostport "$1" || [[ $1 =~ ^https?://[^/[:space:]]+(/.*)?$ ]]; }
is_socks() { [[ $1 =~ ^socks5h?://([^@/[:space:]]+@)?[^@/[:space:]]+:[0-9]+/?$ ]]; }
is_url() { [[ $1 =~ ^https?://[^[:space:]]+$ ]]; }
is_any() { :; }

# bracket HOST puts an IPv6 address in brackets.
bracket() { case $1 in \[*) printf '%s' "$1" ;; *:*) printf '[%s]' "$1" ;; *) printf '%s' "$1" ;; esac; }

# fmt_bytes N prints N bytes in decimal units, as quotas are: 1.2 GB.
fmt_bytes() {
	local n=${1%.*} u=(B KB MB GB TB PB) i=0 d=1
	[[ $n =~ ^[0-9]+$ ]] || n=0
	while ((n >= d * 1000 && i < 5)); do ((d *= 1000, i++)); done
	if ((i == 0)); then printf '%d B' "$n"; else printf '%d.%d %s' $((n / d)) $((n * 10 / d % 10)) "${u[i]}"; fi
}
fmt_rate() { printf '%s/s' "$(fmt_bytes "$1")"; }
fmt_dur() {
	local s=${1%.*} out=''
	[[ $s =~ ^[0-9]+$ ]] || s=0
	(($s >= 86400)) && out+="$((s / 86400))d "
	(($s >= 3600)) && out+="$((s % 86400 / 3600))h "
	out+="$((s % 3600 / 60))m"
	printf '%s' "$out"
}

rand_hex() { od -An -N"${1:-16}" -tx1 /dev/urandom | tr -d ' \n'; }

# port_in_use PORT: something listens on TCP PORT.
port_in_use() {
	local hex
	if have ss; then
		ss -Htln 2>/dev/null | awk '{print $4}' | grep -Eq "[:.]$1\$" && return 0
		return 1
	fi
	printf -v hex '%04X' "$1"
	cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk -v p=":$hex" '$4 == "0A" && substr($2, length($2) - 4) == p {f = 1} END {exit !f}'
}

unprivileged_start() { cat /proc/sys/net/ipv4/ip_unprivileged_port_start 2>/dev/null || echo 1024; }

port_ok() { # PORT [CURRENT]: usable for listening
	is_port "$1" || return 1
	[[ $ROOT == 0 ]] && (($1 < $(unprivileged_start))) && return 1
	[[ $1 == "${2:-}" ]] && return 0
	! port_in_use "$1"
}

random_port() {
	local p i
	for i in $(seq 1 50); do
		p=$((20000 + $(od -An -N2 -tu2 /dev/urandom | tr -d ' ') % 40000))
		port_in_use "$p" || {
			echo "$p"
			return
		}
	done
	echo 45443
}

# ── System detection ─────────────────────────────────────────────────────

detect_arch() {
	case $(uname -m) in
	x86_64 | amd64) ARCH=amd64 ;;
	aarch64 | arm64 | armv8*) ARCH=arm64 ;;
	*) ARCH=$(uname -m) ;;
	esac
}

detect_virt() {
	VIRT=''
	if have systemd-detect-virt; then
		VIRT=$(systemd-detect-virt -c 2>/dev/null)
		[[ $VIRT == none || -z $VIRT ]] && VIRT=$(systemd-detect-virt -v 2>/dev/null)
	fi
	if [[ -z $VIRT || $VIRT == none ]]; then
		if [[ -f /proc/user_beancounters || -d /proc/vz ]] && [[ ! -d /proc/bc ]]; then
			VIRT=openvz
		elif [[ -f /.dockerenv ]]; then
			VIRT=docker
		elif grep -qa 'container=lxc' /proc/1/environ 2>/dev/null || grep -q '/lxc/' /proc/1/cgroup 2>/dev/null; then
			VIRT=lxc
		elif grep -q '^flags.* hypervisor' /proc/cpuinfo 2>/dev/null; then
			VIRT=vm
		else
			VIRT=none
		fi
	fi
	case $VIRT in lxc | lxc-libvirt | openvz | docker | podman | systemd-nspawn | wsl | container-other) CONTAINER=1 ;; *) CONTAINER=0 ;; esac
}

virt_name() {
	case $VIRT in
	none | '') L '物理机' 'bare metal' ;;
	kvm | qemu) echo KVM ;;
	lxc | lxc-libvirt) echo LXC ;;
	openvz) echo OpenVZ ;;
	*) echo "$VIRT" ;;
	esac
}

# detect_mode sets S_MODE to how the server runs: systemd, systemd-user,
# openrc or loop, unless TSUDOKU_SERVICE says.
detect_mode() {
	if [[ -n ${TSUDOKU_SERVICE:-} ]]; then
		S_MODE=$TSUDOKU_SERVICE
		return
	fi
	if [[ $ROOT == 1 ]]; then
		if [[ -d /run/systemd/system ]] && have systemctl; then
			S_MODE=systemd
		elif have rc-service && have openrc-run; then
			S_MODE=openrc
		else
			S_MODE=loop
		fi
	elif have systemctl && systemctl --user show-environment >/dev/null 2>&1; then
		S_MODE=systemd-user
	else
		S_MODE=loop
	fi
}

detect_pkg() {
	PKG=''
	local p
	for p in apt-get dnf yum apk pacman zypper; do have "$p" && PKG=$p && return; done
}

pkg_install() {
	[[ $ROOT == 1 ]] || return 1
	detect_pkg
	case $PKG in
	apt-get) DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null 2>&1; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$@" >/dev/null 2>&1 ;;
	dnf | yum) "$PKG" install -y -q "$@" >/dev/null 2>&1 ;;
	apk) apk add --no-cache -q "$@" >/dev/null 2>&1 ;;
	pacman) pacman -Sy --noconfirm --needed "$@" >/dev/null 2>&1 ;;
	zypper) zypper -n -q install "$@" >/dev/null 2>&1 ;;
	*) return 1 ;;
	esac
}

# fetch URL FILE downloads URL to FILE, or to standard output if FILE is -.
fetch() {
	if have curl; then
		if [[ $2 == - ]]; then curl -fsSL --connect-timeout 10 --retry 2 "$1"; else curl -fsSL --connect-timeout 10 --retry 2 -o "$2" "$1"; fi
	elif have wget; then
		wget -q -T 15 -t 2 -O "$2" "$1"
	else
		return 1
	fi
}

gh_url() { printf '%s%s' "$GH_PROXY" "$1"; }

ensure_deps() {
	have curl || have wget || pkg_install curl ca-certificates || die "$(L '需要 curl 或 wget' 'curl or wget is required')"
	have od || pkg_install coreutils || die "od: $(L '缺失' 'missing')"
	if have jq; then
		JQ=jq
	elif [[ -x $BIN_DIR/jq ]]; then
		JQ=$BIN_DIR/jq
	elif pkg_install jq && have jq; then
		JQ=jq
	else
		[[ $ARCH == amd64 || $ARCH == arm64 ]] || die "$(L '请先安装 jq' 'please install jq first')"
		info "$(L '下载 jq' 'downloading jq')"
		mkdir -p "$BIN_DIR"
		fetch "$(gh_url "https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-$ARCH")" "$BIN_DIR/jq.tmp" &&
			chmod 755 "$BIN_DIR/jq.tmp" && mv "$BIN_DIR/jq.tmp" "$BIN_DIR/jq" || die "$(L '无法下载 jq' 'could not download jq')"
		JQ=$BIN_DIR/jq
	fi
}

# ── Releases ─────────────────────────────────────────────────────────────

# releases prints "tag prerelease date" of recent releases, newest first.
# The repository keeps the releases of sudoku v1 (v0.*), whose binaries are
# another program; they are left out.
releases() {
	fetch "https://api.github.com/repos/$REPO/releases?per_page=${1:-10}" - 2>/dev/null |
		$JQ -r '.[] | select((.draft | not) and (.tag_name | startswith("v0.") | not))
			| "\(.tag_name) \(.prerelease) \(.published_at[:10])"' 2>/dev/null
}

# latest_tag prints the newest release, or the newest pre-release if none.
latest_tag() {
	local list
	list=$(releases 20) || return 1
	[[ -n $list ]] || return 1
	awk '$2 == "false" {print $1; f = 1; exit} END {if (!f) exit 1}' <<<"$list" || awk 'NR == 1 {print $1}' <<<"$list"
}

# download_binary TAG FILE puts the server of release TAG in FILE.
download_binary() {
	local tag=$1 out=$2 asset="tsudoku-linux-$ARCH" sums sum
	if [[ -n ${TSUDOKU_BINARY:-} ]]; then
		cp "$TSUDOKU_BINARY" "$out" && chmod 755 "$out"
		return
	fi
	if [[ $ARCH != amd64 && $ARCH != arm64 ]]; then
		have go || die "$(L "没有 $ARCH 的预编译文件：请安装 Go 1.26+ 后重试，或用 TSUDOKU_BINARY 指定可执行文件" "no prebuilt binary for $ARCH: install Go 1.26+ and retry, or point TSUDOKU_BINARY at one")"
		info "$(L "用 Go 从源码构建 $tag" "building $tag from source with Go")"
		local gobin
		gobin=$(mktemp -d) || return 1
		CGO_ENABLED=0 GOBIN=$gobin go install -trimpath -ldflags '-s -w' "github.com/SUDOKU-ASCII/tsudoku/cmd/tsudoku@$tag" || return 1
		mv "$gobin/tsudoku" "$out" && rm -rf "$gobin"
		return
	fi
	info "$(L "下载 $tag ($asset)" "downloading $tag ($asset)")"
	fetch "$(gh_url "https://github.com/$REPO/releases/download/$tag/$asset")" "$out" || return 1
	if sums=$(fetch "$(gh_url "https://github.com/$REPO/releases/download/$tag/SHA256SUMS")" - 2>/dev/null) && have sha256sum; then
		sum=$(awk -v a="$asset" '$2 == a || $2 == "*" a {print $1}' <<<"$sums")
		if [[ -n $sum ]] && [[ $(sha256sum "$out" | awk '{print $1}') != "$sum" ]]; then
			rm -f "$out"
			die "$(L 'SHA-256 校验失败' 'SHA-256 mismatch'): $asset"
		fi
		[[ -n $sum ]] && ok "SHA-256 $(L '校验通过' 'verified')"
	fi
	chmod 755 "$out"
}

# install_binary TAG installs release TAG, keeping the old binary as .bak.
install_binary() {
	local tag=$1 tmp
	mkdir -p "$BIN_DIR" || return 1
	tmp=$BIN.new
	download_binary "$tag" "$tmp" || {
		rm -f "$tmp"
		err "$(L '下载失败' 'download failed')"
		return 1
	}
	"$tmp" keygen >/dev/null 2>&1 || {
		rm -f "$tmp"
		err "$(L '下载的文件无法在本机运行' 'the downloaded binary does not run here')"
		return 1
	}
	if [[ -x $BIN ]]; then
		cp -f "$BIN" "$BIN.bak"
		S_PREV=$S_VERSION
	fi
	mv -f "$tmp" "$BIN"
	S_VERSION=$tag
	state_save
}

# ── Configuration ────────────────────────────────────────────────────────

cfg() { $JQ -r "$1 // empty" "$CONF" 2>/dev/null; }

# cfg_edit FILTER [ARGS...] rewrites the configuration through jq.
cfg_edit() {
	local f=$1
	shift
	$JQ "$@" "$f" "$CONF" >"$CONF.tmp" && [[ -s $CONF.tmp ]] && chmod 600 "$CONF.tmp" && mv "$CONF.tmp" "$CONF" || {
		rm -f "$CONF.tmp"
		err "$(L '写入配置失败' 'could not write the configuration')"
		return 1
	}
}

cfg_port() { cfg .listen | sed 's/.*://'; }
api_addr() { cfg .api.listen | sed 's/^:/127.0.0.1:/; s/^0\.0\.0\.0:/127.0.0.1:/; s/^\[::\]:/127.0.0.1:/'; }

# api PATH calls the server's API.
api() {
	local a s
	a=$(api_addr)
	[[ -n $a ]] || return 1
	s=$(cfg .api.secret)
	if have curl; then
		curl -fsS -m 2 ${s:+-H "Authorization: Bearer $s"} "http://$a$1" 2>/dev/null
	else
		wget -qO- -T 2 ${s:+--header="Authorization: Bearer $s"} "http://$a$1" 2>/dev/null
	fi
}

ensure_api() {
	[[ -n $(cfg .api.listen) ]] && return 0
	local p
	p=$(random_port)
	cfg_edit '.api = {listen: $l, secret: $s}' --arg l "127.0.0.1:$p" --arg s "$(rand_hex 16)"
}

# keygen sets K_PRIV, K_PUB and K_CRED to a new key pair.
keygen() {
	local out
	out=$("$BIN" keygen) || return 1
	K_PRIV=$(awk '/^private-key:/ {print $2}' <<<"$out")
	K_PUB=$(awk '/^public-key:/ {print $2}' <<<"$out")
	K_CRED=$(awk '/^credential:/ {print $2}' <<<"$out")
	[[ -n $K_PRIV && -n $K_PUB && -n $K_CRED ]]
}

write_config() { # PORT FALLBACK
	local udp=${TSUDOKU_UDP:-on} httpht=${TSUDOKU_HTTPHT:-false} pad=${TSUDOKU_PADDING:-0} out=${TSUDOKU_OUTBOUND:-direct}
	keygen || return 1
	mkdir -p "$CONF_DIR/clients" && chmod 700 "$CONF_DIR"
	printf '%s\n' "$K_PUB" >"$CONF_DIR/server.pub"
	$JQ -n --arg listen ":$1" --arg key "$K_PRIV" --arg fb "$2" --arg udp "$udp" --argjson httpht "$httpht" \
		--argjson pad "$pad" --arg out "$out" --arg api "127.0.0.1:$(random_port)" --arg secret "$(rand_hex 16)" '
		{listen: $listen, "private-key": $key, users: []}
		+ (if $udp == "force" then {} else {fallback: $fb} end) + {udp: $udp}
		+ (if $httpht then {httpht: {enable: true}} else {} end)
		+ (if $pad != 0 then {"padding-rate": $pad} else {} end)
		+ (if $out != "direct" then {outbound: $out} else {} end)
		+ {api: {listen: $api, secret: $secret}, log: "info"}' >"$CONF.tmp" && chmod 600 "$CONF.tmp" && mv "$CONF.tmp" "$CONF"
}

# ── Users ────────────────────────────────────────────────────────────────

user_exists() { $JQ -e --arg a "$1" 'any(.users[]?; .alias == $a)' "$CONF" >/dev/null 2>&1; }

user_add() { # ALIAS [CREDENTIAL]
	is_alias "$1" || {
		err "$(L '用户名只能含字母、数字、. _ -，至多 32 个字符' 'an alias is up to 32 letters, digits, ".", "_" and "-"')"
		return 1
	}
	user_exists "$1" && {
		err "$(L "用户 $1 已存在" "user $1 exists")"
		return 1
	}
	local cred=${2:-}
	if [[ -z $cred ]]; then
		[[ -s $CONF_DIR/server.pub ]] || {
			err "$CONF_DIR/server.pub: $(L '缺失：请写入服务端公钥' 'missing: put the server public key in it')"
			return 1
		}
		keygen || return 1
		cred=$K_CRED
		mkdir -p "$CONF_DIR/clients"
		$JQ -n --arg sk "$(<"$CONF_DIR/server.pub")" --arg pk "$K_PRIV" '{"server-key": $sk, "private-key": $pk}' >"$CONF_DIR/clients/$1.json"
	fi
	cfg_edit '.users += [{alias: $a, key: $k}]' --arg a "$1" --arg k "$cred"
}

user_del() {
	user_exists "$1" || {
		err "$(L "没有用户 $1" "no user $1")"
		return 1
	}
	cfg_edit 'del(.users[] | select(.alias == $a))' --arg a "$1" && rm -f "$CONF_DIR/clients/$1.json"
}

user_block() { # ALIAS true|false
	user_exists "$1" || return 1
	cfg_edit '(.users[] | select(.alias == $a)) |= (if $b then .blocked = true else del(.blocked) end)' --arg a "$1" --argjson b "$2"
}

user_limit() { # ALIAS DOWN UP DATA (Mbit/s, Mbit/s, GB; 0 unlimited)
	user_exists "$1" || return 1
	local v
	for v in "$2" "$3" "$4"; do
		is_nonneg "$v" || {
			err "$(L '应为非负数' 'not a non-negative number'): $v"
			return 1
		}
	done
	# Numbers go in as strings: --argjson refuses 05 or 1., which a person types.
	cfg_edit '($d | tonumber) as $d | ($u | tonumber) as $u | ($q | tonumber) as $q
		| (.users[] | select(.alias == $a)) |= (
		(if $d == 0 and $u == 0 then del(.bandwidth) else .bandwidth = [$d, $u] end)
		| (if $q == 0 then del(.data) else .data = $q end))' \
		--arg a "$1" --arg d "$2" --arg u "$3" --arg q "$4"
}

user_rekey() {
	user_exists "$1" || return 1
	keygen || return 1
	$JQ -n --arg sk "$(<"$CONF_DIR/server.pub")" --arg pk "$K_PRIV" '{"server-key": $sk, "private-key": $pk}' >"$CONF_DIR/clients/$1.json" &&
		cfg_edit '(.users[] | select(.alias == $a)).key = $k' --arg a "$1" --arg k "$K_CRED"
}

users_list() { $JQ -r '.users[]? | .alias // .key[:8]' "$CONF" 2>/dev/null; }

# ── Public address and links ─────────────────────────────────────────────

detect_ip() {
	local u ip
	for u in https://api.ipify.org https://ifconfig.me/ip https://ipv4.icanhazip.com https://api64.ipify.org https://ipv6.icanhazip.com; do
		ip=$(fetch "$u" - 2>/dev/null | tr -d '[:space:]')
		[[ $ip =~ ^[0-9.]+$ || $ip =~ ^[0-9a-fA-F:]+$ ]] && [[ $ip == *[.:]* ]] && {
			echo "$ip"
			return
		}
	done
	return 1
}

link_of() { # ALIAS
	local c=$CONF_DIR/clients/$1.json tmp l
	[[ -f $c ]] || return 2
	[[ -n $S_HOST ]] || S_HOST=$(detect_ip) || return 3
	tmp=$(mktemp) || return 1
	$JQ -n --slurpfile s "$CONF" --slurpfile c "$c" --arg addr "$(bracket "$S_HOST"):$(cfg_port)" \
		--arg host "$S_HTTPHT_HOST" --argjson le "${S_LOW_ENTROPY:-false}" '
		$s[0] as $s
		| (if $s.udp == "off" or $s.udp == "force" then {udp: $s.udp} else {} end)
		+ (if $s["padding-rate"] then {"padding-rate": $s["padding-rate"]} else {} end)
		+ (if $host != "" and $s.httpht.enable then {httpht: {enable: true, host: $host}} else {server: $addr} end)
		+ (if $le then {"low-entropy": true} else {} end)
		+ $c[0]' >"$tmp" && l=$("$BIN" link -c "$tmp" 2>/dev/null)
	rm -f "$tmp"
	[[ -n $l ]] || return 1
	printf '%s#%s\n' "$l" "$1"
}

print_link() { # ALIAS [qr]
	local l rc
	l=$(link_of "$1")
	rc=$?
	case $rc in
	0)
		printf '  %s%s%s\n  %s\n' "$B" "$1" "$R" "$l"
		[[ ${2:-} == qr ]] && have qrencode && qrencode -t ANSIUTF8 -m 1 "$l" | sed 's/^/  /'
		;;
	2) warn "$1: $(L '私钥不在本机（用户自带凭据或已删除），无法生成链接' 'its private key is not kept here, so it has no link')" ;;
	3) warn "$(L '无法检测公网地址：在 设置 → 链接地址 中填写' 'the public address is unknown: set it in Settings → Link address')" ;;
	*) warn "$1: $(L '生成链接失败' 'no link')" ;;
	esac
}

# ── Service ──────────────────────────────────────────────────────────────

user_unit_dir() { printf '%s' "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"; }

sctl() { if [[ $S_MODE == systemd-user ]]; then systemctl --user "$@"; else systemctl "$@"; fi; }

service_write() {
	local hard=''
	case $S_MODE in
	systemd | systemd-user)
		if [[ $S_MODE == systemd && $CONTAINER == 0 ]]; then
			hard="NoNewPrivileges=true
ProtectSystem=full
ProtectHome=true
PrivateTmp=true
ReadWritePaths=$CONF_DIR"
		fi
		local unit=/etc/systemd/system/$SVC.service target=multi-user.target
		if [[ $S_MODE == systemd-user ]]; then
			mkdir -p "$(user_unit_dir)"
			unit=$(user_unit_dir)/$SVC.service target=default.target
		fi
		cat >"$unit" <<EOF
[Unit]
Description=tsudoku server
Documentation=https://github.com/$REPO
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$BIN -c $CONF
WorkingDirectory=$CONF_DIR
Restart=on-failure
RestartSec=3
LimitNOFILE=1048576
$hard

[Install]
WantedBy=$target
EOF
		chmod 644 "$unit"
		sctl daemon-reload && sctl enable "$SVC" >/dev/null 2>&1
		if [[ $S_MODE == systemd-user ]] && have loginctl; then
			loginctl enable-linger "$(id -un)" >/dev/null 2>&1 ||
				warn "$(L '无法开启 linger：注销后服务会停止，可由 root 运行' 'linger could not be enabled: the service stops when you log out; as root, run') loginctl enable-linger $(id -un)"
		fi
		;;
	openrc)
		cat >"/etc/init.d/$SVC" <<EOF
#!/sbin/openrc-run
name="tsudoku"
description="tsudoku server"
command="$BIN"
command_args="-c $CONF"
directory="$CONF_DIR"
supervisor=supervise-daemon
respawn_delay=3
output_log="$LOG_FILE"
error_log="$LOG_FILE"
rc_ulimit="-n 1048576"

depend() {
	need net
	after firewall
}
EOF
		chmod 755 "/etc/init.d/$SVC"
		rc-update add "$SVC" default >/dev/null 2>&1
		;;
	loop)
		cat >"$CONF_DIR/run.sh" <<EOF
#!/bin/sh
# tsudoku, restarted when it exits; started by tsudoku-dash.
while :; do
	[ -f "$LOG_FILE" ] && [ "\$(wc -c <"$LOG_FILE")" -gt 10485760 ] && mv -f "$LOG_FILE" "$LOG_FILE.1"
	"$BIN" -c "$CONF" >>"$LOG_FILE" 2>&1
	sleep 3
done
EOF
		chmod 700 "$CONF_DIR/run.sh"
		if have crontab; then
			{
				crontab -l 2>/dev/null | grep -v 'tsudoku-dash-autostart'
				echo "@reboot $DASH_BIN start >/dev/null 2>&1 # tsudoku-dash-autostart"
			} | crontab - 2>/dev/null || warn "$(L '无法写入 crontab，重启后需手动' 'crontab could not be written: after a reboot, run') tsudoku-dash start"
		else
			warn "$(L '没有 crontab：开机后需手动运行' 'no crontab: after a reboot, run') tsudoku-dash start"
		fi
		;;
	*) die "TSUDOKU_SERVICE: systemd, systemd-user, openrc $(L '或' 'or') loop" ;;
	esac
}

service_remove() {
	case $S_MODE in
	systemd | systemd-user)
		sctl disable --now "$SVC" >/dev/null 2>&1
		if [[ $S_MODE == systemd ]]; then rm -f "/etc/systemd/system/$SVC.service"; else rm -f "$(user_unit_dir)/$SVC.service"; fi
		sctl daemon-reload
		;;
	openrc)
		rc-service "$SVC" stop >/dev/null 2>&1
		rc-update del "$SVC" default >/dev/null 2>&1
		rm -f "/etc/init.d/$SVC"
		;;
	loop)
		loop_stop
		have crontab && crontab -l 2>/dev/null | grep -v 'tsudoku-dash-autostart' | crontab - 2>/dev/null
		rm -f "$CONF_DIR/run.sh"
		;;
	esac
}

loop_pid() {
	local p
	p=$(cat "$CONF_DIR/run.pid" 2>/dev/null) || return 1
	[[ -n $p ]] && kill -0 "$p" 2>/dev/null && grep -q run.sh "/proc/$p/cmdline" 2>/dev/null && echo "$p"
}

loop_start() {
	loop_pid >/dev/null && return 0
	if have setsid; then
		nohup setsid sh "$CONF_DIR/run.sh" >/dev/null 2>&1 &
	else
		nohup sh "$CONF_DIR/run.sh" >/dev/null 2>&1 &
	fi
	echo $! >"$CONF_DIR/run.pid"
}

loop_stop() {
	local p c kids=''
	p=$(loop_pid) || return 0
	# The children first: once the loop is gone, they belong to init.
	for c in /proc/[0-9]*; do
		[[ $(awk '{print $4}' "$c/stat" 2>/dev/null) == "$p" ]] && kids+=" ${c#/proc/}"
	done
	kill -- "-$p" 2>/dev/null
	kill "$p" $kids 2>/dev/null
	for c in 1 2 3 4 5 6 7 8 9 10; do
		kill -0 "$p" $kids 2>/dev/null || break
		sleep 0.2
	done
	rm -f "$CONF_DIR/run.pid"
}

svc() { # start|stop|restart
	case $S_MODE in
	systemd | systemd-user) sctl "$1" "$SVC" ;;
	openrc) rc-service "$SVC" "$1" >/dev/null ;;
	loop)
		case $1 in
		start) loop_start ;;
		stop) loop_stop ;;
		restart) loop_stop && sleep 0.3 && loop_start ;;
		esac
		;;
	esac
}

svc_active() {
	case $S_MODE in
	systemd | systemd-user) sctl is-active --quiet "$SVC" 2>/dev/null ;;
	openrc) rc-service "$SVC" status >/dev/null 2>&1 ;;
	loop) loop_pid >/dev/null && [[ -n $(server_pid) ]] ;;
	*) return 1 ;;
	esac
}

# server_pid prints the PID of the running server.
server_pid() {
	local p c
	for p in /proc/[0-9]*; do
		c=$(tr '\0' ' ' <"$p/cmdline" 2>/dev/null) || continue
		[[ $c == "$BIN -c $CONF " ]] && {
			echo "${p#/proc/}"
			return
		}
	done
	return 1
}

svc_logs() { # LINES [follow]
	case $S_MODE in
	systemd) if [[ ${2:-} == f ]]; then journalctl -u "$SVC" -n "$1" -f -o cat; else journalctl -u "$SVC" -n "$1" --no-pager -o cat; fi ;;
	systemd-user) if [[ ${2:-} == f ]]; then journalctl --user -u "$SVC" -n "$1" -f -o cat; else journalctl --user -u "$SVC" -n "$1" --no-pager -o cat; fi ;;
	*) if [[ ${2:-} == f ]]; then tail -n "$1" -f "$LOG_FILE"; else tail -n "$1" "$LOG_FILE" 2>/dev/null; fi ;;
	esac
}

# restart restarts the server and reports whether it stays up.
restart() {
	svc_active && info "$(L '重启服务' 'restarting')" || info "$(L '启动服务' 'starting')"
	svc restart >/dev/null 2>&1 || svc start >/dev/null 2>&1
	local i
	for i in 1 2 3 4 5 6; do
		sleep 0.5
		svc_active || break
	done
	if svc_active; then
		ok "$(L '服务运行中' 'running')"
	else
		err "$(L '服务未能运行，最近日志：' 'the server is not running; its last lines:')"
		svc_logs 15 | sed 's/^/    /'
		return 1
	fi
}

# ── Firewall ─────────────────────────────────────────────────────────────

fw_open() { # PORT [tcp|udp|both]
	[[ $ROOT == 1 ]] || return 0
	local p=$1 protos=${2:-both} pr
	[[ $protos == both ]] && protos='tcp udp'
	for pr in $protos; do
		if have ufw && ufw status 2>/dev/null | grep -q '^Status: active'; then
			ufw allow "$p/$pr" >/dev/null 2>&1
		elif have firewall-cmd && firewall-cmd --state >/dev/null 2>&1; then
			firewall-cmd -q --permanent --add-port="$p/$pr" && firewall-cmd -q --reload
		elif have iptables && iptables -S INPUT 2>/dev/null | grep -Eq '^-P INPUT (DROP|REJECT)|-j (DROP|REJECT)'; then
			iptables -C INPUT -p "$pr" --dport "$p" -j ACCEPT 2>/dev/null || iptables -I INPUT -p "$pr" --dport "$p" -j ACCEPT 2>/dev/null
			have ip6tables && { ip6tables -C INPUT -p "$pr" --dport "$p" -j ACCEPT 2>/dev/null || ip6tables -I INPUT -p "$pr" --dport "$p" -j ACCEPT 2>/dev/null; }
		else
			continue
		fi
		[[ " $S_FW_PORTS " == *" $p/$pr "* ]] || S_FW_PORTS="${S_FW_PORTS:+$S_FW_PORTS }$p/$pr"
	done
	state_save
}

fw_close() { # PORT
	[[ $ROOT == 1 ]] || return 0
	local e keep=''
	for e in $S_FW_PORTS; do
		if [[ ${e%/*} != "$1" ]]; then
			keep="${keep:+$keep }$e"
			continue
		fi
		if have ufw && ufw status 2>/dev/null | grep -q '^Status: active'; then
			ufw delete allow "$e" >/dev/null 2>&1
		elif have firewall-cmd && firewall-cmd --state >/dev/null 2>&1; then
			firewall-cmd -q --permanent --remove-port="$e" && firewall-cmd -q --reload
		elif have iptables; then
			iptables -D INPUT -p "${e#*/}" --dport "${e%/*}" -j ACCEPT 2>/dev/null
			have ip6tables && ip6tables -D INPUT -p "${e#*/}" --dport "${e%/*}" -j ACCEPT 2>/dev/null
		fi
	done
	S_FW_PORTS=$keep
	state_save
}

# ── TUI ──────────────────────────────────────────────────────────────────

UI_W=76 UI_H=24 UI_ALT=0
ui_size() {
	local s c='' r=''
	if [[ $TTY == 1 ]] && s=$(stty size <&3 2>/dev/null); then read -r r c <<<"$s"; fi
	[[ $c =~ ^[1-9][0-9]*$ ]] || c=$(tput cols 2>/dev/null)
	[[ $r =~ ^[1-9][0-9]*$ ]] || r=$(tput lines 2>/dev/null)
	[[ $c =~ ^[1-9][0-9]*$ ]] || c=80
	[[ $r =~ ^[1-9][0-9]*$ ]] || r=24
	UI_W=$((c > 100 ? 96 : c - 4))
	((UI_W < 40)) && UI_W=40
	UI_H=$r
}
ui_cursor() { [[ $TTY == 1 ]] && { if [[ $1 == 1 ]]; then printf '\e[?25h'; else printf '\e[?25l'; fi; }; return 0; }
ui_clear() { [[ $TTY == 1 ]] && printf '\e[H\e[2J\e[3J'; return 0; }
ui_alt() { # 1|0: enter or leave the alternate screen
	[[ $TTY == 1 ]] || return 0
	if [[ $1 == 1 ]]; then
		((UI_ALT)) || printf '\e[?1049h'
		UI_ALT=1
	else
		((UI_ALT)) && printf '\e[?1049l'
		UI_ALT=0
	fi
	return 0
}
# ui_restore leaves the terminal as it was found: on exit, on Ctrl-C, on die.
ui_restore() {
	ui_alt 0
	ui_cursor 1
	[[ $TTY == 1 ]] && stty echo <&3 2>/dev/null
	return 0
}
ui_interrupt() {
	ui_restore
	printf '\n'
	exit 130
}
trap ui_restore EXIT
trap ui_interrupt INT TERM HUP
rule() { local s; printf -v s '%*s' "$1" ''; printf '%s' "${s// /$G_H}"; }

ui_logo() {
	# The logo's 4×4 sudoku: a template of five hints, in the colours of the flag.
	printf '
  %s1 2%s %s%stsudoku-dash%s  %s%s%s
' "$C_BLUE" "$R" "$B" "$C_PINK" "$R" "$D" "$(L '数独即流量' 'traffic is sudoku')" "$R"
	printf '  %s3 %s·%s %s%s
' "$C_PINK" "$D" "$R" "${STATUS_LINE:-}" "$R"
	printf '  %s%s%s

' "$D" "$(rule $((UI_W - 2)))" "$R"
}

ui_status() {
	local st port users ver
	if [[ ! -f $CONF ]]; then
		STATUS_LINE=$(L '未安装' 'not installed')
		return
	fi
	if svc_active; then st="$C_OK$G_ON $(L '运行中' 'running')$R$D"; else st="$C_ERR$G_OFF $(L '已停止' 'stopped')$R$D"; fi
	port=$(cfg_port)
	users=$($JQ '.users | length' "$CONF" 2>/dev/null)
	ver=${S_VERSION:-?}
	STATUS_LINE="$st $G_DOT $ver $G_DOT $(L '端口' 'port') $port $G_DOT $(L '用户' 'users') $users $G_DOT $S_MODE $G_DOT $(virt_name)"
}

ui_header() {
	ui_size
	ui_clear
	ui_logo
}

ui_title() { printf '  %s%s%s\n\n' "$B" "$1" "$R"; }

# ui_key [TIMEOUT] sets KEY to the key pressed: up, down, left, right, home,
# end, pgup, pgdn, enter, esc, backspace, other, or the character itself. It
# fails at the end of the input, or when TIMEOUT seconds pass.
ui_key() {
	local k c rest=''
	KEY=''
	if [[ -n ${1:-} ]]; then
		IFS= read -rsn1 -t "$1" -u 3 k || return 1
	else
		IFS= read -rsn1 -u 3 k || return 1
	fi
	case $k in
	$'\e')
		# An escape sequence arrives at once, but a slow link may split it:
		# read on while it is unfinished, so that an arrow is not taken for Esc.
		while IFS= read -rsn1 -t 0.2 -u 3 c; do
			rest+=$c
			[[ $rest =~ ^(\[|O)[0-9\;]*$ ]] || break
		done
		case $rest in
		'[A' | OA) KEY=up ;;
		'[B' | OB) KEY=down ;;
		'[C' | OC) KEY=right ;;
		'[D' | OD) KEY=left ;;
		'[H' | OH | '[1~' | '[7~') KEY=home ;;
		'[F' | OF | '[4~' | '[8~') KEY=end ;;
		'[5~') KEY=pgup ;;
		'[6~') KEY=pgdn ;;
		'') KEY=esc ;;
		*) KEY=other ;;
		esac
		;;
	'' | $'\r') KEY=enter ;;
	$'\x7f' | $'\b') KEY=backspace ;;
	*) KEY=$k ;;
	esac
	return 0
}

# ui_drain discards keys typed ahead, as while a restart ran.
ui_drain() {
	[[ $TTY == 1 ]] || return 0
	while read -t 0 -u 3 2>/dev/null; do IFS= read -rsn1 -t 0.01 -u 3 _ || break; done
	return 0
}

ui_pause() {
	[[ $TTY == 1 ]] || return 0
	printf '\n  %s%s%s' "$D" "$(L '按任意键继续' 'press any key')" "$R"
	ui_drain
	ui_key
	printf '\n'
}

# ui_menu TITLE ITEM... sets MENU_IDX to the index chosen, 0 first; it
# fails if the user goes back. MENU_SEL is where the cursor starts.
#
# A frame is drawn over the last one, never after a clear, so that moving
# does not flicker; a list taller than the terminal scrolls.
ui_menu() {
	local title=$1 i n top=0 rows w=0 head='' frame line hint more
	shift
	local -a items=("$@")
	n=${#items[@]}
	local sel=${MENU_SEL:-0}
	((sel >= 0 && sel < n)) || sel=0
	hint=$(L '↑↓/jk 移动 · 回车/数字 选择 · q/Esc 返回' '↑↓/jk move · Enter/number select · q/Esc back')
	ui_cursor 0
	ui_drain
	while :; do
		ui_size
		if ((UI_W != w)) || [[ -z $head ]]; then
			w=$UI_W
			head=$(ui_logo; ui_title "$title")$'\n\n'
			ui_clear
		fi
		# What fits: the head is 7 lines, the hint 2, the marks of more above
		# and below 2, and one is kept spare.
		rows=$((UI_H - 12))
		((rows < 3)) && rows=3
		((sel < top)) && top=$sel
		((sel >= top + rows)) && top=$((sel - rows + 1))
		((top > 0 && top > n - rows)) && top=$((n - rows < 0 ? 0 : n - rows))
		frame=$head
		((top > 0)) && frame+="    $D$G_UP $top$R"$'\n'
		for ((i = top; i < n && i < top + rows; i++)); do
			if ((i == sel)); then
				printf -v line '  %s%s%s %s%2d. %s %s' "$C_PINK" "$G_PTR" "$R" "$REV" $((i + 1)) "${items[i]}" "$R"
			else
				printf -v line '    %s%2d.%s %s' "$D" $((i + 1)) "$R" "${items[i]}"
			fi
			frame+=$line$'\n'
		done
		more=$((n - top - rows))
		((more > 0)) && frame+="    $D$G_DN $more$R"$'\n'
		frame+=$'\n'"  $D$hint$R"
		frame=${frame//$'\n'/$CLR$'\n'}
		printf '\e[H%s%s\e[J' "$frame" "$CLR"
		ui_key || {
			ui_cursor 1
			return 1
		}
		case $KEY in
		up | k | K) ((sel = (sel + n - 1) % n)) ;;
		down | j | J | $'\t') ((sel = (sel + 1) % n)) ;;
		home | g) sel=0 ;;
		end | G) sel=$((n - 1)) ;;
		pgup) ((sel = sel > rows ? sel - rows : 0)) ;;
		pgdn) ((sel = sel + rows < n ? sel + rows : n - 1)) ;;
		enter | right | l)
			MENU_IDX=$sel
			break
			;;
		esc | left | q | Q | h)
			ui_cursor 1
			return 1
			;;
		[1-9])
			# A number selects at once, but a second digit or an Enter typed
			# right after it belongs to it: 1 then 2 is 12, and 3 then Enter
			# is 3, not 3 and then the first item of the next menu.
			i=$KEY
			if ui_key "$( ((n >= 10)) && echo 0.6 || echo 0.3)"; then
				[[ $KEY == [0-9] ]] && ((i * 10 + KEY <= n)) && i=$((i * 10 + KEY))
			fi
			if ((i <= n)); then
				MENU_IDX=$((i - 1))
				break
			fi
			;;
		esac
	done
	ui_cursor 1
	MENU_SEL=$MENU_IDX
	printf '\n\n'
	return 0
}

# ui_ask PROMPT DEFAULT [CHECK] [HINT] sets ANSWER; CHECK is a predicate.
ui_ask() {
	local prompt=$1 def=$2 check=${3:-is_any} hint=${4:-} v
	if [[ $TTY == 0 ]]; then
		$check "$def" || die "$prompt: $(L '无效的值' 'invalid'): $def"
		ANSWER=$def
		return
	fi
	ui_cursor 1
	ui_drain
	while :; do
		# Readline edits standard input, whatever -u says: give it the
		# terminal, or under curl | bash it would read the script.
		IFS= read -r -e -p "  $prompt${def:+ [$def]}: " v <&3 || return 1
		v=${v#"${v%%[![:space:]]*}"}
		v=${v%"${v##*[![:space:]]}"}
		[[ -z $v ]] && v=$def
		if $check "$v"; then
			ANSWER=$v
			return 0
		fi
		warn "$(L '无效的值' 'invalid')${hint:+: $hint}"
	done
}

# ui_yes PROMPT [y|n] asks a yes-or-no question.
ui_yes() {
	local def=${2:-y} k
	if [[ $TTY == 0 ]]; then [[ $def == y ]]; return; fi
	printf '  %s %s[%s]%s ' "$1" "$D" "$([[ $def == y ]] && echo 'Y/n' || echo 'y/N')" "$R"
	ui_drain
	while :; do
		ui_key || KEY=esc
		case $KEY in
		y | Y | n | N)
			k=$KEY
			# y then Enter is one answer: the Enter must not reach the next question.
			ui_key 0.3 && [[ $KEY == enter ]]
			break
			;;
		enter)
			k=$def
			break
			;;
		esc | q | Q)
			k=n
			break
			;;
		esac
	done
	case $k in y | Y) echo "$(L '是' 'yes')"; return 0 ;; *) echo "$(L '否' 'no')"; return 1 ;; esac
}

ask_restart() {
	svc_active || {
		info "$(L '服务未运行：启动后生效' 'the server is not running: the change applies when it starts')"
		return 0
	}
	if ui_yes "$(L '重启服务使更改生效？' 'Restart the server for the change to take effect?')"; then restart; fi
}

# ── Dashboard ────────────────────────────────────────────────────────────

spark() { # VALUES...: a sparkline of the values, scaled to their maximum
	local max=1 v out=''
	for v in "$@"; do ((v > max)) && max=$v; done
	for v in "$@"; do out+=${SPARK[v * 7 / max]}; done
	printf '%s' "$out"
}

bar() { # USED TOTAL WIDTH
	local w=$3 f=0 s=''
	(($2 > 0)) && f=$(($1 * w / $2))
	((f > w)) && f=$w
	printf -v s '%*s' "$f" ''
	printf '%s' "${s// /$G_BAR}"
	printf -v s '%*s' $((w - f)) ''
	printf '%s' "${s// /$G_BAR0}"
}

dash() {
	[[ -f $CONF ]] || die "$(L '尚未安装' 'not installed')"
	[[ $TTY == 1 ]] || {
		status
		return
	}
	if [[ -z $(cfg .api.listen) ]]; then
		ui_yes "$(L '服务端 API 未开启，开启它（仅监听 127.0.0.1）并重启？' 'The server API is off. Turn it on (on 127.0.0.1 only) and restart?')" && ensure_api && restart
	fi
	local -a hd=() hu=()
	local clk pid stat a t0=0 tk0=0 cpu=0 uptime key frame json totals port users n hw
	clk=$(getconf CLK_TCK 2>/dev/null || echo 100)
	port=$(cfg_port)
	ui_alt 1
	ui_cursor 0
	ui_drain
	while :; do
		ui_size
		hw=$((UI_W - 34))
		((hw < 10)) && hw=10
		frame=''
		pid=$(server_pid)
		# process
		local pl='' sl='' up=0
		read -r uptime _ </proc/uptime
		uptime=${uptime%.*}
		if [[ -n $pid ]] && stat=$(<"/proc/$pid/stat"); then
			read -ra a <<<"${stat##*) }"
			local ticks=$((a[11] + a[12])) now
			now=$(awk '{printf "%d", $1 * 100}' /proc/uptime)
			if ((t0 > 0 && now > t0)); then cpu=$(((ticks - tk0) * 100 * 1000 / clk / (now - t0))); fi
			t0=$now tk0=$ticks
			up=$((uptime - a[19] / clk))
			local rss fds
			rss=$(awk '/^VmRSS:/ {print $2 * 1024}' "/proc/$pid/status" 2>/dev/null)
			fds=$(ls "/proc/$pid/fd" 2>/dev/null | wc -l)
			pl=$(printf 'PID %s  CPU %d.%d%%  %s %s  %s %s  FD %s  %s %s' "$pid" $((cpu / 10)) $((cpu % 10)) "$(L '内存' 'RSS')" "$(fmt_bytes "$rss")" "$(L '线程' 'threads')" "${a[17]}" "$fds" "$(L '运行' 'up')" "$(fmt_dur "$up")")
		fi
		local load mt ma conns=''
		load=$(cut -d' ' -f1-3 </proc/loadavg)
		mt=$(awk '/^MemTotal:/ {print $2 * 1024}' /proc/meminfo)
		ma=$(awk '/^MemAvailable:/ {print $2 * 1024}' /proc/meminfo)
		have ss && conns=$(ss -tn state established "( sport = :$port )" 2>/dev/null | tail -n +2 | wc -l)
		sl=$(printf '%s %s  %s %s / %s%s' "$(L '负载' 'load')" "$load" "$(L '内存' 'mem')" "$(fmt_bytes $((mt - ma)))" "$(fmt_bytes "$mt")" "${conns:+  TCP $(L '连接' 'conns') $conns}")

		# users
		json=$(api /users)
		local td=0 tu=0 tD=0 tU=0 rows='' nr=0 hidden=0 maxr
		# Rows past the bottom of the terminal would scroll the frame away.
		maxr=$((UI_H - 15))
		((maxr < 1)) && maxr=1
		if [[ -n $json ]]; then
			totals=$($JQ -r '[.users[] | [.downSpeed, .upSpeed, .down, .up] | map(. // 0)] | transpose | map(add // 0 | floor) | if length == 0 then [0, 0, 0, 0] else . end | @tsv' <<<"$json")
			read -r td tu tD tU <<<"$totals"
			while IFS=$'\t' read -r al bl se ds us qu used; do
				local mark tail
				if ((nr >= maxr)); then
					((hidden++))
					continue
				fi
				((nr++))
				if [[ $bl == true ]]; then
					mark="$C_ERR$G_X$R"
				elif ((qu > 0 && used >= qu)); then
					mark="$C_WARN$G_WARN$R"
				elif ((se > 0)); then
					mark="$C_OK$G_ON$R"
				else
					mark="$D$G_OFF$R"
				fi
				if ((qu > 0)); then
					tail="$(fmt_bytes "$used") / $(fmt_bytes "$qu") $(bar "$used" "$qu" 10)"
				else
					tail="$(fmt_bytes "$used") / ∞"
				fi
				printf -v rows '%s  %s %-14.14s %4s  %12s  %12s  %s%s\n' "$rows" "$mark" "$al" "$se" "$(fmt_rate "$ds")" "$(fmt_rate "$us")" "$tail" "$CLR"
			done < <($JQ -r '.users[] | [.alias, (.blocked // false), (.sessions // 0), (.downSpeed // 0 | floor), (.upSpeed // 0 | floor), (.quota // 0 | floor), (.used // 0 | floor)] | @tsv' <<<"$json")
			((hidden > 0)) && rows+="  $D$(L "… 另有 $hidden 个用户" "… $hidden more")$R$CLR"$'\n'
		else
			rows="  $C_WARN$(L 'API 无响应：服务未运行或未开启 API' 'no answer from the API: the server is down or has no api')$R$CLR"$'\n'
		fi
		hd+=("$td") hu+=("$tu")
		((${#hd[@]} > hw)) && hd=("${hd[@]:1}") hu=("${hu[@]:1}")

		local st
		if [[ -n $pid ]]; then st="$C_OK$G_ON $(L '运行中' 'running')$R"; else st="$C_ERR$G_OFF $(L '已停止' 'stopped')$R"; fi
		frame+=$(printf '\n  %s%stsudoku%s  %s  %s%s %s %s %s %s%s' "$B" "$C_BLUE" "$R" "$st" "$D" "${S_VERSION:-?}" "$G_DOT" "$(L '端口' 'port') $port" "$G_DOT" "$(date '+%H:%M:%S')" "$R")$CLR$'\n'
		frame+="  $D$(rule $((UI_W - 2)))$R$CLR"$'\n'
		[[ -n $pl ]] && frame+="  $pl$CLR"$'\n'
		frame+="  $sl$CLR"$'\n'
		frame+="  $D$(L '回落' 'fallback') $(cfg .fallback) $G_DOT $(L '出站' 'outbound') $(cfg .outbound | sed 's#//[^@]*@#//***@#' | grep . || echo direct) $G_DOT udp $(cfg .udp)$R$CLR"$'\n\n'
		frame+=$(printf '  %s%s%s %12s  %s%s%s  %s %s' "$C_BLUE" "$G_DN" "$R" "$(fmt_rate "$td")" "$C_BLUE" "$(spark "${hd[@]}")" "$R" "$D$(L '累计' 'total')" "$(fmt_bytes "$tD")$R")$CLR$'\n'
		frame+=$(printf '  %s%s%s %12s  %s%s%s  %s %s' "$C_PINK" "$G_UP" "$R" "$(fmt_rate "$tu")" "$C_PINK" "$(spark "${hu[@]}")" "$R" "$D$(L '累计' 'total')" "$(fmt_bytes "$tU")$R")$CLR$'\n\n'
		frame+=$(printf '  %s  %-14s %4s  %12s  %12s  %s' "$B " "$(L '用户' 'user')" "$(L '会话' 'sess')" "$G_DN$(L '速率' 'rate')" "$G_UP$(L '速率' 'rate')" "$(L '本月 / 额度' 'month / quota')$R")$CLR$'\n'
		frame+=$rows
		frame+=$'\n'"  $D$(L 'q 退出 · r 重启 · l 日志 · u 用户 · 每秒刷新' 'q quit · r restart · l logs · u users · refreshes every second')$R$CLR"
		printf '\e[H%s\e[J' "$frame"
		ui_key 1 || KEY=''
		case $KEY in
		q | Q | esc) break ;;
		r | R)
			ui_alt 0
			ui_cursor 1
			restart
			sleep 1
			ui_alt 1
			ui_cursor 0
			;;
		l | L)
			ui_alt 0
			ui_cursor 1
			ui_clear
			svc_logs 60
			ui_pause
			ui_alt 1
			ui_cursor 0
			;;
		u | U)
			ui_alt 0
			ui_cursor 1
			menu_users
			ui_alt 1
			ui_cursor 0
			;;
		esac
	done
	ui_alt 0
	ui_cursor 1
}

status() {
	[[ -f $CONF ]] || {
		echo "$(L '未安装' 'not installed')"
		return 1
	}
	ui_status
	printf '%s\n' "$(sed 's/\x1b\[[0-9;]*m//g' <<<"$STATUS_LINE")"
	printf '%s: %s\n%s: %s\n%s: %s\n' "$(L '配置' 'config')" "$CONF" "$(L '回落' 'fallback')" "$(cfg .fallback)" "$(L '出站' 'outbound')" "$(cfg .outbound | grep . || echo direct)"
	local json
	json=$(api /users) && $JQ -r '.users[] | "\(.alias)\t\(if .blocked then "blocked" elif .sessions > 0 then "online" else "idle" end)\tsessions \(.sessions)\tused \(.used)\(if .quota > 0 then " / \(.quota)" else "" end)"' <<<"$json"
}

# ── Panel ────────────────────────────────────────────────────────────────

menu_main() {
	local -a items
	MENU_SEL=0
	while :; do
		ui_status
		items=(
			"$(L '实时面板' 'Live dashboard')"
			"$(L '用户管理' 'Users')"
			"$(L '分享链接' 'Links')"
			"$(L '设置（端口 / 回落 / 出站 / UDP …）' 'Settings (port, fallback, outbound, UDP…)')"
			"$(L '服务（启动 / 停止 / 日志）' 'Service (start, stop, logs)')"
			"$(L '版本（升级 / 回滚）' 'Version (upgrade, roll back)')"
			"$(L '卸载' 'Uninstall')"
			"$(L '退出' 'Quit')"
		)
		ui_menu "$(L '主菜单' 'Main menu')" "${items[@]}" || return 0
		local m=$MENU_IDX
		case $m in
		0) dash ;;
		1) menu_users ;;
		2)
			ui_header
			ui_title "$(L '分享链接' 'Links')"
			local a
			for a in $(users_list); do
				print_link "$a" qr
				echo
			done
			have qrencode || printf '  %s%s%s\n' "$D" "$(L '安装 qrencode 可显示二维码' 'install qrencode for QR codes')" "$R"
			ui_pause
			;;
		3) menu_settings ;;
		4) menu_service ;;
		5) menu_version ;;
		6)
			uninstall && exit 0
			;;
		7) return 0 ;;
		esac
		MENU_SEL=$m
	done
}

user_row() { # one line describing a user, from TSV fields
	local al=$1 bl=$2 dn=$3 upl=$4 data=$5 used=${6:-}
	local s lim
	if [[ $bl == true ]]; then s="$C_ERR$G_X $(L '封禁' 'blocked')$R"; else s="$C_OK$G_ON $(L '正常' 'active')$R"; fi
	if [[ $dn == 0 && $upl == 0 ]]; then lim=$(L '不限速' 'no limit'); else [[ $dn == 0 ]] && dn=∞; [[ $upl == 0 ]] && upl=∞; lim="$G_DN${dn}M $G_UP${upl}M"; fi
	printf '%-16s %s  %s  %s' "$al" "$s" "$lim" "$([[ $data != 0 ]] && echo "${used:+$used / }${data} GB$(L '/月' '/month')" || echo "${used:+$used / }∞")"
}

menu_users() {
	local -a names rows
	local json m
	MENU_SEL=0
	while :; do
		names=() rows=()
		# One jq for the whole list, the month's usage from the API joined in.
		json=$(api /users)
		$JQ -e '.users | type == "array"' <<<"$json" >/dev/null 2>&1 || json='{"users": []}'
		while IFS=$'\t' read -r al bl dn upl data used; do
			[[ -n $al ]] || continue
			[[ -n $used ]] && used=$(fmt_bytes "$used")
			names+=("$al")
			rows+=("$(user_row "$al" "$bl" "$dn" "$upl" "$data" "$used")")
		done < <($JQ -r --argjson api "$json" '
			($api.users | map({key: (.alias // ""), value: (.used // 0 | floor)}) | from_entries) as $used
			| .users[]? | (.alias // .key[:8]) as $a
			| [$a, (.blocked // false), (.bandwidth[0] // 0), (.bandwidth[1] // 0), (.data // 0), ($used[$a] // "")] | @tsv' "$CONF")
		ui_menu "$(L "用户（${#names[@]}）" "Users (${#names[@]})")" "$(L '＋ 添加用户' '+ Add a user')" "$(L '＋ 添加用户（使用其自带凭据）' '+ Add a user with their own credential')" "${rows[@]}" || return 0
		m=$MENU_IDX
		case $m in
		0)
			ui_ask "$(L '用户名' 'Alias')" "user$((${#names[@]} + 1))" is_alias "$(L '字母、数字、. _ -' 'letters, digits, . _ -')" || continue
			if user_add "$ANSWER"; then
				ok "$(L "已添加 $ANSWER" "added $ANSWER")"
				print_link "$ANSWER" qr
				ask_restart
			fi
			ui_pause
			;;
		1)
			ui_ask "$(L '用户名' 'Alias')" "user$((${#names[@]} + 1))" is_alias || continue
			local al=$ANSWER
			ui_ask "$(L '凭据（用户运行 tsudoku keygen 得到的 credential）' 'Credential (from tsudoku keygen, run by the user)')" "" is_cred || continue
			user_add "$al" "$ANSWER" && ok "$(L "已添加 $al；把服务端公钥发给用户" "added $al; send the user the server public key"): $(cat "$CONF_DIR/server.pub" 2>/dev/null)" && ask_restart
			ui_pause
			;;
		*) menu_user "${names[m - 2]}" ;;
		esac
		MENU_SEL=$m
	done
}

is_cred() { [[ $1 =~ ^[A-Za-z0-9_-]{40,}$ ]]; }

menu_user() {
	local a=$1 m blocked bw data
	local MENU_SEL=0
	while :; do
		blocked=$($JQ -r --arg a "$a" '.users[] | select(.alias == $a) | .blocked // false' "$CONF")
		[[ -n $blocked ]] || return 0
		ui_menu "$(L "用户 $a" "User $a")" \
			"$(L '显示链接与二维码' 'Show link and QR code')" \
			"$(L '限速与每月流量' 'Bandwidth and monthly data')" \
			"$([[ $blocked == true ]] && L '解封' 'Unblock' || L '封禁' 'Block')" \
			"$(L '重置密钥（旧链接失效）' 'New key (the old link stops working)')" \
			"$(L '删除' 'Delete')" || return 0
		m=$MENU_IDX
		case $m in
		0)
			ui_header
			print_link "$a" qr
			ui_pause
			;;
		1)
			bw=$($JQ -r --arg a "$a" '.users[] | select(.alias == $a) | "\(.bandwidth[0] // 0) \(.bandwidth[1] // 0) \(.data // 0)"' "$CONF")
			read -r d u q <<<"$bw"
			info "$(L '0 表示不限' '0 is unlimited')"
			ui_ask "$(L '下行 Mbit/s' 'Down, Mbit/s')" "$d" is_nonneg || continue
			d=$ANSWER
			ui_ask "$(L '上行 Mbit/s' 'Up, Mbit/s')" "$u" is_nonneg || continue
			u=$ANSWER
			ui_ask "$(L '每月流量 GB（双向）' 'Data a month, GB (both ways)')" "$q" is_nonneg || continue
			user_limit "$a" "$d" "$u" "$ANSWER" && ok "$(L '已保存' 'saved')" && ask_restart
			ui_pause
			;;
		2)
			if [[ $blocked == true ]]; then user_block "$a" false; else user_block "$a" true; fi && ok "$(L '已保存' 'saved')" && ask_restart
			ui_pause
			;;
		3)
			ui_yes "$(L "为 $a 生成新密钥？旧链接将失效" "New key for $a? The old link will stop working")" n || continue
			user_rekey "$a" && ok "$(L '已更换' 'replaced')" && print_link "$a" qr && ask_restart
			ui_pause
			;;
		4)
			ui_yes "$(L "删除用户 $a？" "Delete user $a?")" n || continue
			user_del "$a" && ok "$(L '已删除' 'deleted')" && ask_restart
			ui_pause
			return 0
			;;
		esac
		MENU_SEL=$m
	done
}

# set_* change one setting; they are shared by the panel and the command line.

set_port() {
	local old
	old=$(cfg_port)
	port_ok "$1" "$old" || {
		err "$(L "端口 $1 不可用（被占用，或非 root 不能用 $(unprivileged_start) 以下的端口）" "port $1 is not available (in use, or below $(unprivileged_start) without root)")"
		return 1
	}
	cfg_edit '.listen = ":" + $p' --arg p "$1" || return 1
	if [[ $1 != "$old" ]]; then
		fw_close "$old"
		fw_open "$1" "$([[ $(cfg .udp) == off ]] && echo tcp || echo both)"
	fi
	ok "$(L "端口改为 $1：客户端需换用新链接" "port is now $1: clients need their new links")"
}

set_fallback() {
	is_fallback "$1" || {
		err "$(L 'fallback 应为 host:port 或 http(s):// URL' 'a fallback is host:port or an http(s):// URL')"
		return 1
	}
	cfg_edit '.fallback = $f' --arg f "$1"
}

set_outbound() {
	if [[ $1 == direct || -z $1 ]]; then
		cfg_edit 'del(.outbound)'
		return
	fi
	is_socks "$1" || {
		err "$(L '出站应为 direct 或 socks5://[user:pass@]host:port' 'an outbound is direct or socks5://[user:pass@]host:port')"
		return 1
	}
	cfg_edit '.outbound = $o' --arg o "$1"
}

set_udp() {
	case $1 in
	on | off) cfg_edit '.udp = $u' --arg u "$1" ;;
	force)
		cfg_edit '.udp = "force" | del(.httpht) | del(.reverse)' &&
			warn "$(L 'force：只有原生 UDP，httpht 与反代端口已关闭，fallback 不再使用' 'force: native UDP only; httpht and the reverse port are off, and the fallback is unused')"
		;;
	*)
		err "udp: on, off, force"
		return 1
		;;
	esac
	local p
	p=$(cfg_port)
	if [[ $1 == off ]]; then fw_close "$p" && fw_open "$p" tcp; else fw_open "$p" both; fi
}

set_httpht() { # true|false [CDN-URL]
	[[ $1 == true && $(cfg .udp) == force ]] && {
		err "$(L 'udp 为 force 时不能开启 httpht' 'httpht cannot be on while udp is force')"
		return 1
	}
	if [[ $1 == true ]]; then cfg_edit '.httpht = {enable: true}'; else cfg_edit 'del(.httpht)'; fi || return 1
	if [[ $# -ge 2 ]]; then
		S_HTTPHT_HOST=$2
		state_save
	fi
}

set_padding() {
	is_number01 "$1" || {
		err "$(L '填充率取值 0 到 1' 'padding is a number from 0 to 1')"
		return 1
	}
	if [[ $1 =~ ^0*\.?0*$ ]]; then cfg_edit 'del(."padding-rate")'; else cfg_edit '."padding-rate" = ($p | tonumber)' --arg p "$1"; fi
}

set_reverse() {
	local old
	old=$(cfg .reverse | sed 's/.*://')
	if [[ -z $1 || $1 == off || $1 == 0 ]]; then
		cfg_edit 'del(.reverse)' && [[ -n $old ]] && fw_close "$old"
		return 0
	fi
	[[ $(cfg .udp) == force ]] && {
		err "$(L 'udp 为 force 时不能开反代端口' 'no reverse port while udp is force')"
		return 1
	}
	port_ok "$1" "$old" && [[ $1 != "$(cfg_port)" ]] || {
		err "$(L "端口 $1 不可用" "port $1 is not available")"
		return 1
	}
	cfg_edit '.reverse = ":" + $p' --arg p "$1" || return 1
	[[ -n $old && $old != "$1" ]] && fw_close "$old"
	fw_open "$1" tcp
}

set_log() {
	case $1 in error | warn | info | debug) cfg_edit '.log = $l' --arg l "$1" ;; *)
		err "log: error, warn, info, debug"
		return 1
		;;
	esac
}

set_host() {
	is_host "${1#[}" || is_host "$1" || {
		err "$(L '应为域名或 IP' 'a domain name or an IP address')"
		return 1
	}
	S_HOST=$1
	state_save
}

# test_socks URL checks that the SOCKS5 server reaches the internet.
test_socks() {
	have curl || return 0
	local u=${1/#socks5:/socks5h:}
	info "$(L '测试出站…' 'testing the outbound…')"
	if curl -fsS -o /dev/null -m 8 -x "$u" https://www.gstatic.com/generate_204 2>/dev/null; then
		ok "$(L '出站可用' 'the outbound works')"
	else
		warn "$(L '经该 SOCKS5 无法访问 www.gstatic.com：请检查地址、认证与其 UDP 支持' 'www.gstatic.com is unreachable through it: check the address, the credentials, and its UDP support')"
	fi
}

fallback_menu() { # sets ANSWER to a fallback chosen from presets
	local cur
	cur=$(cfg .fallback 2>/dev/null)
	MENU_SEL=0 ui_menu "$(L '回落（非用户看到的服务）' 'Fallback (what non-users see)')" \
		"$(L '一个网站（握手失败的连接被转发给它，包括 TLS）' 'A website (failed handshakes are relayed to it, TLS and all)')" \
		"$(L '本机 Web 服务 127.0.0.1:80' 'A local web server, 127.0.0.1:80')" \
		"$(L '黑洞（指向无服务的端口，连接被断开）' 'Blackhole (a port nothing serves; connections close)')" \
		"$(L '另一台 tsudoku 服务端（链式代理）' 'Another tsudoku server (proxy chaining)')" \
		"$(L '自定义 host:port 或 URL' 'Custom host:port or URL')" || return 1
	case $MENU_IDX in
	0) ui_ask "$(L '网站 host:port' 'Website host:port')" "${cur:-www.microsoft.com:443}" is_fallback "host:port" ;;
	1) ANSWER=127.0.0.1:80 ;;
	2) ANSWER=127.0.0.1:9 ;;
	3)
		info "$(L '该服务端的客户端连到这里，用 B 的公钥；UDP 需在客户端设 "udp": "off"' 'its clients connect here with its key; they need "udp": "off" for UDP')"
		ui_ask "$(L '下一跳 host:port' 'Next hop host:port')" "" is_hostport "host:port"
		;;
	4) ui_ask "$(L 'host:port 或 URL' 'host:port or URL')" "${cur}" is_fallback "host:port / https://…" ;;
	esac
}

menu_settings() {
	local m v
	MENU_SEL=0
	while :; do
		local out
		out=$(cfg .outbound | sed 's#//[^@]*@#//***@#')
		ui_menu "$(L '设置' 'Settings')" \
			"$(L '端口' 'Port')                $D$(cfg_port)$R" \
			"$(L '回落 fallback' 'Fallback')       $D$(cfg .fallback)$R" \
			"$(L '出站 outbound' 'Outbound')       $D${out:-direct}$R" \
			"UDP                 $D$(cfg .udp)$R" \
			"httpht / CDN        $D$([[ $(cfg .httpht.enable) == true ]] && echo "on ${S_HTTPHT_HOST}" || echo off)$R" \
			"$(L '填充率' 'Padding rate')        $D$(cfg '."padding-rate"' | grep . || echo 0)$R" \
			"$(L '反代端口' 'Reverse port')        $D$(cfg .reverse | grep . || echo off)$R" \
			"$(L '链接地址' 'Link address')        $D${S_HOST:-$(L '自动' 'auto')}$R" \
			"$(L '链接启用 low-entropy' 'low-entropy in links') $D${S_LOW_ENTROPY}$R" \
			"$(L '日志级别' 'Log level')           $D$(cfg .log | grep . || echo info)$R" \
			"$(L '编辑 server.json' 'Edit server.json')" \
			"$(L '语言 / Language' 'Language / 语言')     $D$([[ $ZH == 1 ]] && echo 中文 || echo English)$R" || return 0
		m=$MENU_IDX
		case $m in
		0)
			ui_ask "$(L '新端口' 'New port')" "$(cfg_port)" is_port && set_port "$ANSWER" && ask_restart
			ui_pause
			;;
		1)
			[[ $(cfg .udp) == force ]] && warn "$(L 'udp 为 force：fallback 不会被使用' 'udp is force: the fallback is unused')"
			fallback_menu && set_fallback "$ANSWER" && ok "$(L '已保存' 'saved')" && ask_restart
			ui_pause
			;;
		2)
			MENU_SEL=0 ui_menu "$(L '出站（服务端如何连接目标）' 'Outbound (how the server reaches targets)')" \
				"$(L '直连 direct' 'Direct')" \
				"$(L 'SOCKS5 服务端（如 sing-box 的 socks 入站，TCP 与 UDP 都经它）' 'A SOCKS5 server (say sing-box'"'"'s socks inbound; TCP and UDP both)')" || continue
			if [[ $MENU_IDX == 0 ]]; then
				set_outbound direct && ok "$(L '已改为直连' 'now direct')" && ask_restart
			else
				ui_ask "$(L 'SOCKS5 host:port' 'SOCKS5 host:port')" "127.0.0.1:1080" is_hostport "host:port" || continue
				local hp=$ANSWER user pass url
				ui_ask "$(L '用户名（无则留空）' 'User (empty for none)')" "" || continue
				user=$ANSWER
				url="socks5://$hp"
				if [[ -n $user ]]; then
					ui_ask "$(L '密码' 'Password')" "" || continue
					pass=$ANSWER
					url="socks5://$($JQ -rn --arg s "$user" '$s|@uri'):$($JQ -rn --arg s "$pass" '$s|@uri')@$hp"
				fi
				set_outbound "$url" && ok "$(L '已保存' 'saved')" && test_socks "$url" && ask_restart
			fi
			ui_pause
			;;
		3)
			MENU_SEL=0 ui_menu "UDP" \
				"on    $D$(L '同端口提供原生 UDP（推荐）' 'native UDP on the same port (recommended)')$R" \
				"off   $D$(L '只有 TCP，UDP 经 TCP 会话' 'TCP only; UDP inside TCP sessions')$R" \
				"force $D$(L '只有原生 UDP，无 fallback、httpht、反代' 'native UDP only: no fallback, httpht or reverse port')$R" || continue
			v=(on off force)
			set_udp "${v[MENU_IDX]}" && ok "$(L '已保存' 'saved')" && ask_restart
			ui_pause
			;;
		4)
			if ui_yes "$(L '开启 httpht（经 HTTP 请求承载会话，可过 CDN）？' 'Turn httpht on (sessions over HTTP requests, through CDNs)?')" "$([[ $(cfg .httpht.enable) == true ]] && echo y || echo n)"; then
				info "$(L '链接中的 httpht.host：CDN 的 URL，如 https://cdn.example.com/prefix；留空则直连服务端' 'httpht.host in links: the CDN URL, as https://cdn.example.com/prefix; empty to reach the server directly')"
				ui_ask "httpht.host" "$S_HTTPHT_HOST" is_url_or_empty "https://…" && set_httpht true "$ANSWER" && ok "$(L '已保存' 'saved')" && ask_restart
			else
				set_httpht false && ok "$(L '已关闭' 'off')" && ask_restart
			fi
			ui_pause
			;;
		5)
			ui_ask "$(L '填充率 0–1（建议 ≤ 0.2）' 'Padding rate 0–1 (at most 0.2 advised)')" "$(cfg '."padding-rate"' | grep . || echo 0)" is_number01 && set_padding "$ANSWER" && ok "$(L '已保存：客户端需换用新链接' 'saved: clients need their new links')" && ask_restart
			ui_pause
			;;
		6)
			info "$(L '客户端可把家里的服务暴露在这个端口上；留空或 off 关闭' 'clients can expose home services on this port; empty or off to close it')"
			ui_ask "$(L '反代端口' 'Reverse port')" "$(cfg .reverse | sed 's/.*://')" is_port_or_off && set_reverse "$ANSWER" && ok "$(L '已保存；在用户的 expose 中列出允许的名字（编辑 server.json）' 'saved; list the names each user may expose in its expose (edit server.json)')" && ask_restart
			ui_pause
			;;
		7)
			local d=$S_HOST
			[[ -n $d ]] || d=$(detect_ip)
			ui_ask "$(L '链接中的服务端地址（域名或 IP）' 'Server address in links (domain or IP)')" "$d" is_host_any && set_host "$ANSWER" && ok "$(L '已保存' 'saved')"
			ui_pause
			;;
		8)
			if ui_yes "$(L '链接中启用 low-entropy（整个会话低熵布局，服务端无需配置）？' 'low-entropy in links (the whole session in the low-entropy layout; nothing to change on the server)?')" "$([[ $S_LOW_ENTROPY == true ]] && echo y || echo n)"; then S_LOW_ENTROPY=true; else S_LOW_ENTROPY=false; fi
			state_save
			ok "$(L '已保存：重新发放链接' 'saved: give out the links again')"
			ui_pause
			;;
		9)
			MENU_SEL=0 ui_menu "$(L '日志级别' 'Log level')" error warn info debug || continue
			v=(error warn info debug)
			set_log "${v[MENU_IDX]}" && ask_restart
			;;
		10)
			cp "$CONF" "$CONF.edit"
			${EDITOR:-$(have nano && echo nano || echo vi)} "$CONF.edit" <&3
			if $JQ -e . "$CONF.edit" >/dev/null 2>&1; then
				mv "$CONF.edit" "$CONF" && chmod 600 "$CONF" && ok "$(L '已保存' 'saved')" && ask_restart
			else
				rm -f "$CONF.edit"
				err "$(L '不是有效的 JSON，未保存' 'not valid JSON: not saved')"
			fi
			ui_pause
			;;
		11)
			if [[ $ZH == 1 ]]; then ZH=0 S_LANG=en; else ZH=1 S_LANG=zh; fi
			state_save
			;;
		esac
		MENU_SEL=$m
	done
}

is_url_or_empty() { [[ -z $1 ]] || is_url "$1"; }
is_port_or_off() { [[ -z $1 || $1 == off ]] || is_port "$1"; }
is_host_any() { is_host "$1"; }

menu_service() {
	local MENU_SEL=0
	while :; do
		ui_status
		ui_menu "$(L '服务' 'Service')" "$(L '重启' 'Restart')" "$(L '启动' 'Start')" "$(L '停止' 'Stop')" "$(L '最近日志' 'Recent logs')" "$(L '跟随日志（Ctrl-C 返回）' 'Follow logs (Ctrl-C to return)')" || return 0
		case $MENU_IDX in
		0) restart ;;
		1) svc start >/dev/null 2>&1 && sleep 1 && svc_active && ok "$(L '已启动' 'started')" || err "$(L '启动失败' 'failed')" ;;
		2) svc stop >/dev/null 2>&1 && ok "$(L '已停止' 'stopped')" ;;
		3)
			ui_clear
			svc_logs 80
			;;
		4)
			ui_clear
			trap ':' INT
			(trap - INT; svc_logs 30 f)
			trap ui_interrupt INT
			;;
		esac
		ui_pause
		MENU_SEL=$MENU_IDX
	done
}

upgrade() { # [TAG]
	local tag=${1:-} old=$S_VERSION
	[[ -n $tag ]] || tag=$(latest_tag) || {
		err "$(L '无法获取最新版本（GitHub API 不可达？可指定版本号）' 'the latest release is unknown (GitHub API unreachable? give a tag)')"
		return 1
	}
	if [[ $tag == "$old" && -z ${TSUDOKU_BINARY:-} ]]; then
		ok "$(L "已是 $tag" "already $tag")"
		return 0
	fi
	install_binary "$tag" || return 1
	if ! restart; then
		warn "$(L "新版本启动失败，回滚到 ${old:-上一版本}" "the new version fails to start: rolling back to ${old:-the last one}")"
		mv -f "$BIN.bak" "$BIN" && S_VERSION=$old && state_save && restart
		return 1
	fi
	ok "$(L "已升级到 $tag" "upgraded to $tag")"
	self_update
}

menu_version() {
	local list
	ui_header
	info "$(L '查询版本…' 'looking up releases…')"
	list=$(releases 10)
	local -a tags=() items=()
	while read -r t pre d; do
		[[ -n $t ]] || continue
		tags+=("$t")
		items+=("$t  $D$d$([[ $pre == true ]] && L ' 预发布' ' pre-release')$([[ $t == "$S_VERSION" ]] && L ' · 当前' ' · installed')$R")
	done <<<"$list"
	[[ -f $BIN.bak ]] && items+=("$(L "回滚到上一个版本 ${S_PREV:-}" "Roll back to the previous version ${S_PREV:-}")")
	((${#items[@]})) || {
		err "$(L '无法访问 GitHub API' 'GitHub API unreachable')"
		ui_pause
		return
	}
	MENU_SEL=0 ui_menu "$(L "版本（当前 ${S_VERSION:-?}）" "Version (installed ${S_VERSION:-?})")" "${items[@]}" || return 0
	if ((MENU_IDX < ${#tags[@]})); then
		upgrade "${tags[MENU_IDX]}"
	else
		local cur=$S_VERSION
		cp -f "$BIN" "$BIN.new" && mv -f "$BIN.bak" "$BIN" && mv -f "$BIN.new" "$BIN.bak" &&
			S_VERSION=${S_PREV:-$(L '上一版本' 'previous')} S_PREV=$cur && state_save && restart
	fi
	ui_pause
}

# ── Install, upgrade, uninstall ──────────────────────────────────────────

# self_install copies this script to tsudoku-dash.
self_install() {
	mkdir -p "$BIN_DIR"
	local src=${BASH_SOURCE[0]:-$0}
	if [[ -f $src ]] && grep -q 'tsudoku-dash: install a tsudoku server' "$src" 2>/dev/null; then
		[[ $(readlink -f "$src") == "$(readlink -f "$DASH_BIN" 2>/dev/null)" ]] || cp -f "$src" "$DASH_BIN.tmp"
	else
		fetch "$(gh_url "$SELF_URL")" "$DASH_BIN.tmp" || return 1
	fi
	[[ -f $DASH_BIN.tmp ]] && mv -f "$DASH_BIN.tmp" "$DASH_BIN"
	chmod 755 "$DASH_BIN"
}

self_update() {
	local tmp=$DASH_BIN.tmp
	fetch "$(gh_url "$SELF_URL")" "$tmp" 2>/dev/null && grep -q 'tsudoku-dash: install a tsudoku server' "$tmp" && bash -n "$tmp" && chmod 755 "$tmp" && mv -f "$tmp" "$DASH_BIN" || rm -f "$tmp"
}

install_help() {
	cat <<EOF
$(L '环境变量（均可选；设置后向导不再询问）：' 'Environment (all optional; what is set is not asked):')
  TSUDOKU_PORT        $(L '端口，root 默认 443（被占用则随机），否则随机' 'port; 443 for root if free, else random')
  TSUDOKU_FALLBACK    $(L '回落 host:port 或 URL' 'fallback host:port or URL')
  TSUDOKU_USERS       $(L '用户名，逗号分隔，默认 default' 'aliases, comma-separated; default: default')
  TSUDOKU_HOST        $(L '链接中的服务端地址，默认检测公网 IP' 'server address in links; default: the public IP')
  TSUDOKU_OUTBOUND    direct | socks5://[user:pass@]host:port
  TSUDOKU_UDP         on | off | force
  TSUDOKU_HTTPHT      true | false
  TSUDOKU_PADDING     0–1
  TSUDOKU_VERSION     $(L '安装的版本，默认最新' 'release tag; default: the latest')
  TSUDOKU_BINARY      $(L '使用本地的 tsudoku 可执行文件' 'use a local tsudoku binary')
  TSUDOKU_SERVICE     systemd | systemd-user | openrc | loop
  TSUDOKU_GH_PROXY    $(L 'GitHub 下载加速前缀，如 https://ghfast.top/' 'prefix for GitHub downloads, as https://ghfast.top/')
  TSUDOKU_DIR, TSUDOKU_BIN_DIR, TSUDOKU_LANG=zh|en, TSUDOKU_YES=1
EOF
}

install() {
	[[ $(uname -s) == Linux ]] || die "$(L '只支持 Linux' 'Linux only')"
	((BASH_VERSINFO[0] >= 4)) || die "$(L '需要 bash 4 以上' 'bash 4 or newer is required')"
	detect_arch
	detect_virt
	ensure_deps
	[[ -n $S_MODE ]] || detect_mode
	STATUS_LINE="$(L '安装' 'install') $G_DOT $ARCH $G_DOT $(virt_name) $G_DOT $([[ $ROOT == 1 ]] && echo root || id -un) $G_DOT $S_MODE"
	ui_header
	ui_title "$(L '安装 tsudoku 服务端' 'Install a tsudoku server')"
	[[ $ROOT == 0 ]] && info "$(L "非 root：安装到 $BIN_DIR 与 $CONF_DIR" "not root: installing to $BIN_DIR and $CONF_DIR")"
	[[ $CONTAINER == 1 ]] && info "$(L "容器（$(virt_name)）：服务不加沙箱选项；NAT 机器请用映射到本机的端口" "container ($(virt_name)): no sandboxing in the unit; behind NAT, use a port forwarded here")"

	local keep=0
	if [[ -f $CONF ]]; then
		if ui_yes "$(L "已有配置 $CONF，保留它（只重装程序与服务）？" "$CONF exists. Keep it (reinstall only the binary and service)?")"; then keep=1; fi
	fi

	local tag=${TSUDOKU_VERSION:-}
	if [[ -z $tag && -z ${TSUDOKU_BINARY:-} ]]; then
		tag=$(latest_tag) || die "$(L '无法获取最新版本：设置 TSUDOKU_VERSION，或 TSUDOKU_GH_PROXY' 'the latest release is unknown: set TSUDOKU_VERSION, or TSUDOKU_GH_PROXY')"
	fi
	[[ -n $tag ]] || tag=local

	local port fb users host
	if [[ $keep == 0 ]]; then
		local defport=${TSUDOKU_PORT:-}
		if [[ -z $defport ]]; then
			if [[ $ROOT == 1 ]] && ! port_in_use 443; then defport=443; else defport=$(random_port); fi
		fi
		if [[ -n ${TSUDOKU_PORT:-} ]]; then
			port_ok "$TSUDOKU_PORT" || die "$(L "端口 $TSUDOKU_PORT 不可用" "port $TSUDOKU_PORT is not available")"
			port=$TSUDOKU_PORT
		else
			ui_ask "$(L '端口（TCP 与 UDP）' 'Port (TCP and UDP)')" "$defport" port_ok "$(L "1–65535，未被占用$([[ $ROOT == 0 ]] && echo "，≥ $(unprivileged_start)")" "1–65535, free$([[ $ROOT == 0 ]] && echo ", ≥ $(unprivileged_start)")")" || exit 1
			port=$ANSWER
		fi
		if [[ -n ${TSUDOKU_FALLBACK:-} ]]; then
			is_fallback "$TSUDOKU_FALLBACK" || die "TSUDOKU_FALLBACK: host:port $(L '或' 'or') URL"
			fb=$TSUDOKU_FALLBACK
		elif [[ $TTY == 1 && ${TSUDOKU_UDP:-} != force ]]; then
			fallback_menu || exit 1
			fb=$ANSWER
		else
			fb=www.microsoft.com:443
		fi
		users=${TSUDOKU_USERS:-}
		if [[ -z $users ]]; then
			ui_ask "$(L '用户名（逗号分隔，可多个）' 'Users (comma-separated)')" "default" is_alias_list || exit 1
			users=$ANSWER
		fi
		is_alias_list "$users" || die "TSUDOKU_USERS: $users"
		[[ -z ${TSUDOKU_OUTBOUND:-} || $TSUDOKU_OUTBOUND == direct ]] || is_socks "$TSUDOKU_OUTBOUND" || die "TSUDOKU_OUTBOUND: socks5://[user:pass@]host:port"
		case ${TSUDOKU_UDP:-on} in on | off | force) ;; *) die "TSUDOKU_UDP: on, off, force" ;; esac
		case ${TSUDOKU_HTTPHT:-false} in true | false) ;; *) die "TSUDOKU_HTTPHT: true, false" ;; esac
		is_number01 "${TSUDOKU_PADDING:-0}" || die "TSUDOKU_PADDING: 0–1"
	fi
	host=${TSUDOKU_HOST:-$S_HOST}
	if [[ -z $host ]]; then
		info "$(L '检测公网地址…' 'detecting the public address…')"
		host=$(detect_ip)
		ui_ask "$(L '链接中的服务端地址（域名或 IP）' 'Server address in links (domain or IP)')" "$host" is_host || exit 1
		host=$ANSWER
	fi
	S_HOST=$host

	echo
	install_binary "$tag" || die "$(L '安装失败' 'installation failed')"
	ok "$(L "已安装 $BIN" "installed $BIN")"
	mkdir -p "$CONF_DIR" && chmod 700 "$CONF_DIR"
	if [[ $keep == 0 ]]; then
		svc_active 2>/dev/null && svc stop >/dev/null 2>&1
		write_config "$port" "$fb" || die "$(L '写入配置失败' 'could not write the configuration')"
		rm -f "$CONF_DIR"/clients/*.json
		local a
		for a in ${users//,/ }; do user_add "$a" || die "user $a"; done
		ok "$(L "已写入 $CONF" "wrote $CONF")"
	else
		ensure_api
	fi
	state_save
	service_write
	ok "$(L "服务：$S_MODE" "service: $S_MODE")"
	port=$(cfg_port)
	fw_open "$port" "$([[ $(cfg .udp) == off ]] && echo tcp || echo both)"
	[[ -n $(cfg .reverse) ]] && fw_open "$(cfg .reverse | sed 's/.*://')" tcp
	self_install && ok "$(L "管理面板：$DASH_BIN" "panel: $DASH_BIN")"
	if [[ $ROOT == 0 && :$PATH: != *":$BIN_DIR:"* ]]; then
		warn "$(L "$BIN_DIR 不在 PATH 中：把它加入 PATH，或运行 $DASH_BIN" "$BIN_DIR is not in PATH: add it, or run $DASH_BIN")"
	fi
	restart || die "$(L '服务未能启动' 'the server did not start')"

	echo
	ui_title "$(L '分享链接（含私钥，私下发送）' 'Links (they hold private keys: send them privately)')"
	for a in $(users_list); do
		print_link "$a" qr
		echo
	done
	printf '  %s%s%s\n' "$D" "$(L "服务端公钥：$(cat "$CONF_DIR/server.pub" 2>/dev/null)" "server public key: $(cat "$CONF_DIR/server.pub" 2>/dev/null)")" "$R"
	printf '  %s%s%s\n\n' "$B" "$(L "随时运行 tsudoku-dash 打开管理面板" "run tsudoku-dash any time for the panel")" "$R"
	[[ $ROOT == 1 ]] && [[ $CONTAINER == 1 || -z $S_FW_PORTS ]] &&
		printf '  %s%s%s\n' "$D" "$(L "若有云防火墙 / 安全组 / NAT 映射，放行 $port 的 TCP 与 UDP" "open $port, TCP and UDP, in any cloud firewall, security group or NAT mapping")" "$R"
	return 0
}

is_alias_list() {
	local a
	[[ -n $1 ]] || return 1
	for a in ${1//,/ }; do is_alias "$a" || return 1; done
}

uninstall() { # [--purge]
	local purge=${1:-}
	if [[ -z $purge && $TTY == 1 ]]; then
		ui_yes "$(L '卸载 tsudoku？' 'Uninstall tsudoku?')" n || return 1
		ui_yes "$(L "同时删除配置与密钥（$CONF_DIR）？" "Delete the configuration and keys too ($CONF_DIR)?")" n && purge=--purge
	fi
	[[ -n $S_MODE ]] || detect_mode
	service_remove
	local e
	for e in $S_FW_PORTS; do fw_close "${e%/*}"; done
	rm -f "$BIN" "$BIN.bak" "$BIN.new"
	if [[ $purge == --purge ]]; then
		rm -rf "$CONF_DIR"
		[[ $ROOT == 1 ]] && rm -f "$LOG_FILE" "$LOG_FILE.1"
	fi
	rm -f "$DASH_BIN"
	ok "$(L '已卸载' 'uninstalled')${purge:+ $(L '（含配置）' '(with the configuration)')}"
	[[ $purge == --purge ]] || info "$(L "配置保留在 $CONF_DIR" "the configuration is kept in $CONF_DIR")"
	return 0
}

usage() {
	# Under bash <(curl …) the script is a pipe, read once: fall back to the copy installed.
	local src=${BASH_SOURCE[0]:-$0}
	[[ -f $src ]] || src=$DASH_BIN
	sed -n '2,13p' "$src" 2>/dev/null | sed 's/^# \{0,1\}//'
	echo
	install_help
}

# ── Command line ─────────────────────────────────────────────────────────

need_install() {
	[[ -f $CONF && -x $BIN ]] || die "$(L '尚未安装：运行 install.sh' 'not installed: run install.sh')"
}

main() {
	state_load
	detect_arch
	detect_virt
	local cmd=${1:-}
	[[ $# -gt 0 ]] && shift
	case $cmd in
	-h | --help | help)
		usage
		return
		;;
	install | --install) ;;
	*)
		if [[ -f $CONF ]]; then
			have jq && JQ=jq || JQ=$BIN_DIR/jq
			[[ -n $S_MODE ]] || detect_mode
		fi
		;;
	esac
	case $cmd in
	'')
		if [[ -f $CONF && -x $BIN ]]; then
			[[ $TTY == 1 ]] || {
				status
				return
			}
			menu_main
		else
			install
		fi
		;;
	install | --install) install ;;
	dash | top) need_install && dash ;;
	status) need_install && status ;;
	link | links)
		need_install
		if [[ $# -gt 0 ]]; then print_link "$1" qr; else for a in $(users_list); do print_link "$a"; done; fi
		;;
	user | users)
		need_install
		local sub=${1:-list}
		[[ $# -gt 0 ]] && shift
		case $sub in
		list) $JQ -r '.users[]? | [(.alias // .key[:8]), (if .blocked then "blocked" else "active" end), "bandwidth \(.bandwidth // [0, 0] | map(tostring) | join("/")) Mbit/s", "data \(.data // 0) GB"] | @tsv' "$CONF" ;;
		add) user_add "${1:?alias}" "${2:-}" && print_link "$1" && restart ;;
		del) user_del "${1:?alias}" && restart ;;
		block) user_block "${1:?alias}" true && restart ;;
		unblock) user_block "${1:?alias}" false && restart ;;
		limit) user_limit "${1:?alias}" "${2:?down Mbit/s}" "${3:?up Mbit/s}" "${4:?data GB}" && restart ;;
		rekey) user_rekey "${1:?alias}" && print_link "$1" && restart ;;
		*) die "user list|add ALIAS [CREDENTIAL]|del|block|unblock|limit ALIAS DOWN UP GB|rekey ALIAS" ;;
		esac
		;;
	set)
		need_install
		local key=${1:-} val=${2:-}
		case $key in
		port) set_port "$val" ;;
		fallback) set_fallback "$val" ;;
		outbound) set_outbound "$val" && [[ $val != direct ]] && test_socks "$val" ;;
		udp) set_udp "$val" ;;
		httpht) set_httpht "$val" ${3+"$3"} ;;
		padding) set_padding "$val" ;;
		reverse) set_reverse "$val" ;;
		host) set_host "$val" ;;
		log) set_log "$val" ;;
		*) die "set port|fallback|outbound|udp|httpht|padding|reverse|host|log VALUE" ;;
		esac || exit 1
		[[ $key == host ]] || restart
		;;
	start | stop)
		need_install
		svc "$cmd" >/dev/null 2>&1
		;;
	restart) need_install && restart ;;
	logs) need_install && svc_logs "${1:-100}" ;;
	upgrade | --upgrade) need_install && upgrade "${1:-}" ;;
	uninstall | --uninstall) uninstall "${1:-}" ;;
	*) die "$(L '未知命令' 'unknown command'): $cmd ($(L '见' 'see') --help)" ;;
	esac
}

main "$@"
exit $?
