![tsudoku: every byte, a puzzle](assets/logo.png)

<p align="center"><a href="README.zh_CN.md">中文</a> · <a href="docs/getting-started.md">Getting started</a> · <a href="docs/protocol.md">Protocol</a></p>

tsudoku is a proxy whose traffic is sudoku puzzles: every byte on the wire
is a hint of a 4×4 sudoku, ASCII during the handshake and packed symbols
after it, with padding at random places. The handshake is authenticated,
replay-protected, forward secret and 0-RTT. A server that cannot verify a
connection never answers it: the connection goes to a fallback service of
your choice. One port serves TCP, native UDP (QUIC inside sudoku
datagrams) and httpht (sessions over HTTP requests, for CDNs).

The tsu is ツー (tsū), English "two" as Japanese says it: tsudoku is
sudoku, version two.

To install and set up a server and its clients, see
[docs/getting-started.md](docs/getting-started.md), which also documents
the APIs. The protocol is specified in [docs/protocol.md](docs/protocol.md).

## Features

- Every byte on the wire is a hint of a 4×4 sudoku: printable ASCII during
  the handshake, 10-bit symbols after it. Padding is inserted at random
  positions; no field, length included, has a fixed value.
- The handshake is X25519 in the manner of Noise: mutually authenticated,
  forward secret, replay-protected (a 2-minute window and a replay cache)
  and 0-RTT, the first request being sent with the hello. Fields and
  lengths are masked.
- The server does not answer a connection it cannot verify, nor one that
  waits for the server to send first; it relays it to a configured fallback
  service.
- One port serves TCP; native UDP, as QUIC streams inside sudoku
  datagrams, with BBR congestion control, which carries UDP and, if the
  client chooses, TCP; and httpht, which carries sessions in HTTP requests
  and can pass through a CDN.
- Tables are derived per session and per direction. The two directions
  never use the same template, and the template changes every 16384
  symbols.
- tsumux multiplexes streams over one session. An idle session sends
  nothing.
- Users have one credential each, with an optional bandwidth limit and
  monthly data quota. The server stores only credentials, which cannot be
  used to act as a user.
- The client routes in `pac`, `global` or `direct` mode, with the China
  lists by default and DNS over HTTPS for direct traffic. Configurations
  can be shared as links.
- The client serves mihomo's API, so its dashboards (zashboard,
  metacubexd, Yacd-meta) show and control it; the server serves a
  read-only API of its users' usage and speed.
- Pure Go, a single binary. Dependencies: sagernet/quic-go, BBR from
  sing-quic, and x/net.

## How it works

Let $C = \lbrace 0, \dots, 15 \rbrace$ be the cells, cell $i$ in row $\lfloor i/4 \rfloor$ and column $i \bmod 4$, and $V = \lbrace 0, 1, 2, 3 \rbrace$ the values.
A grid is a map $g\colon C \to V$ that is a bijection on every row, column and 2×2 box; $\mathcal G$ is the set of grids.
For $T \subseteq C$, the projection $\pi_T\colon \mathcal G \to V^T$ restricts a grid to $T$.
Each claim below can be checked by enumerating $\mathcal G$.

**Proposition 1.** $\lvert \mathcal G \rvert = 288 = 4! \cdot 12$.

The permutations $S_4$ of the values act freely on $\mathcal G$, with 12
orbits. As $288 > 256$, there are injections
$\sigma\colon \lbrace 0, \dots, 255 \rbrace \to \mathcal G$, each leaving 32 grids
spare: $288!/32! \approx 10^{549.4}$ of them. tsudoku's table is one, derived
from a session key by HMAC-SHA256, so at most $2^{256}$ tables can occur.

**Proposition 2.** Call $T$ universal if $\pi_T$ is injective. A universal
set has at least 5 cells, and exactly 32 have 5.

- For $\lvert T \rvert = 4$, $\lvert V^T \rvert = 4^4 = 256 < 288$, so by pigeonhole
  no $\pi_T$ is injective; enumeration shows $\lvert \pi_T(\mathcal G) \rvert \le 148$.
- For $\lvert T \rvert = 5$, exactly 32 of the $\binom{16}{5} = 4368$ sets are
  universal: the *templates*. Each is 3 cells of one box and 2 on a
  diagonal of the opposite box, $4 \cdot \binom{4}{3} \cdot 2 = 32$, as in
  the logo.

This is not the least number of clues: 4 hints pin down any one grid (4 is
the minimum for 4×4 sudoku), but where those 4 lie depends on the grid. A
code needs cells fixed across all grids, so that the receiver knows which
cell each hint fills, and that takes 5.

```
     grid               template            on the wire

  1 2 │ 3 4           1 2 │ · ·
  3 4 │ 1 2           3 · │ · ·           1 2 3 4 1
  ────┼────    ──►    ────┼────    ──►    5 hints of 2 bits:
  2 1 │ 4 3           · · │ 4 ·           one 10-bit symbol
  4 3 │ 2 1           · · │ · 1
```

**Proposition 3.** A byte costs 10 bits, the least for hints in fixed cells.

For a template $c_0 < \dots < c_4$, the symbol of $g$ is
$\sum_j g(c_j)\, 4^j \in \lbrace 0, \dots, 1023 \rbrace$: five hints of 2 bits. The
rate is $8/10$, four symbols packing into 5 bytes. By proposition 2, a
code that writes hints in fixed cells needs 5 of them, 10 bits. Decoding
solves nothing: $\pi_T \circ \sigma$ is injective, and the receiver looks up
its inverse.

**Proposition 4.** Under any template, 768 of the 1024 symbols carry no
byte, and are padding.

$\pi_T(\mathcal G)$ has 288 values, 256 of them in the image of
$\pi_T \circ \sigma$; the rest are the 736 values no grid projects to and the
projections of the 32 spare grids. Padding is drawn uniformly from these
768 and put in at random, at a rate $r$, so that data is about
$0.8/(1+r)$ of the bits on the wire.

**The tables change with key, direction and time.** Each session has a
$\sigma$ for each direction. Symbols fall into epochs of 16384, and each
epoch draws a pair of templates $(t_\uparrow, t_\downarrow)$ from the key
stream, $t_\uparrow \ne t_\downarrow$: one of $32 \cdot 31 = 992$. In a
datagram, the first symbol is a selector $s \in \lbrace 0, \dots, 255 \rbrace$ that
the sender picks at random, and the rest use template $\mathrm{sel}[s]$, so
that each datagram decodes on its own.

**The handshake is text.** There each hint names its cell: value $v$ in
cell $c$ is the byte `0x40 | v<<4 | c`, a letter or one of
``@[\]^_`{|}~``, padding being a space, a digit or other punctuation. As
the cells may then vary with the grid, four hints suffice, whose values
occur together in the byte's grid alone. A hello thus reads as a line of
jumbled text.

## Keys

`tsudoku keygen` makes a key pair and the credential of its private key:
the server's private key goes in `server.json` and its public key in
every client; each user's private key goes in that user's client, and
its credential in the server's `users`. The two ends authenticate each
other with public keys only, so no secret is shared:

- A client knows the server's public key. Only the holder of the server's
  private key can read its hello and answer it, so a client never talks
  to an impostor. The server's private key stays in `server.json`; if it
  leaks, make a new one and give clients the new `server-key`.
- The server knows each user's credential: the user's public key and UID
  (the first 8 bytes of SHA-256 of the private key). The UID, masked in the
  hello, tells the server whose key to check, and only that user's private
  key passes. A credential cannot be used to connect, so `server.json`
  holds nothing that lets anyone act as a user.
- A user's private key stays with that user. If it leaks, block the user
  or replace its credential; no other user is affected.

## Configuration

`tsudoku -c FILE` runs a server or a client, by the file: one with
`server-key` is a client's. Every field is listed below, and shown in
the complete examples at the end of this section;
[getting started](docs/getting-started.md) builds smaller ones step by
step.

### Server

| field | default | |
|---|---|---|
| `listen` | | TCP and UDP address |
| `private-key` | | server private key |
| `users` | | users, see Users |
| `fallback` | required | where connections that fail the handshake go; see Fallback |
| `udp` | `on` | `on`: serve native UDP on the same port; `off`: TCP only |
| `httpht.enable` | `false` | serve httpht on the same port |
| `reverse` | | TCP address of the reverse port, such as `:8080`; see Reverse proxy |
| `api` | | the users API; see API |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]` |
| `log` | `info` | `error`, `warn`, `info` or `debug` |

### Users

| field | default | |
|---|---|---|
| `key` | | the user's credential |
| `alias` | the UID in hex | the user's name in logs |
| `bandwidth` | unlimited | `[down, up]` in Mbit/s of payload; `0`: unlimited |
| `data` | unlimited | GB (10⁹ bytes) on the wire a month, both ways |
| `blocked` | `false` | refuse the user |
| `expose` | none | names the user may expose on the reverse port; `"*"`: any |

All of a user's sessions, TCP, httpht and native UDP, share their
bandwidth and data. The handshake of a blocked user, or of one whose data
is used up, goes to the fallback, as an unknown user's does, and once the
data is used up the user's sessions end. Data quotas are by calendar
month, in the server's local time. The usage is kept next to the
configuration, `server.json` in `server.usage.json`, by user key, so a new
alias keeps it and a new key starts afresh; it is saved every minute and
on exit. Users are read on start.

### Client

| field | default | |
|---|---|---|
| `server` | | server `host:port`, or the address to dial for `httpht.host` |
| `server-key` | | server public key; makes the configuration a client's |
| `private-key` | | user private key |
| `listen` | `127.0.0.1:1080`; none with `expose` | SOCKS5 (TCP and UDP) and HTTP proxy, one port |
| `udp` | `on` | `on`: UDP over native UDP; `off`: over the TCP session; `force`: TCP too over native UDP, without falling back; with httpht, HTTP/3 |
| `httpht.enable` | `false` | connect over httpht |
| `httpht.host` | `http://server` | httpht URL prefix; see httpht |
| `conns` | `2` | sessions in the pool |
| `mode` | `pac` | `pac`, `global` or `direct`; see Routing |
| `rules` | China lists | see Routing |
| `dns` | see DNS | DNS over HTTPS servers |
| `expose` | | services to expose, `{"name": "host:port"}`; see Reverse proxy |
| `api` | | the dashboard API; see API |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]` |
| `log` | `info` | `error`, `warn`, `info` or `debug` |

### API

| field | default | |
|---|---|---|
| `api.listen` | none | TCP address of the API, such as `127.0.0.1:9090` |
| `api.secret` | required with `listen` | the bearer token every request carries |
| `api.ui` | none | client only: a dashboard's directory, served at `/ui/` |

`api` is not part of a link.

### Complete examples

A server, with every field: alice is limited to 100 Mbit/s down and
20 up and 500 GB a month, and may expose `/music` and `ssh` on the
reverse port; bob is blocked.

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
      "expose": ["/music", "ssh"]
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
  "api": {"listen": "127.0.0.1:9091", "secret": "a-long-random-string"},
  "padding-rate": 0.1,
  "log": "info"
}
```

alice's client, with every field. It is a proxy on `listen` and exposes
two services of its network; `httpht.host` is used only with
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
  "expose": {"/music": "192.168.1.10:4533", "ssh": "192.168.1.1:22"},
  "api": {"listen": "127.0.0.1:9090", "secret": "a-long-random-string", "ui": "/usr/local/share/zashboard"},
  "padding-rate": 0.1,
  "log": "info"
}
```

The keys are examples: make your own with `tsudoku keygen`, and a long
random `api.secret`.

## Fallback

Every connection that fails the handshake (a scanner, a replay, a
browser) is relayed raw to the fallback, together with the bytes it has
sent. A probe therefore only ever sees the fallback: its certificate, its
pages, its banner, its timing. There is no silent mode: a server that went
quiet, or answered in its own way, would look the same as every other
tsudoku server.

The fallback is `host:port` or an `http://` or `https://` URL (the same as
`host:80` or `host:443`). A probe that sends nothing, waiting for the
server to speak first, is handed over after 1 s, so it hears the
fallback's greeting. With httpht on, HTTP requests that are not httpht's
are passed to the fallback one by one, as by a reverse proxy.

A server whose fallback is another tsudoku server relays that server's
clients to it, since their handshakes are ones it cannot verify. It needs
none of their keys and reads none of their traffic:

```
client ──► A ──fallback──► B ──► internet
```

- The client's traffic leaves from B, and counts toward its quotas at B
  only. Users of A, on the same port, leave from A.
- Native UDP does not pass a fallback: with `udp` `on` the client's UDP
  fails, with `force` everything does. With `off`, UDP goes over the TCP
  session.
- httpht passes if both A and B have it on: A hands the requests that are
  not its own to B.
- A probe of A ends at B's fallback.

## httpht

`httpht.host` is a URL; `https` turns TLS on. Its host is the TLS server
name and the `Host` header, and its path is a prefix of your choice.
`server`, if given, is the address actually dialed, such as a preferred
IP address of a CDN; otherwise it is the URL's host. Over httpht, UDP
goes over the session as well, and `udp` only chooses the HTTP version:
`force` takes HTTP/3, with a QUIC handshake shaped like Chrome's, and
needs an `https` URL; otherwise HTTP/1.1 or HTTP/2. A CDN in between must
stream responses rather than buffer them.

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
`tsudoku/rules` under the user cache directory, keeps up to 32 MiB, the
least recently used lists going first.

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
`/music/x` but not `/musicbox`. A service under a path must be told its
path, as Navidrome by `ND_BASEURL`; one that cannot be, such as LuCI,
takes `/`, or a domain of its own. Requests carry `X-Forwarded-For` with
the visitor's address. A request for no exposed name gets `404`, and
another protocol is closed.

- The reverse port is plain HTTP: no TLS, so what visitors send to HTTP
  services, passwords included, crosses the internet in the clear. SSH is
  encrypted by itself.
- SSH and Minecraft name no service, so a server has one `ssh` and one
  `minecraft`.
- Minecraft is the Java edition, over TCP. Bedrock, over UDP, is not
  supported.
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

## Links

A client configuration is also a link:

```
tsudoku://SERVER-KEY:PRIVATE-KEY@203.0.113.7:443?mode=global&udp=off#name
```

The server key and private key are the user and password, the server is
the host, and every other field that differs from its default is a query
parameter of the same name, its value JSON or, for strings, the bare
string. `tsudoku link -c client.json` prints a configuration's link, and
`tsudoku -link 'tsudoku://…'` runs it.

## APIs

With `api.listen`, a client serves the HTTP API of mihomo (Clash.Meta),
as far as tsudoku has its concepts, and a server a read-only API of its
users. Both are documented in
[getting started](docs/getting-started.md#api-reference).

- The client's API lists and closes connections, streams traffic, memory
  and the log, lists the rules and lists, downloads a list again, tests
  delays, flushes the DNS cache, and switches the mode, the log level and
  where global mode goes. The server, `DIRECT` and `REJECT` are its
  proxies, and `GLOBAL` the selector of global mode; mihomo's `rule` mode
  is `pac`. What it changes is not saved.
- The server's API reports, for each user, the configured limits, the
  month's usage, the bytes and speed each way, the open sessions and the
  names exposed now, and streams the total traffic.
- Every request carries the secret as a bearer token, a WebSocket
  optionally as `?token=`. The secret is required, as the client's API
  shows every target the client reaches; any origin may call the API with
  it.
- Byte counts of the client are what applications send and receive; of
  the server, bytes on the wire, as the quotas count them. The client
  tracks connections only while `api` is on.

## License

Copyright (C) 2026 saba

tsudoku is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option)
any later version. See [LICENSE](LICENSE).
