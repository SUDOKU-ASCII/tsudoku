#!/bin/sh
# tsudoku in Docker: a server, configured from the environment on its first
# start, and the commands that print its users' links and manage its users.
#
#	tsudoku-docker [ARGS]         run the server; with ARGS, tsudoku ARGS
#	tsudoku-link [ALIAS]          print the links of the users, or of one
#	tsudoku-user add|del ALIAS    add a user and print its link, or remove one
#	tsudoku-user list             list the users
#
# $TSUDOKU_DIR, /etc/tsudoku, holds server.json, which is used as is once
# written; server.pub, the server public key; and clients/ALIAS.json, the
# server key and private key of each user, from which links are made. A
# link takes the server's host from TSUDOKU_HOST, or else the detected
# public IP; its port, udp and padding-rate from server.json; httpht.host
# from TSUDOKU_HTTPHT_HOST; and any other field from the user's file.
set -eu
umask 077

dir=${TSUDOKU_DIR:-/etc/tsudoku}
server=$dir/server.json

die() {
	echo "tsudoku: $*" >&2
	exit 1
}

# write FILE replaces FILE with standard input in place, so that FILE may be
# a bind mount.
write() {
	cat >"$1.tmp"
	cat "$1.tmp" >"$1"
	rm "$1.tmp"
}

# init writes server.json from the environment.
init() {
	[ -n "${TSUDOKU_FALLBACK:-}" ] || [ "${TSUDOKU_UDP:-}" = force ] ||
		die "TSUDOKU_FALLBACK: required on the first start: where probes go, such as www.example.com:443"
	aliases=$(echo "${TSUDOKU_USERS:-default}" | tr ',' ' ')
	for a in $aliases; do valid "$a"; done
	case ${TSUDOKU_UDP:-on} in on | off | force) ;; *) die "TSUDOKU_UDP: on, off or force" ;; esac
	case ${TSUDOKU_HTTPHT:-false} in true | false) ;; *) die "TSUDOKU_HTTPHT: true or false" ;; esac
	echo "${TSUDOKU_PADDING:-0}" | grep -Eq '^[0-9]*\.?[0-9]+$' || die "TSUDOKU_PADDING: a number in [0, 1]"
	echo "${TSUDOKU_REVERSE:-0}" | grep -Eq '^[0-9]+$' || die "TSUDOKU_REVERSE: a port"
	mkdir -p "$dir/clients"
	# shellcheck disable=SC2046 # private key, public key, credential
	set -- $(tsudoku keygen | awk '{print $2}')
	echo "$2" >"$dir/server.pub"
	final=$server
	server=$server.new
	jq -n --arg listen ":${TSUDOKU_PORT:-443}" --arg key "$1" --arg fallback "${TSUDOKU_FALLBACK:-}" \
		--arg udp "${TSUDOKU_UDP:-on}" --argjson httpht "${TSUDOKU_HTTPHT:-false}" \
		--argjson padding "${TSUDOKU_PADDING:-0}" --argjson reverse "${TSUDOKU_REVERSE:-0}" '
		{listen: $listen, "private-key": $key, users: []}
		+ if $udp == "force" then {} else {fallback: $fallback} end + {udp: $udp}
		+ if $httpht then {httpht: {enable: true}} else {} end
		+ if $padding != 0 then {"padding-rate": $padding} else {} end
		+ if $reverse != 0 then {reverse: ":\($reverse)"} else {} end' >"$server"
	for a in $aliases; do add "$a"; done
	mv "$server" "$final"
	server=$final
	echo "tsudoku: wrote $server" >&2
}

valid() {
	case $1 in
	"" | *[!A-Za-z0-9._-]*) die "user $1: an alias is letters, digits, '.', '_' and '-'" ;;
	esac
}

add() {
	valid "$1"
	! jq -e --arg a "$1" 'any(.users[]?; .alias == $a)' "$server" >/dev/null || die "user $1: exists"
	[ -s "$dir/server.pub" ] || die "$dir/server.pub: missing: put the server public key in it"
	# shellcheck disable=SC2046 # alias, private key, public key, credential
	set -- "$1" $(tsudoku keygen | awk '{print $2}')
	mkdir -p "$dir/clients"
	jq -n --arg sk "$(cat "$dir/server.pub")" --arg pk "$2" '{"server-key": $sk, "private-key": $pk}' >"$dir/clients/$1.json"
	jq --arg a "$1" --arg k "$4" '.users += [{alias: $a, key: $k}]' "$server" | write "$server"
}

del() {
	jq -e --arg a "$1" 'any(.users[]?; .alias == $a)' "$server" >/dev/null || die "user $1: no such user"
	jq --arg a "$1" 'del(.users[] | select(.alias == $a))' "$server" | write "$server"
	rm -f "$dir/clients/$1.json"
}

# address prints the server's host:port as clients reach it.
address() {
	port=$(jq -r .listen "$server" | sed "s/.*://")
	host=${TSUDOKU_HOST:-}
	if [ -z "$host" ]; then
		for url in https://api.ipify.org https://ifconfig.me/ip https://ipv4.icanhazip.com; do
			host=$(wget -qO- -T 5 "$url" 2>/dev/null | tr -d '[:space:]') || true
			echo "$host" | grep -Eq '^[0-9.]+$' && break
			host=
		done
		[ -n "$host" ] || die "the public address: not found: set TSUDOKU_HOST"
		echo "tsudoku: TSUDOKU_HOST not set: links use the detected address $host" >&2
	fi
	case $host in
	\[*) ;;
	*:*) host="[$host]" ;;
	esac
	echo "$host:$port"
}

# link prints the link of user $1 on the server at $addr.
link() {
	l=$(jq -n --slurpfile s "$server" --slurpfile c "$dir/clients/$1.json" --arg addr "$addr" \
		--arg host "${TSUDOKU_HTTPHT_HOST:-}" '
		$s[0] as $s
		| if $s.udp == "off" or $s.udp == "force" then {udp: $s.udp} else {} end
		+ if $s["padding-rate"] then {"padding-rate": $s["padding-rate"]} else {} end
		+ if $host != "" and $s.httpht.enable then {httpht: {enable: true, host: $host}} else {server: $addr} end
		+ $c[0]' | tsudoku link -c /dev/stdin)
	echo "$l#$1"
}

# links prints the link of user $1, or of every user that is not blocked.
links() {
	[ -f "$server" ] || die "$server: missing: start the server first"
	addr=$(address)
	if [ $# -gt 0 ]; then
		[ -f "$dir/clients/$1.json" ] || die "user $1: no link: its private key is not kept here"
		link "$1"
		return
	fi
	for a in $(jq -r '.users[]? | select(.blocked != true) | .alias // empty' "$server"); do
		if [ -f "$dir/clients/$a.json" ]; then
			l=$(link "$a")
			echo "$a  $l"
		fi
	done
}

user() {
	[ -f "$server" ] || die "$server: missing: start the server first"
	case ${1:-} in
	add)
		[ $# -eq 2 ] || die "usage: tsudoku-user add ALIAS"
		add "$2"
		links "$2"
		echo "tsudoku: restart the container for the change to take effect" >&2
		;;
	del)
		[ $# -eq 2 ] || die "usage: tsudoku-user del ALIAS"
		del "$2"
		echo "tsudoku: restart the container for the change to take effect" >&2
		;;
	list)
		jq -r '.users[]? | (.alias // .key) + if .blocked then "  (blocked)" else "" end' "$server"
		;;
	*) die "usage: tsudoku-user add|del ALIAS, or tsudoku-user list" ;;
	esac
}

case ${0##*/} in
tsudoku-link) links "$@" ;;
tsudoku-user) user "$@" ;;
*)
	[ $# -eq 0 ] || exec tsudoku "$@"
	[ -f "$server" ] || init
	tsudoku-link || echo "tsudoku: no links printed" >&2
	exec tsudoku -c "$server"
	;;
esac
