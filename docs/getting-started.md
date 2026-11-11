# Getting started

<p align="center"><a href="getting-started.zh_CN.md">中文</a> · <a href="../README.md">README</a> · <a href="configuration.md">Configuration</a> · <a href="protocol.md">Protocol</a></p>

This guide sets up a server and its clients, step by step, and documents
the HTTP APIs. What each configuration field means is in
[configuration](configuration.md).

- [Install](#install)
- [Keys](#keys)
- [A server](#a-server)
- [A client](#a-client)
- [Several users](#several-users)
- [Choosing a fallback](#choosing-a-fallback)
- [Chaining servers](#chaining-servers)
- [httpht through a CDN](#httpht-through-a-cdn)
- [Exposing a home network](#exposing-a-home-network)
- [Docker](#docker)
- [Dashboards](#dashboards)
- [API reference](#api-reference)

## Install

Each [release](https://github.com/SUDOKU-ASCII/tsudoku/releases) has a
binary for Linux, macOS, Windows and OpenBSD, amd64 and arm64, and for
Android, arm64. On a Linux server:

```sh
curl -LO https://github.com/SUDOKU-ASCII/tsudoku/releases/latest/download/tsudoku-linux-amd64
install -m 755 tsudoku-linux-amd64 /usr/local/bin/tsudoku
```

To build instead, with Go 1.26 or later:

```sh
make                       # ./tsudoku; or go build ./cmd/tsudoku
make release               # every platform, into dist/
make test
```

For a server in Docker, see [Docker](#docker).

## Keys

`tsudoku keygen` prints a new key pair and the credential of its private
key. Run it once for the server and once for each user:

```
private-key: …
public-key:  …
credential:  …
```

| printed | of the server's keygen | of a user's keygen |
|---|---|---|
| `private-key` | `private-key` in `server.json` | `private-key` in that user's client |
| `public-key` | `server-key` in every client | not used |
| `credential` | not used | `key` of that user in the server's `users` |

A user can run keygen on their own machine and send only the credential,
so that their private key never leaves it. Why no secret is shared is in
[configuration](configuration.md#keys).

## A server

On a server at 203.0.113.7, `server.json`:

```json
{
  "listen": ":443",
  "private-key": "SERVER-PRIVATE-KEY",
  "users": [
    {"alias": "alice", "key": "ALICE-CREDENTIAL", "bandwidth": [100, 20], "data": 500}
  ],
  "fallback": "www.example.com:443"
}
```

Open port 443 in the firewall, TCP and UDP, and run:

```sh
tsudoku -c server.json
```

alice may use 100 Mbit/s down, 20 up and 500 GB a month. A connection
that fails the handshake, such as a browser's, reaches
`www.example.com:443` instead.

## A client

On alice's machine, `client.json`:

```json
{
  "listen": "127.0.0.1:1080",
  "server": "203.0.113.7:443",
  "server-key": "SERVER-PUBLIC-KEY",
  "private-key": "ALICE-PRIVATE-KEY"
}
```

```sh
tsudoku -c client.json
```

`127.0.0.1:1080` is a SOCKS5 and an HTTP proxy on one port. Point
applications at it, or the system:

```sh
export https_proxy=http://127.0.0.1:1080 http_proxy=http://127.0.0.1:1080
curl -x socks5h://127.0.0.1:1080 https://www.example.com
```

The client starts in `pac` mode: mainland China direct, the rest through
the server. `"mode": "global"` sends everything through the server; the
rules for other regions are in
[configuration](configuration.md#routing).

A client configuration can be handed out as a link instead, which holds
the private key, so send it privately:

```sh
tsudoku link -c client.json       # prints tsudoku://…
tsudoku -link 'tsudoku://…'       # runs the client of a link
```

## Several users

For each user:

1. Run `tsudoku keygen`, or have the user run it and send the credential.
2. Add the credential to the server's `users`, with an alias for the logs:
   `{"alias": "carol", "key": "CAROL-CREDENTIAL"}`.
3. Give the user a client configuration, or its link
   (`tsudoku link -c carol.json`).
4. Restart the server; users are read on start.

To revoke a user, set `"blocked": true` or delete the entry; to replace a
key, replace the credential. Usage is kept by credential, in
`server.usage.json` next to `server.json`.

## Choosing a fallback

The fallback is what anyone who is not a user sees on the port:

| `fallback` | the port looks like |
|---|---|
| `www.example.com:443` or `https://www.example.com` | that website, TLS and all |
| `127.0.0.1:8080` | a local web server |
| `127.0.0.1:22` | port forwarding: SSH |
| `203.0.113.8:443` | a chain: the next proxy, which answers probes itself |

A website you run yourself, on the same machine, is the most consistent
choice: its address, certificate and pages agree.

## Chaining servers

A server whose fallback is another tsudoku server relays that server's
clients to it, without their keys:

```
client ──► A (203.0.113.7) ──fallback──► B (203.0.113.8) ──► internet
```

Server A, with users of its own:

```json
{
  "listen": ":443",
  "private-key": "A-PRIVATE-KEY",
  "users": [{"alias": "alice", "key": "CREDENTIAL-AT-A"}],
  "fallback": "203.0.113.8:443"
}
```

A client of B dials A, with B's public key, and UDP over the TCP session,
as native UDP does not pass a fallback:

```json
{
  "server": "203.0.113.7:443",
  "server-key": "B-PUBLIC-KEY",
  "private-key": "PRIVATE-KEY-AT-B",
  "udp": "off"
}
```

Its traffic leaves from B and counts toward its quota at B.

## httpht through a CDN

On the server, `"httpht": {"enable": true}`. Point a CDN domain, here
`cdn.example.com`, at the server's port, with response buffering off. The
client:

```json
{
  "httpht": {"enable": true, "host": "https://cdn.example.com:443/any/prefix"},
  "server": "104.16.1.1:443",
  "server-key": "SERVER-PUBLIC-KEY",
  "private-key": "USER-PRIVATE-KEY"
}
```

`server` is the CDN address to dial, such as a preferred IP; without it
the client dials `cdn.example.com`. `"udp": "force"` takes HTTP/3.

## Exposing a home network

A client at home can expose services of its network on a port of the
server, the reverse port, without a port opened at home:

```
browser, ssh, Minecraft ──► 203.0.113.7:8080 ══ tsudoku ══ home client ──► 192.168.1.1:80
```

The server opens a reverse port and allows the user names:

```json
{
  "listen": ":443",
  "reverse": ":8080",
  "private-key": "SERVER-PRIVATE-KEY",
  "users": [
    {"alias": "home", "key": "USER-CREDENTIAL",
     "expose": ["/music", "/luci", "ssh", "minecraft"]}
  ],
  "fallback": "www.example.com:443"
}
```

The home client maps those names to services:

```json
{
  "server": "203.0.113.7:443",
  "server-key": "SERVER-PUBLIC-KEY",
  "private-key": "USER-PRIVATE-KEY",
  "expose": {
    "/music": "127.0.0.1:4533",
    "/luci": "http://192.168.1.1/",
    "ssh": "192.168.1.10:22",
    "minecraft": "192.168.1.20:25565"
  }
}
```

| visitor | reaches |
|---|---|
| `http://203.0.113.7:8080/music/` | Navidrome, with `ND_BASEURL=/music` |
| `http://203.0.113.7:8080/luci/` | OpenWrt's LuCI |
| `ssh -p 8080 user@203.0.113.7` | the SSH server |
| Minecraft, server `203.0.113.7:8080` | the Minecraft server |

Navidrome is told its path; LuCI cannot be, so it is given as a URL, and
the home client mounts it under `/luci` as it is.

Open 8080/tcp in the server's firewall. The reverse port is plain HTTP:
do not send passwords to an HTTP service over it from an untrusted
network. How names match is in
[configuration](configuration.md#reverse-proxy), and what mounting cannot
do under [Mounting](configuration.md#mounting).

## Docker

The image runs a server. On its first start it writes its configuration
from the environment, then, on every start, prints a link per user:

```sh
docker build -t tsudoku .         # or make docker
docker run -d --name tsudoku --restart unless-stopped --network host \
  -v tsudoku:/etc/tsudoku \
  -e TSUDOKU_FALLBACK=www.example.com:443 \
  -e TSUDOKU_HOST=203.0.113.7 \
  -e TSUDOKU_USERS=alice,bob \
  tsudoku
docker logs tsudoku
```

`docker-compose.yml` does the same with `docker compose up -d`.

| variable | default | |
|---|---|---|
| `TSUDOKU_FALLBACK` | required | `fallback` |
| `TSUDOKU_PORT` | `443` | the port, TCP and UDP |
| `TSUDOKU_USERS` | `default` | the users' aliases, comma-separated |
| `TSUDOKU_UDP` | `on` | `udp`: `on` or `off` |
| `TSUDOKU_HTTPHT` | `false` | `httpht.enable` |
| `TSUDOKU_PADDING` | `0` | `padding-rate` |
| `TSUDOKU_REVERSE` | | `reverse`: a TCP port for the reverse proxy |
| `TSUDOKU_HOST` | the public IP | the server's name or address in links |
| `TSUDOKU_HTTPHT_HOST` | | `httpht.host` in links, such as a CDN's URL |
| `TZ` | UTC | the time zone of the data quotas |

The variables above `TSUDOKU_HOST` are read on the first start only:
from then on `/etc/tsudoku/server.json` is the configuration, edited as
any other and read on restart; one put there beforehand is used as is.
`TSUDOKU_HOST` and `TSUDOKU_HTTPHT_HOST` are read whenever links are
printed. Without `TSUDOKU_HOST`, the public IPv4 address is asked of
api.ipify.org, ifconfig.me or icanhazip.com.

```sh
docker exec tsudoku tsudoku-link            # the links of all users
docker exec tsudoku tsudoku-link alice      # alice's
docker exec tsudoku tsudoku-user add carol  # a new user, and its link
docker exec tsudoku tsudoku-user del carol
docker exec tsudoku tsudoku-user list
docker restart tsudoku                      # users added or removed take effect
```

The server needs only the users' credentials, but links need their
private keys: the image keeps them in `/etc/tsudoku/clients/ALIAS.json`,
readable by root only. Deleting a user's file once its link is handed out
leaves the user as it is, but its link can no longer be printed. A link
takes its port, `udp` and `padding-rate` from `server.json`, and any other
client field from the user's file, such as `"mode": "global"` or
`"udp": "force"`.

With `--network host` the server listens on the host's port. With `-p`,
publish the same port for TCP and UDP: `-p 443:443/tcp -p 443:443/udp`.
To turn on the users API, add `api` to `/etc/tsudoku/server.json` and
restart.

## Dashboards

The client serves the API of mihomo (Clash.Meta), so the dashboards made
for it work with tsudoku: [zashboard](https://github.com/Zephyruso/zashboard),
[metacubexd](https://github.com/MetaCubeX/metacubexd) and
[Yacd-meta](https://github.com/MetaCubeX/Yacd-meta). They show the
connections, traffic, rules and log, switch the mode, choose where global
mode goes and test delays.

Add `api` to `client.json`:

```json
"api": {"listen": "127.0.0.1:9090", "secret": "A-LONG-RANDOM-STRING", "ui": "/opt/zashboard"}
```

`secret` is optional, but whoever can use the API sees every site the
client visits and can close its connections; without a secret that is
anyone who reaches the address, a web page in your browser too. `openssl
rand -hex 16` makes one. `ui`,
optional, is a directory of dashboard files, served at `/ui/`:

```sh
curl -LO https://github.com/Zephyruso/zashboard/releases/latest/download/dist.zip
unzip dist.zip && mv dist /opt/zashboard
```

Then open `http://127.0.0.1:9090/ui/`, and give the dashboard the
address `http://127.0.0.1:9090` and the secret. zashboard takes them in
its URL as well:

```
http://127.0.0.1:9090/ui/#/setup?hostname=127.0.0.1&port=9090&secret=A-LONG-RANDOM-STRING
```

Hosted copies, such as `https://board.zash.run.place` or
`https://yacd.metacubex.one`, work without `ui` in Chrome and Firefox as
long as the API is on `127.0.0.1`; an HTTPS page may not call a plain
HTTP API at another address, so for an API on the LAN, serve the
dashboard with `ui` and open it from the API's own address.

How tsudoku appears in a dashboard:

| dashboard | tsudoku |
|---|---|
| mode `rule` | `pac` |
| mode `global`, `direct` | the same |
| proxy named after `server`, type `Tsudoku` | through the server |
| `DIRECT`, `REJECT` | direct, reject |
| group `GLOBAL` | where global mode sends targets: the server (default), `DIRECT` or `REJECT` |
| rule `Local` | local networks and names, always direct |
| rule set per list, such as `ads` | a list of `rules`, or the inline rules of one action |
| rule `Match` | the mode's default: the server in `pac`, `GLOBAL` in `global` |

Only the mode, the log level and `GLOBAL`'s choice change through the API,
and none is written to `client.json`: a restart returns to the
configuration. Rules cannot be disabled, and there is no TUN, no
proxy providers and no configuration reload.

A server shows its users' usage and speed through an API of its own,
read-only. Add to `server.json`:

```json
"api": {"listen": "127.0.0.1:9091", "secret": "A-LONG-RANDOM-STRING"}
```

and read it on the server, or from elsewhere through an SSH tunnel
(`ssh -L 9091:127.0.0.1:9091 203.0.113.7`):

```sh
curl -H 'Authorization: Bearer A-LONG-RANDOM-STRING' http://127.0.0.1:9091/users
```

## API reference

### Common

- Given a secret, every request carries it, as `Authorization: Bearer
  SECRET`, but CORS preflights and, on a client, `/ui/`. A WebSocket may
  carry it as `?token=SECRET` instead. Without it, the answer is `401
  {"message": "Unauthorized"}`. With no secret set, nothing is refused.
- Any origin may call the API (`Access-Control-Allow-Origin: *`, and
  private network access is allowed): the secret is what guards it.
- Bodies are JSON. Errors are `{"message": "…"}` with a 4xx or 5xx
  status; changes answer `204 No Content`.
- A stream is a WebSocket of JSON text messages if the request asks for
  one, else a chunked response of JSON lines, one per message.
- `?interval=MS` sets the period of the streams that take it, by default
  1000, at least 100.
- Byte counts are bytes; speeds are bytes a second; times are RFC 3339.

```sh
S='Authorization: Bearer SECRET'
curl -H "$S" http://127.0.0.1:9090/configs
curl -H "$S" -X PATCH -d '{"mode": "global"}' http://127.0.0.1:9090/configs
curl -H "$S" -N http://127.0.0.1:9090/traffic          # a line a second
websocat 'ws://127.0.0.1:9090/logs?level=debug&token=SECRET'
```

### Client

| request | answer |
|---|---|
| `GET /` | `{"hello": "tsudoku"}` |
| `GET /version` | `{"version": "tsudoku VERSION", "meta": true}` |
| `GET /configs` | the settings, below |
| `PATCH /configs` | change `mode` and `log-level` |
| `GET /proxies` | `{"proxies": {NAME: proxy, …}}` |
| `GET /proxies/{name}` | a proxy |
| `PUT /proxies/GLOBAL` | `{"name": NAME}`: where global mode goes |
| `GET /proxies/{name}/delay` | test a proxy: `{"delay": MS}` |
| `GET /group` | `{"proxies": [GLOBAL]}` |
| `GET /group/GLOBAL` | the `GLOBAL` proxy |
| `GET /group/GLOBAL/delay` | test its members at once: `{NAME: MS, …}` |
| `GET /rules` | `{"rules": [rule, …]}` |
| `GET /providers/rules` | `{"providers": {NAME: provider, …}}`: the downloaded lists |
| `PUT /providers/rules/{name}` | download a list now |
| `GET /providers/proxies` | `{"providers": {}}` |
| `GET /connections` | the connections, below; a WebSocket streams them, `?interval=` |
| `DELETE /connections` | close every connection |
| `DELETE /connections/{id}` | close one |
| `GET /traffic` | stream, each second: `{"up", "down", "upTotal", "downTotal"}` |
| `GET /memory` | stream, each second: `{"inuse": BYTES, "oslimit": 0}` |
| `GET /logs` | stream of log lines, `?level=`, `?format=structured` |
| `POST /cache/dns/flush` | empty the DNS cache |
| `GET /ui/` | the files of `api.ui`, without the secret |

**`GET /configs`**

```json
{
  "mode": "rule", "mode-list": ["rule", "global", "direct"],
  "log-level": "info",
  "mixed-port": 1080, "port": 0, "socks-port": 0, "redir-port": 0, "tproxy-port": 0,
  "allow-lan": false, "bind-address": "127.0.0.1",
  "ipv6": false, "tun": {"enable": false}
}
```

`mixed-port` and `bind-address` are those of `listen`, `allow-lan` is
whether it listens beyond loopback; the client has one port, so the
others are `0`.

**`PATCH /configs`** takes `{"mode": "rule" | "global" | "direct"}` (or
`pac`), `{"log-level": "error" | "warning" | "info" | "debug" |
"silent"}`, or both. Any other field is a `400`: it is set in the
configuration file. `silent` is `error`, the least tsudoku logs.
Switching to `rule` downloads the lists the first time.

**A proxy**

```json
{
  "name": "203.0.113.7:443", "type": "Tsudoku",
  "alive": true, "udp": true,
  "history": [{"time": "2026-11-10T21:43:40+08:00", "delay": 265}]
}
```

`type` is `Tsudoku` for the server, named by `server`, `Direct`,
`Reject` or `Selector` for `GLOBAL`, which adds `"all": [SERVER,
"DIRECT", "REJECT"]` and `"now"`. `history` holds the last 10 tests, a
failed one with `delay` `0`, and `alive` is whether the last passed.
`xudp`, `tfo`, `hidden`, `icon` and `extra` are always `false`, `""` or
`{}`.

**Delay tests**: `?url=URL&timeout=MS`, and `&expected=` as mihomo
writes it (`204`, `200/204`, `200-299`). The test is a `HEAD` request for
`url`, the connection included, by that proxy: through the server,
directly with the client's DNS, or not at all for `REJECT`. A test of
`GLOBAL` tests what it selects. The answer is `{"delay": MS}`, or `504`
on timeout and `503` on any other failure, or the wrong status. A group
test answers with the members that passed only.

**A rule**

```json
{"index": 1, "type": "RuleSet", "payload": "ads", "proxy": "REJECT", "size": 976,
 "extra": {"disabled": false}}
```

The rules come in the order they are tried: `Local`, the lists and inline
rules, then `Match`. `payload` names a list: `ads`, a list by the last
part of its URL, such as `direct.txt`, or `inline-direct`, `inline-proxy`
and `inline-reject` for the single rules of `rules`. `size` is the
number of entries, `-1` for `Local` and `Match`. In `global` and
`direct` mode, all but reject rules are `disabled`.

**A rule provider**

```json
{"name": "direct.txt", "type": "Rule", "vehicleType": "HTTP", "behavior": "classical",
 "format": "text", "ruleCount": 117893, "updatedAt": "2026-11-10T09:12:01+08:00",
 "url": "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/direct.txt"}
```

`updatedAt` is when the list was last downloaded; the zero time if it
never was. `PUT /providers/rules/{name}` downloads it at once and
answers when it is done, `503` with the error if it fails.

**`GET /connections`**

```json
{
  "uploadTotal": 7165, "downloadTotal": 17288, "memory": 12167432,
  "connections": [{
    "id": "4c0e8a9e-…", "start": "2026-11-10T21:45:02+08:00",
    "upload": 325, "download": 4120,
    "chains": ["203.0.113.7:443", "GLOBAL"], "rule": "Match", "rulePayload": "",
    "metadata": {
      "network": "tcp", "type": "Socks5",
      "sourceIP": "127.0.0.1", "sourcePort": "53122",
      "host": "www.example.com", "destinationIP": "", "destinationPort": "443",
      "inboundIP": "127.0.0.1", "inboundPort": "1080", "inboundName": "tsudoku",
      "dnsMode": "normal", "process": "", "processPath": "", "specialRules": "", "sniffHost": ""
    }
  }]
}
```

- `upload` and `download` are the bytes the application sent and
  received; the totals add up every connection since the client started.
- `type` is `Socks5`, `HTTP`, or `HTTPS` for a `CONNECT`. `host` is the
  target given by name, `destinationIP` the one given by address.
- `chains` is where the connection went, then `GLOBAL` if global mode
  chose it. `rule` is `Local`, `RuleSet` with the list in `rulePayload`,
  or `Match` when the mode decided.
- A SOCKS5 UDP association is one connection for each of its routes,
  shown with the first target sent that way.

**`GET /traffic`** sends, each second, the bytes of the last second,
`up` and `down`, and the totals since start, `upTotal` and `downTotal`,
counted as in `/connections`.

**`GET /logs`** sends `{"type": LEVEL, "payload": LINE}` for each line
at `?level=` or above, by default `info`. `?format=structured` sends
`{"time": "15:04:05", "level": LEVEL, "message": LINE, "fields": []}`.
Levels are `error`, `warning`, `info`, `debug` and `silent`. A subscriber
at `debug` receives debug lines whatever `log` is; they are made only
while someone listens.

### Server

| request | answer |
|---|---|
| `GET /` | `{"hello": "tsudoku"}` |
| `GET /version` | `{"version": "tsudoku VERSION"}` |
| `GET /users` | `{"users": [user, …]}`, in the order configured; a WebSocket streams it, `?interval=` |
| `GET /users/{name}` | a user, by alias, or UID in hex; `404` if none |
| `GET /traffic` | stream, each second: `{"up", "down", "upTotal", "downTotal"}` of all users |

**A user**

```json
{
  "alias": "alice", "uid": "85bd1ea0103e43bc", "blocked": false,
  "bandwidth": [100, 20], "quota": 500000000000,
  "month": "2026-11", "used": 24453,
  "down": 17288, "up": 7165, "downSpeed": 11237, "upSpeed": 5387,
  "sessions": 2, "expose": ["/music"], "exposed": ["/music"]
}
```

| field | |
|---|---|
| `alias`, `uid` | the user's alias, and the UID of its credential |
| `blocked` | `blocked` in the configuration |
| `bandwidth` | `[down, up]` in Mbit/s; `0`: unlimited |
| `quota` | bytes a month; `0`: unlimited |
| `month`, `used` | the quota's month, and the bytes used in it, both ways |
| `down`, `up` | bytes to and from the user since the server started |
| `downSpeed`, `upSpeed` | bytes a second over the last second |
| `sessions` | sessions open now: TCP, httpht and native UDP |
| `expose` | the names the user may expose |
| `exposed` | the names the user's client exposes now |

Every count is of bytes on the wire, padding and framing included, as the
quota counts them. On `/traffic`, `up` is from users to the server and
`down` from the server to users. The API changes nothing: users are still
edited in `server.json`.
