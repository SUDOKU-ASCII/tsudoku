![tsudoku: every byte, a puzzle](assets/logo.png)

<p align="center"><a href="README.zh_CN.md">中文</a> · <a href="docs/protocol.md">Protocol</a></p>

tsudoku is a proxy whose traffic is sudoku puzzles: every byte on the wire
is a hint of a 4×4 sudoku, ASCII during the handshake and packed symbols
after it, with padding at random places. The handshake is authenticated,
replay-protected, forward secret and 0-RTT. A server that cannot verify a
connection never answers it: the connection goes to a fallback service of
your choice. One port serves TCP, native UDP (QUIC inside sudoku
datagrams) and httpht (sessions over HTTP requests, for CDNs).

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
  datagrams, with BBR congestion control; and httpht, which carries
  sessions in HTTP requests and can pass through a CDN.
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

A 4×4 sudoku has four rows, four columns and four 2×2 boxes, each holding
1, 2, 3 and 4 once. tsudoku rests on four facts about it, each one a
computer checks in a moment.

**1. There are 288 solved grids.** A byte has 256 values, so every byte
can have a grid of its own, with 32 grids to spare. Which byte gets which
grid is a table that each session draws from its keys.

**2. Five hints pin a grid down; four never do.** A puzzle is a grid with
most cells blank, and the cells left, the hints, are enough when the grid
is the only solution. Four cells can show at most 4⁴ = 256 combinations,
fewer than 288 grids, so whichever four cells you pick, some grids look
alike through them (at best 148 can be told apart). Five can do it: of the
4368 ways to pick 5 cells of 16, exactly 32, the *templates*, tell all 288
grids apart. Each is 3 cells of one box and 2 on a diagonal of the
opposite box, as in the logo:

```
     grid               template            on the wire

  1 2 │ 3 4           1 2 │ · ·
  3 4 │ 1 2           3 · │ · ·           1 2 3 4 1
  ────┼────    ──►    ────┼────    ──►    5 hints of 2 bits:
  2 1 │ 4 3           · · │ 4 ·           one 10-bit symbol
  4 3 │ 2 1           · · │ · 1
```

**3. A byte costs 10 bits.** A hint is one of four values, 2 bits, so a
byte becomes five hints, 10 bits: 1.25 times the data, four symbols packed
in 5 bytes. The receiver looks the symbol up in a table rather than solve
anything. No literal hints can cost less: the rules of sudoku rule out
most combinations of values, and what they rule out is redundancy.

**4. Three values in four are padding.** Of the 1024 values of 10
bits, a template turns only 288 into grids, and only 256 into bytes. The
other 768 mean nothing: padding is any of them, put anywhere, and the
receiver skips it.

**The handshake is text.** There each hint is a character,
`0x40 | value<<4 | cell`: a letter or one of ``@[\]^_`{|}~``, padding being
a space, a digit or other punctuation. A byte is four hints that occur
together in its grid alone, so a hello reads as a line of jumbled text.

**The keys pick the tables:** which grid each byte gets, which template
each stretch of symbols uses. They change with every session and
direction.

**This is no cipher.** However secret, a table that swaps each byte for a
grid is a substitution, and enough known plaintext gives it away. tsudoku
makes traffic look like puzzles; secrecy is up to TLS to the target. See
[Security](#security).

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
| `udp` | `true` | serve native UDP on the same port |
| `httpht.enable` | `false` | serve httpht on the same port |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]` |
| `log` | `info` | `error`, `warn`, `info` or `debug`, see Logs |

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
| `udp` | `true` | native UDP; `false`: UDP over the TCP session |
| `httpht.enable` | `false` | connect over httpht |
| `httpht.host` | `http://server` | httpht URL prefix |
| `conns` | `2` | sessions in the pool |
| `mode` | `pac` | `pac`, `global` or `direct` |
| `rules` | China lists | see Routing |
| `dns` | see DNS | DNS over HTTPS servers |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]` |
| `log` | `info` | `error`, `warn`, `info` or `debug`, see Logs |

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
session as well. The CDN must stream responses rather than buffer them.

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
wherever you are. Answers are cached by TTL. If all servers fail, the
system resolver is used. Set `dns` to use other servers, preferably by IP:

```json
"dns": ["https://1.1.1.1/dns-query", "https://8.8.4.4/dns-query"]
```

## Links

A client configuration is also a link:

```
tsudoku://SERVER-KEY:PRIVATE-KEY@example.com:443?mode=global&udp=false#name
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
| `TSUDOKU_UDP` | `true` | `udp` |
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
client field from the user's file, such as `"mode": "global"`.

With `--network host` the server listens on the host's port. With `-p`,
publish the same port for TCP and UDP: `-p 443:443/tcp -p 443:443/udp`.

## Logs

Either end logs to standard error, a line an event, the subject first, set
off by `›`:

```
2026-11-07 15:04:05  INFO   server listening on [::]:443 · tcp+udp · 2 users · fallback https://www.example.com
2026-11-07 15:04:09  DEBUG  alice › 203.0.113.9:40112 · tcp example.com:443
2026-11-07 15:04:09  DEBUG  127.0.0.1:53122 › tcp github.com:443 → proxy
```

On a terminal the time is dimmed, the level colored, the subject bold and
the route colored by where it goes, unless `NO_COLOR` is set; to a file or
journald the lines are plain.

| `log` | adds |
|---|---|
| `error` | what the operator has to mend, such as usage that cannot be saved |
| `warn` | the server unreachable, or not taking the client's keys; a list that fails to download |
| `info` | start, lists loaded, the server reached again, users out of data, a new month |
| `debug` | every session, connection and its route, and every handshake that fails, to the fallback |

The default, `info`, writes only what happens rarely. A client logs once
when the server starts to fail and once when it works again, not every
attempt. Below the level, a line costs a comparison: `debug` off, a
connection allocates nothing more.

## Security

The handshake authenticates both ends and is forward secret, but the data
plane is not encrypted: the session keys only select the sudoku tables,
which hide structure but are no cipher. Use end-to-end encryption, such as
HTTPS to the target. See the threat model in
[docs/protocol.md](docs/protocol.md#threat-model).

## License

Copyright (C) 2026 saba

tsudoku is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option)
any later version. See [LICENSE](LICENSE).
