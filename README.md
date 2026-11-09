![tsudoku: every byte, a puzzle](assets/logo.png)

<p align="center"><a href="README.zh_CN.md">中文</a> · <a href="docs/protocol.md">Protocol</a></p>

tsudoku is a proxy whose traffic is sudoku puzzles: every byte on the wire
is a hint of a 4×4 sudoku, ASCII during the handshake and packed symbols
after it, with padding at random places. The handshake is authenticated,
replay-protected, forward secret and 0-RTT. A server that cannot verify a
connection never answers it: the connection goes to a fallback service of
your choice. One port serves TCP, native UDP (QUIC inside sudoku
datagrams) and httpht (sessions over HTTP requests, for CDNs).

The tsu is ツー (tsū), English "two" as Japanese says it: tsudoku is
sudoku, version two.

The protocol is specified in [docs/protocol.md](docs/protocol.md).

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


## Build

```sh
make                       # or go build ./cmd/tsudoku; Go 1.26 or later
./tsudoku keygen
```

`make release` builds for Linux, macOS and Windows, amd64 and arm64, into
`dist/`; `make test` runs the tests. For a server in Docker, see
[Docker](#docker).

`keygen` prints a key pair and its credential. Run it once for the server
and once per user:

```
private-key: …   the server's, or the user's
public-key:  …   the server's goes into clients as server-key
credential:  …   the user's goes into the server's users
```

## Server

```json
{
  "listen": ":443",
  "private-key": "SERVER-PRIVATE-KEY",
  "users": [
    {"alias": "alice", "key": "USER-CREDENTIAL", "bandwidth": [100, 20], "data": 500},
    {"alias": "bob", "key": "USER-CREDENTIAL", "blocked": true}
  ],
  "fallback": "www.example.com:443",
  "httpht": {"enable": true}
}
```

| field | default | |
|---|---|---|
| `listen` | | TCP and UDP address |
| `private-key` | | server private key |
| `users` | | users, see Users |
| `fallback` | required | where connections that fail the handshake go |
| `udp` | `on` | `on`: serve native UDP on the same port; `off`: TCP only |
| `httpht.enable` | `false` | serve httpht on the same port |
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

All of a user's sessions, TCP, httpht and native UDP, share their
bandwidth and data. The handshake of a blocked user, or of one whose data
is used up, goes to the fallback, as an unknown user's does, and once the
data is used up the user's sessions end. Data quotas are by calendar
month, in the server's local time. The usage is kept next to the
configuration, `server.json` in `server.usage.json`, by user key, so a new
alias keeps it and a new key starts afresh; it is saved every minute and
on exit.

### Fallback

Every connection that fails the handshake (a scanner, a replay, a
browser) is relayed raw to the fallback, together with the bytes it has
sent. A probe therefore only ever sees the fallback: its certificate, its
pages, its banner, its timing. There is no silent mode: a server that went
quiet, or answered in its own way, would look the same as every other
tsudoku server.

The fallback is `host:port` or an `http://` or `https://` URL (the same as
`host:80` or `host:443`):

| `fallback` | the port looks like |
|---|---|
| `www.example.com:443` or `https://www.example.com` | that website, TLS and all |
| `127.0.0.1:8080` | a local web server |
| `127.0.0.1:22` | port forwarding: SSH |
| `203.0.113.7:443` | a chain: the next proxy, which answers probes itself |

A probe that sends nothing, waiting for the server to speak first, is
handed over after 1 s, so it hears the fallback's greeting. With httpht
on, HTTP requests that are not httpht's are passed to the fallback one by
one, as by a reverse proxy.

## Client

```json
{
  "listen": "127.0.0.1:1080",
  "server": "example.com:443",
  "server-key": "SERVER-PUBLIC-KEY",
  "private-key": "USER-PRIVATE-KEY"
}
```

| field | default | |
|---|---|---|
| `server` | | server `host:port`, or the address to dial for `httpht.host` |
| `server-key` | | server public key; makes the configuration a client's |
| `private-key` | | user private key |
| `listen` | `127.0.0.1:1080` | SOCKS5 (TCP and UDP) and HTTP proxy, one port |
| `udp` | `on` | `on`: UDP over native UDP; `off`: over the TCP session; `force`: TCP too over native UDP, without falling back; with httpht, HTTP/3 |
| `httpht.enable` | `false` | connect over httpht |
| `httpht.host` | `http://server` | httpht URL prefix |
| `conns` | `2` | sessions in the pool |
| `mode` | `pac` | `pac`, `global` or `direct` |
| `rules` | China lists | see Routing |
| `dns` | see DNS | DNS over HTTPS servers |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]` |
| `log` | `info` | `error`, `warn`, `info` or `debug` |

### httpht and CDNs

```json
{
  "httpht": {"enable": true, "host": "https://cdn.example.com:443/any/prefix"},
  "server": "104.16.1.1:443",
  "server-key": "…",
  "private-key": "…"
}
```

`host` is a URL; `https` turns TLS on. Its host is the TLS server name and
the `Host` header, and its path is a prefix of your choice. `server`, if
given, is the address actually dialed, such as a preferred IP address of
the CDN; otherwise it is the URL's host. Over httpht, UDP goes over the
session as well, and `udp` only chooses the HTTP version: `force` takes
HTTP/3, with a QUIC handshake shaped like Chrome's, and needs an `https`
URL; otherwise HTTP/1.1 or HTTP/2. The CDN must stream responses rather
than buffer them.

### Routing

`mode` picks where targets go:

- `pac`: by `rules`; what no rule matches goes through the server.
- `global`: everything through the server.
- `direct`: everything direct.

Whatever the mode, ads and trackers are rejected
([AWAvenue](https://github.com/TG-Twilight/AWAvenue-Ads-Rule)), and
local targets are reached directly: loopback, private (such as
`192.168.0.0/16`), link-local and shared (`100.64.0.0/10`, as Tailscale
uses) addresses, and names of no dot or under `.local`, `.localhost`,
`.lan`, `.internal` or `.home.arpa`. In `global` and `direct` mode, only
`!` rules are kept.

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

### DNS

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

## Links

A client configuration is also a link:

```
tsudoku://SERVER-KEY:PRIVATE-KEY@example.com:443?mode=global&udp=off#name
```

The server key and private key are the user and password, the server is
the host, and every other field that differs from its default is a query
parameter of the same name, its value JSON or, for strings, the bare
string.

```sh
./tsudoku -c server.json          # run a server, or a client
./tsudoku link -c client.json     # print a client's link
./tsudoku -link 'tsudoku://…'     # run the client of a link
```

## Docker

The image runs a server. On its first start it writes its configuration
from the environment, then, on every start, prints a link per user:

```sh
docker build -t tsudoku .         # or make docker
docker run -d --name tsudoku --restart unless-stopped --network host \
  -v tsudoku:/etc/tsudoku \
  -e TSUDOKU_FALLBACK=www.example.com:443 \
  -e TSUDOKU_HOST=example.com \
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

## License

Copyright (C) 2026 saba

tsudoku is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option)
any later version. See [LICENSE](LICENSE).
