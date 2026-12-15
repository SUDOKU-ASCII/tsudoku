# Configuration

<p align="center"><a href="configuration.zh_CN.md">中文</a> · <a href="../README.md">README</a> · <a href="getting-started.md">Getting started</a> · <a href="protocol.md">Protocol</a></p>

Every field of a configuration, and how each part of tsudoku behaves.
[Getting started](getting-started.md) builds configurations from scratch.

- [Keys](#keys)
- [Fields](#fields)
- [Fallback](#fallback)
- [Outbound](#outbound)
- [httpht](#httpht)
- [Routing](#routing)
- [DNS](#dns)
- [Reverse proxy](#reverse-proxy)
- [Links](#links)
- [APIs](#apis)

## Keys

`tsudoku keygen` makes a key pair and the credential of its private key:
the server's private key goes in `server.json` and its public key in
every client; each user's private key goes in that user's client, and
its credential in the server's `users`. The two ends authenticate each
other with public keys only, so no secret is shared:

- A client knows the server's public key. Only the holder of the server's
  private key can answer a hello, so a client never communicates with an
  illegitimate party. The server's private key is only in `server.json`;
  if it leaks, generate a new one and give clients the new `server-key`.
- The server knows each user's credential: the user's public key and UID
  (the first 8 bytes of SHA-256 of the private key). The UID, masked in the
  hello, tells the server whose key to check for authentication, and only
  that user's private key passes.
- A user's private key stays only on the user's side. If it leaks, block
  the user or replace its credential; no other user is affected.

## Fields

`tsudoku -c FILE` runs a server or a client, by the file: one with
`server-key` is a client configuration. Every field is listed below, and
shown in the complete examples at the end of this section;
[getting started](getting-started.md) builds smaller ones step by
step.

### Server

| field | default | |
|---|---|---|
| `listen` | | TCP and UDP address |
| `private-key` | | server private key |
| `users` | | users, see Users |
| `fallback` | required; unused with `udp` `force` | the fallback of connections that fail the handshake; see Fallback |
| `udp` | `on` | `on`: serve a native UDP listener on the same port; `off`: TCP only; `force`: native UDP only, for clients with `udp` `force`, without `httpht` or `reverse`, and silent to invalid datagrams |
| `httpht.enable` | `false` | serve httpht on the same port |
| `reverse` | | the TCP address to listen on for the reverse port, such as `:8080`; see Reverse proxy |
| `outbound` | `direct` | how targets are reached: `direct`, or `socks5://[user:pass@]host:port`; see Outbound |
| `api` | | the users API; see API |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]`, at most 0.2 recommended |
| `log` | `info` | `error`, `warn`, `info` or `debug` |

### Users

| field | default | |
|---|---|---|
| `key` | | the user's credential |
| `alias` | the UID in hex | the user's name in logs |
| `bandwidth` | unlimited | `[down, up]` in Mbit/s of actual payload; `0`: unlimited |
| `data` | unlimited | GB (10⁹ bytes) on the wire a month, counted both ways |
| `blocked` | `false` | refuse the user |
| `expose` | none | names the user may expose on the reverse port; `"*"`: any |

All of a user's sessions, TCP, httpht and native UDP, share their
bandwidth and data. The handshake of a blocked user, or of one whose data
is used up, goes to the fallback, as an unknown user's does, and once the
data is used up the user's sessions end. Data quotas are by calendar
month, in the server's local time. The usage is kept at the same path as
the configuration file, `server.json` in `server.usage.json`, by user key,
so a new alias keeps it and a new key starts afresh; it is saved every
minute and on exit.

### Client

| field | default | |
|---|---|---|
| `server` | | server `host:port`, or the address to dial for `httpht.host` |
| `server-key` | | server public key; its presence marks a client configuration |
| `private-key` | | user private key |
| `listen` | `127.0.0.1:1080`; none with `expose` | SOCKS5 (TCP and UDP) and HTTP proxy mixed in on one port |
| `udp` | `on` | `on`: UDP over UDP, TCP over TCP; `off`: everything over the TCP session; `force`: TCP too over native UDP; with httpht, HTTP/3 |
| `httpht.enable` | `false` | connect over httpht |
| `httpht.host` | `http://server` | httpht URL prefix; see httpht |
| `conns` | `2` | sessions in the pool |
| `mode` | `pac` | `pac`, `global` or `direct`; see Routing |
| `rules` | China lists | see Routing |
| `dns` | see DNS | DNS over HTTPS servers |
| `expose` | | services to expose, `{"name": "host:port"}`, or a URL to mount; see Reverse proxy |
| `api` | | the dashboard API; see API |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]`, at most 0.2 recommended |
| `low-entropy` | `false` | send the whole session, handshake included, in the low-entropy layout: bytes with about 3 bits set, at the same 1.25x after the handshake; the server takes either layout without configuration |
| `log` | `info` | `error`, `warn`, `info` or `debug` |

### API

| field | default | |
|---|---|---|
| `api.listen` | none | TCP address of the API, such as `127.0.0.1:9090` |
| `api.secret` | none | the bearer token every request then carries; see APIs |
| `api.ui` | none | client only: a dashboard's directory, served at `/ui/` |

### Complete examples

A server, with every field: alice is limited to 100 Mbit/s down and
20 up and 500 GB a month, and may expose `/music`, `/luci` and `ssh`
on the reverse port; bob is blocked.

```json
{
  "listen": ":443",
  "private-key": "8yLu0YuJB0_Hsq5165zKYIatHQ9rdwf4Rjs3Wrs47Nw",
  "users": [
    {
      "alias": "alice",
      "key": "MpxcY7XpTUocvZwhgDYcZsUmqxhZ61YxR_ACfXGmskQqmlI8DEYlZw",
      "bandwidth": [100, 20],
      "data": 500,
      "expose": ["/music", "/luci", "ssh"]
    },
    {
      "alias": "bob",
      "key": "JtgOQHKsEUFyCO6hb9D9JhKmSnzEsa_GY-FQOeQ9MIQ7Sys6wNZIWw",
      "blocked": true
    }
  ],
  "fallback": "127.0.0.1:80",
  "udp": "on",
  "httpht": {"enable": true},
  "reverse": ":8080",
  "outbound": "direct",
  "api": {"listen": "127.0.0.1:9091", "secret": "a-long-random-string"},
  "padding-rate": 0.1,
  "log": "info"
}
```

alice's client, with every field. It is a proxy on `listen` and exposes
three services of its network; `httpht.host` is used only with
`httpht.enable`. Fields at their default can be left out.

```json
{
  "server": "203.0.113.7:443",
  "server-key": "6HUq25Bx-Rm0n-ZkunAYYRm7zsz8N1sXmqxxcMwCexI",
  "private-key": "5sGfww_peZlbRXrdQEgz4fOdA1yM6aS65Jcm9mGjA0o",
  "listen": "127.0.0.1:1080",
  "udp": "on",
  "httpht": {"enable": false, "host": "http://203.0.113.7:443"},
  "conns": 2,
  "mode": "pac",
  "rules": [
    "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/direct.txt",
    "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/cncidr.txt",
    "_DOMAIN-SUFFIX,github.com",
    "!DOMAIN-KEYWORD,telemetry"
  ],
  "dns": ["https://223.5.5.5/dns-query", "https://1.1.1.1/dns-query"],
  "expose": {"/music": "192.168.1.10:4533", "/luci": "http://192.168.1.1/", "ssh": "192.168.1.1:22"},
  "api": {"listen": "127.0.0.1:9090", "secret": "a-long-random-string", "ui": "/usr/local/share/zashboard"},
  "padding-rate": 0.1,
  "low-entropy": false,
  "log": "info"
}
```

The keys in the examples are **for demonstration only**: make your own
with `tsudoku keygen`, and a long random `api.secret`.

## Fallback

Every connection that fails the handshake (a scanner, a replay, a
browser) is relayed raw to the fallback, together with the bytes it has
sent. A probe therefore only ever sees the fallback: its certificate, its
pages, its banner, its timing, its fingerprint.

The fallback is `host:port` or an `http://` or `https://` URL (the same as
`host:80` or `host:443`). A probe that sends nothing, waiting for the
server to speak first, is handed over after 1 s, so it hears the
fallback's greeting. With httpht on, HTTP requests that are not httpht's
are passed to the fallback one by one, as by a reverse proxy.

A server whose fallback is another tsudoku server implements proxy
chaining:

```
client ──► A ──fallback──► B ──► internet
```

- The client's traffic leaves from B, and counts toward its quotas at B
  only. Users of A, on the same port, leave from A.
- Native UDP does not pass a fallback: with `udp` `on` the client's UDP
  fails, with `force` everything does. With `off`, UDP goes over the TCP
  session. A server with `udp` `force` has no fallback at all.
- httpht passes if both A and B have it on: A hands the requests that are
  not its own to B.
- A probe of A ends at B's fallback.

## Outbound

By default the server connects to targets itself. With `outbound` set to
a SOCKS5 server, every user's TCP connections and UDP associations go
through it instead, such as a sing-box `socks` inbound on the same
machine that sends AI and streaming services out one way and the rest
another:

```json
"outbound": "socks5://127.0.0.1:1080"
```

- Names are passed on as names, not resolved, so the SOCKS5 server's
  domain rules match them directly.
- UDP goes through it too, by UDP ASSOCIATE, so QUIC and HTTP/3 leave
  the same way as TCP. The SOCKS5 server must support UDP.
- A username and password in the URL are sent as RFC 1929 asks.
- If the SOCKS5 server cannot be reached or refuses, the connection
  fails; nothing goes out directly instead.
- The fallback and the reverse port do not use it.

A sing-box configuration for it, which sends OpenAI and Netflix through
another proxy and everything else direct:

```json
{
  "inbounds": [
    {"type": "socks", "listen": "127.0.0.1", "listen_port": 1080}
  ],
  "outbounds": [
    {"type": "direct", "tag": "direct"},
    {"type": "socks", "tag": "unlock", "server": "198.51.100.9", "server_port": 1080}
  ],
  "route": {
    "rule_set": [
      {"tag": "geosite-openai", "type": "remote", "format": "binary", "url": "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set/geosite-openai.srs"},
      {"tag": "geosite-netflix", "type": "remote", "format": "binary", "url": "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set/geosite-netflix.srs"}
    ],
    "rules": [
      {"rule_set": ["geosite-openai", "geosite-netflix"], "outbound": "unlock"}
    ],
    "final": "direct"
  }
}
```

## httpht

`httpht.host` is a URL; `https` turns TLS on. Its host is the TLS server
name and the `Host` header, and its path is a prefix of your choice.
`server`, if given, is the address actually dialed, such as a preferred
IP address of a CDN; otherwise it is the URL's host. Over httpht, UDP
goes over the session as well, and `udp` only chooses the HTTP version:
`force` takes HTTP/3, and needs an `https` URL; otherwise HTTP/1.1 or
HTTP/2.

## Routing

`mode` picks where targets go:

- `pac`: by `rules`; what no rule matches goes through the server.
- `global`: everything through the server, or where the API's `GLOBAL`
  selector points.
- `direct`: everything direct.

Whatever the mode, ads and trackers are rejected
([AWAvenue](https://github.com/TG-Twilight/AWAvenue-Ads-Rule)), and
local targets are reached directly: loopback, private (such as
`192.168.0.0/16`), link-local and shared (`100.64.0.0/10`, as Tailscale
uses) addresses, and names of no dot or under `.local`, `.localhost`,
`.lan`, `.internal` or `.home.arpa`. In `global` and `direct` mode, only
`!` rules are kept. The API can switch the mode while the client runs;
lists that only `pac` uses are downloaded once it is first chosen.

Each entry of `rules` is a rule list URL or a single rule, with a prefix
for what it does:

| prefix | action |
|---|---|
| none | direct |
| `_` | through the server |
| `!` | reject |

`!` wins over `_`, which wins over direct. A list or single rule can be
in any common text form, mixed freely:

```
DOMAIN,example.com            Clash classical, plain or as a YAML payload;
DOMAIN-SUFFIX,example.com     options such as no-resolve, and other types,
DOMAIN-KEYWORD,example        are ignored
IP-CIDR,192.0.2.0/24
IP-CIDR6,2001:db8::/32
+.example.com                 a domain and its subdomains (also .example.com)
example.com                   that domain only
192.0.2.0/24                  a network, or an address
```

Without `rules`, `pac` mode sends mainland China direct, by
[Loyalsoldier's lists](https://github.com/Loyalsoldier/clash-rules):
`direct.txt`, the sites of v2fly's lists and the domains served by name
servers in China (dnsmasq-china-list), and `cncidr.txt`, the networks.
Given `rules` replace these lists, so another region uses its own:

```json
"rules": [
  "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/direct.txt",
  "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/cncidr.txt",
  "IP-CIDR,38.59.242.52/32,no-resolve",
  "_DOMAIN-SUFFIX,github.com",
  "!DOMAIN-KEYWORD,telemetry"
]
```

Rules never resolve a name: domain rules match targets given by name, IP
rules targets given by address.

**Lists.** At start the lists are loaded from the cache, then downloaded
in the background, and again every day (after 5 minutes when that fails).
They are fetched directly and, failing that, through the server. Lists on
`cdn.jsdelivr.net` are fetched from mirrors that also answer well from
mainland China (testingcf, gcore, jsdmirror, …), raced, and from
`raw.githubusercontent.com` for those on GitHub. The cache, in
`tsudoku/rules` under the user cache directory, keeps up to 32 MiB; the
least recently used are cleaned up.

## DNS

A target the server reaches is sent by name, unresolved, so the server's
resolver answers it, out of reach of local DNS tampering. Only targets
reached directly are resolved locally, over DNS over HTTPS. So with
`pac`, the rules that send a region's sites direct also decide that only
those names are resolved locally: in China the China lists, elsewhere the
lists you give.

The default DoH servers are AliDNS (223.5.5.5), DNSPod (1.12.12.12),
Cloudflare (1.1.1.1) and Google (8.8.8.8). They are addressed by IP, so
reaching them resolves nothing in the clear, and their certificates are
checked. Queries are padded and raced over the servers, the last to
answer going first, so the nearest reachable server ends up answering
wherever you are. Only IPv4 addresses are asked for, so that a network
that routes IPv6 badly does not slow each connection. Answers are cached
by TTL. If all servers fail, the
system resolver is used. Set `dns` to use other servers, preferably by IP:

```json
"dns": ["https://1.1.1.1/dns-query", "https://8.8.4.4/dns-query"]
```

## Reverse proxy

A client can expose services of its own network, such as a home's, on
one port of the server, the reverse port, where anyone reaches them at
the server's address, without a port opened at home. The home client
connects to the server as any client does, over tsudoku; visitors speak
the services' own protocols, HTTP, SSH or Minecraft, and the server
carries each of their connections to the home client over that session.

```
browser, ssh, Minecraft ──► 203.0.113.7:8080 ══ tsudoku ══ home client ──► 192.168.1.1:80
```

The server's `reverse` opens the port, and each user's `expose` lists
the names it may take; the home client's `expose` maps names to
services. The server tells the protocols apart by their first bytes. A
name is one of:

| name | takes |
|---|---|
| `/music` | HTTP requests under the path `/music` |
| `/` | any other HTTP request |
| `ssh` | SSH connections |
| `minecraft` | Minecraft connections (Java edition) |
| `music.example.com` | HTTP requests for that host, given a domain |
| `music.example.com/app` | HTTP requests for that host under the path `/app` |

HTTP is routed request by request, so one connection can reach several
services: to the longest matching host and path, then host, then path
alone, then `/`. Paths match at `/` boundaries: `/music` takes
`/music/x` but not `/musicbox`. Requests carry `X-Forwarded-For` with
the visitor's address. A request for no exposed name gets `404`, and
another protocol is closed.

- The reverse port is plain HTTP: no TLS, so what visitors send to HTTP
  services, passwords included, crosses the internet in the clear. SSH is
  encrypted by itself.
- SSH and Minecraft name no service, so a server has one `ssh` and one
  `minecraft`.
- Minecraft is the Java edition, over TCP. Bedrock, over UDP, is not
  supported yet.
- The home client needs no `listen`: with `expose` and no `listen` it is
  not a proxy. Give it a `listen` to have both.
- The home client keeps a session for its names over TCP, or httpht if
  enabled, and reconnects 1 s after it drops, waiting twice as long after
  each failure, up to 1 min. If two clients expose the same name, the
  latest wins.
- The home client connects only to the addresses in its `expose`; the
  server cannot reach anything else in its network.
- Traffic through the reverse port counts toward the user's bandwidth and
  data.

### Mounting

A service under a path that can be told its path, as Navidrome by
`ND_BASEURL`, is given as `host:port`. One that cannot be, such as LuCI,
is given as a URL, and the home client mounts it:

```json
"expose": {"/luci": "http://192.168.1.1/", "/nas": "https://192.168.1.2:5001/"}
```

A mounted service gets its requests with the name's path replaced by the
URL's, `/luci/cgi-bin/luci` as `/cgi-bin/luci`, and with
`X-Forwarded-Prefix: /luci`; its redirects and cookies get the name's
path back. Pages are not rewritten, so a page of LuCI under `/luci`
still asks for `/luci-static/…` and `/cgi-bin/…`. The server takes such a
request, one that no name but `/` or a host would take, to the name of
the page it comes from, by its `Referer`, and redirects a page so
reached, with `307`, back under the name. A WebSocket has no `Referer`:
it goes to the name last opened in that browser, kept in a cookie,
`tsudoku-mount`.

Its limits:

- Pages of two mounted services open in one browser at once can mix up
  their WebSockets, and the requests of a page that sends no `Referer`:
  those go to the service opened last. Reloading the page sets it right.
  A service on a domain of its own has none of this.
- A page that changes its address by script, as by `history.pushState`,
  to a path outside the name, falls to `/` when reloaded.
- The certificate of an `https://` service is not verified, as that of
  a home device is mostly its own. A service that redirects `http://` to
  `https://` must be given as `https://`; the home client warns of it.
- The URL's path does not confine: requests taken by `Referer` reach the
  service as they are.

## Links

A client configuration can also be a short link:

```
sudoku://SERVER-KEY:PRIVATE-KEY@203.0.113.7:443?mode=global&udp=off#name
```

The server key and private key are the user and password, the server is
the host, and every other field that differs from its default is a query
parameter of the same name, its value JSON or, for strings, the bare
string. The scheme tsudoku:// is read the same as sudoku://.
`tsudoku link -c client.json` prints a configuration's link, and
`tsudoku -link 'sudoku://…'` runs it.

## APIs

With `api.listen`, a client serves the HTTP API of mihomo (Clash.Meta),
as far as tsudoku has its concepts, and a server a read-only API of its
users. Both are documented in
[getting started](getting-started.md#api-reference).

- The client's API lists and closes connections, streams traffic, memory
  and the log, lists the rules and lists, downloads a list again, tests
  delays, flushes the DNS cache, and switches the mode, the log level and
  where global mode goes. The server, `DIRECT` and `REJECT` are its
  proxies, and `GLOBAL` the selector of global mode; mihomo's `rule` mode
  is `pac`. What it changes is not saved.
- The server's API reports, for each user, the configured limits, the
  month's usage, the bytes and speed each way, the open sessions and the
  names exposed now, and streams the total traffic.
- Given a secret, every request carries it as a bearer token, a WebSocket
  optionally as `?token=`. Any origin may call the API, so without a
  secret whatever reaches its address may use it, a web page in a browser
  there too: the client's API shows every target the client reaches and
  can switch the mode. Set one unless only you can reach the address.
- Byte counts of the client are what applications send and receive; of
  the server, bytes on the wire, as the quotas count them. The client
  tracks connections only while `api` is on.
