# tsudoku

[中文](README.zh_CN.md)

tsudoku is a proxy whose traffic is sudoku puzzles: every byte on the wire
is a hint of a 4×4 sudoku, ASCII during the handshake and packed symbols
after it, with padding at random places. The handshake is authenticated,
replay-protected, forward secret and 0-RTT. A server that cannot verify a
connection never answers it: the connection goes to a fallback service of
your choice. One port serves TCP, native UDP (QUIC inside sudoku
datagrams) and httpht (sessions over HTTP requests, for CDNs).

The protocol is specified in [docs/protocol.md](docs/protocol.md).

## Build

```sh
go build ./cmd/tsudoku     # Go 1.26 or later
./tsudoku keygen
```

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
  "httpht": true
}
```

| field | default | |
|---|---|---|
| `listen` | | TCP and UDP address |
| `private-key` | | server private key |
| `users` | | users, see Users |
| `fallback` | required | where connections that fail the handshake go |
| `udp` | `true` | serve native UDP on the same port |
| `httpht` | `false` | serve httpht on the same port |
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
| `server` | | server `host:port`, or the address to dial for `url` |
| `server-key` | | server public key; makes the configuration a client's |
| `private-key` | | user private key |
| `listen` | `127.0.0.1:1080` | SOCKS5 (TCP and UDP) and HTTP proxy, one port |
| `udp` | `true` | native UDP; `false`: UDP over the TCP session |
| `url` | | connect over httpht at this URL; implies `httpht` |
| `httpht` | `false` | connect over httpht at `http://server` |
| `conns` | `2` | sessions in the pool |
| `mode` | `pac` | `pac`, `global` or `direct` |
| `rules` | China lists | see Routing |
| `dns` | see DNS | DNS over HTTPS servers |
| `padding-rate` | `0` | padding per data unit, in `[0, 1]` |
| `log` | `info` | `error`, `warn`, `info` or `debug`, see Logs |

### httpht and CDNs

```json
{
  "url": "https://cdn.example.com/any/prefix",
  "server": "104.16.1.1:443",
  "server-key": "…",
  "private-key": "…"
}
```

`https` turns TLS on. The URL's host is the TLS server name and the `Host`
header, and its path is a prefix of your choice. `server`, if given, is
the address actually dialed, such as a preferred IP address of the CDN;
otherwise it is the URL's host. Over httpht, UDP goes over the session as
well. The CDN must stream responses rather than buffer them.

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

## Logs

Either end logs to standard error, a line an event, the subject first:

```
2026/11/07 15:04:05 INFO  server on [::]:443, tcp+udp, 2 users, fallback https://www.example.com
2026/11/07 15:04:09 DEBUG 203.0.113.9:40112 alice: tcp example.com:443
```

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
