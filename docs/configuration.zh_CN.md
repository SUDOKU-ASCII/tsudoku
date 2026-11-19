# 配置

<p align="center"><a href="configuration.md">English</a> · <a href="../README.zh_CN.md">README</a> · <a href="getting-started.zh_CN.md">入门</a> · <a href="protocol.zh_CN.md">协议规范</a></p>

配置的全部字段，以及 tsudoku 各部分如何运作。[入门](getting-started.zh_CN.md)
一步步搭建配置。

- [密钥](#密钥)
- [字段](#字段)
- [Fallback](#fallback)
- [出站](#出站)
- [httpht](#httpht)
- [分流](#分流)
- [DNS](#dns)
- [反向代理](#反向代理)
- [链接](#链接)
- [HTTP API](#http-api)

## 密钥

`tsudoku keygen` 生成一对密钥及其私钥对应的凭据：服务端的私钥填入
`server.json`，公钥填入每个客户端；每个用户的私钥填入该用户的客户端，凭据
填入服务端的 `users`。两端只凭公钥互相认证，不共享任何秘密：

- 客户端知道服务端的公钥。只有持有服务端私钥者才能读懂 hello 并作答，所以
  客户端不会和冒充者通信。服务端私钥只留在 `server.json` 里；一旦泄露，生成
  新的，并把新的 `server-key` 发给各客户端。
- 服务端知道每个用户的凭据：用户的公钥和 UID（私钥 SHA-256 的前 8 字节）。
  hello 中经掩码的 UID 告诉服务端该核对谁的密钥，只有该用户的私钥能通过。
  凭据不能用来连接，所以 `server.json` 中没有任何能让人冒充用户的东西。
- 用户私钥只留在该用户手里。一旦泄露，封禁该用户或换掉其凭据即可，其他用户
  不受影响。

## 字段

`tsudoku -c 文件` 按文件运行服务端或客户端：含 `server-key` 的是客户端配置。
下面列出全部字段，本节末尾是包含全部字段的完整示例；
[入门](getting-started.zh_CN.md)一步步搭建较小的配置。

### 服务端

| 字段 | 默认 | |
|---|---|---|
| `listen` | | TCP 与 UDP 地址 |
| `private-key` | | 服务端私钥 |
| `users` | | 用户，见用户 |
| `fallback` | 必填 | 握手失败的连接交给谁；见 Fallback |
| `udp` | `on` | `on`：在同一端口提供原生 UDP；`off`：只有 TCP |
| `httpht.enable` | `false` | 在同一端口提供 httpht |
| `reverse` | | 反代端口的 TCP 地址，如 `:8080`；见反向代理 |
| `outbound` | `direct` | 如何连接目标：`direct`，或 `socks5://[user:pass@]host:port`；见出站 |
| `api` | | 用户 API；见 API |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug` |

### 用户

| 字段 | 默认 | |
|---|---|---|
| `key` | | 用户凭据 |
| `alias` | 十六进制 UID | 日志中的用户名 |
| `bandwidth` | 不限 | `[下行, 上行]`，单位 Mbit/s，按载荷计；`0` 为不限 |
| `data` | 不限 | 每月线上流量，单位 GB（10⁹ 字节），双向合计 |
| `blocked` | `false` | 拒绝该用户 |
| `expose` | 无 | 该用户可在反代端口上暴露的名字；`"*"` 为任意 |

一个用户的所有会话（TCP、httpht 与原生 UDP）共享其带宽与流量。被封禁或
流量用尽的用户，其握手与未知用户一样交给 fallback；流量用尽时，该用户
现有的会话随即结束。流量按自然月计，以服务端本地时间为准。用量保存在
配置文件旁，`server.json` 对应 `server.usage.json`，按用户 key 记录，
因此改 alias 保留用量，换 key 则重新计；每分钟及退出时保存。用户在启动时
读取。

### 客户端

| 字段 | 默认 | |
|---|---|---|
| `server` | | 服务端 `host:port`，或 `httpht.host` 实际拨号的地址 |
| `server-key` | | 服务端公钥；有它即为客户端配置 |
| `private-key` | | 用户私钥 |
| `listen` | `127.0.0.1:1080`；有 `expose` 时为无 | SOCKS5（TCP 与 UDP）和 HTTP 代理，同一端口 |
| `udp` | `on` | `on`：UDP 走原生 UDP；`off`：走 TCP 会话；`force`：TCP 也走原生 UDP，不回落；配合 httpht 则走 HTTP/3 |
| `httpht.enable` | `false` | 经 httpht 连接 |
| `httpht.host` | `http://server` | httpht 的 URL 前缀；见 httpht |
| `conns` | `2` | 连接池中的会话数 |
| `mode` | `pac` | `pac`、`global` 或 `direct`；见分流 |
| `rules` | 中国大陆列表 | 见分流 |
| `dns` | 见 DNS | DNS over HTTPS 服务器 |
| `expose` | | 要暴露的服务，`{"名字": "host:port"}`，或要挂载的 URL；见反向代理 |
| `api` | | 面板 API；见 API |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug` |

### API

| 字段 | 默认 | |
|---|---|---|
| `api.listen` | 无 | API 的 TCP 地址，如 `127.0.0.1:9090` |
| `api.secret` | 无 | 设置后每个请求都要携带的 bearer token；见 HTTP API |
| `api.ui` | 无 | 仅客户端：面板文件目录，在 `/ui/` 提供 |

`api` 不进入链接。

### 完整示例

服务端，包含全部字段：alice 限速下行 100 Mbit/s、上行 20 Mbit/s，每月
500 GB，可在反代端口暴露 `/music`、`/luci` 与 `ssh`；bob 被禁用。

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

alice 的客户端，包含全部字段：在 `listen` 上做代理，同时暴露所在网络的
三个服务；`httpht.host` 只在 `httpht.enable` 开启时使用。取默认值的字段
可以省略。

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
  "log": "info"
}
```

示例中的密钥仅供演示：请用 `tsudoku keygen` 生成自己的密钥，`api.secret`
用足够长的随机串。

## Fallback

所有握手失败的连接（扫描器、重放、浏览器）连同已发送的字节，原样转发给
fallback。因此探测者只能看到 fallback：它的证书、页面、banner、时延。
没有静默模式：一个沉默或以自己方式回应的服务端，会和所有其他 tsudoku
服务端长得一样。

fallback 可以是 `host:port`，或 `http://`、`https://` URL（等同
`host:80`、`host:443`）。不发任何字节、等服务端先开口的探测，1 s 后即交给
fallback，于是听到的是 fallback 的问候。开启 httpht 时，不属于 httpht 的
HTTP 请求逐个交给 fallback，如同反向代理。

服务端的 fallback 若是另一个 tsudoku 服务端，它就把那个服务端的客户端转发
过去，因为这些握手它无法验证。它不需要那些客户端的任何密钥，也读不到它们
的流量：

```
客户端 ──► A ──fallback──► B ──► 互联网
```

- 客户端的流量从 B 出去，只计入它在 B 上的配额。同一端口上 A 自己的用户从
  A 出去。
- 原生 UDP 过不了 fallback：`udp` 为 `on` 时客户端的 UDP 不通，为 `force`
  时全部不通。为 `off` 时 UDP 经 TCP 会话承载。
- A 与 B 都开启 httpht 时，httpht 也能通过：A 把不属于自己的请求交给 B。
- 对 A 的探测，最终看到的是 B 的 fallback。

## 出站

默认由服务端自己连接目标。`outbound` 设为一个 SOCKS5 服务端后，所有用户的
TCP 连接与 UDP 关联都改经它出去，例如同一台机器上 sing-box 的 `socks`
入站，由它把 AI、流媒体分到一个出口，其余分到另一个：

```json
"outbound": "socks5://127.0.0.1:1080"
```

- 域名原样交给它，不在本地解析，SOCKS5 服务端的域名规则可直接匹配。
- UDP 也经它出去（UDP ASSOCIATE），QUIC 与 HTTP/3 和 TCP 走同一出口。
  SOCKS5 服务端需支持 UDP。
- URL 中的用户名和密码按 RFC 1929 发送。
- SOCKS5 服务端连不上或拒绝时，连接失败，不会改为直连。
- fallback 与反代端口不经过它。

对应的 sing-box 配置，OpenAI 与 Netflix 经另一个代理出去，其余直连：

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

`httpht.host` 是一个 URL，`https` 即开启 TLS。其 host 是 TLS SNI 和 `Host`
头，路径是自选前缀。`server` 若填写，则是实际拨号的地址，例如 CDN 优选 IP；
否则用 URL 的 host。走 httpht 时 UDP 也经会话承载，`udp` 只决定 HTTP 版本：
`force` 走 HTTP/3，QUIC 握手形如 Chrome，需 `https` URL；否则走 HTTP/1.1 或
HTTP/2。中间的 CDN 必须流式转发响应，不能整体缓冲。

## 分流

`mode` 决定目标去向：

- `pac`：按 `rules`；未命中的走服务端。
- `global`：全部走服务端，或 API 中 `GLOBAL` 选择的去向。
- `direct`：全部直连。

无论何种模式，广告与跟踪一律拒绝（[秋风广告规则](https://github.com/TG-Twilight/AWAvenue-Ads-Rule)），
本地目标一律直连：环回、私有（如 `192.168.0.0/16`）、链路本地与共享地址
（`100.64.0.0/10`，Tailscale 所用），以及不含点或以 `.local`、`.localhost`、
`.lan`、`.internal`、`.home.arpa` 结尾的域名。`global` 与 `direct` 模式只保留 `!` 规则。
API 可在运行时切换模式；只有 `pac` 用到的列表在首次切到 `pac` 时下载。

`rules` 的每一项是规则列表 URL 或单条规则，前缀表示动作：

| 前缀 | 动作 |
|---|---|
| 无 | 直连 |
| `_` | 走服务端 |
| `!` | 拒绝 |

`!` 优先于 `_`，`_` 优先于直连。列表与单条规则可用任意常见文本格式，可混用：

```
DOMAIN,example.com            Clash classical，纯文本或 YAML payload；
DOMAIN-SUFFIX,example.com     no-resolve 等选项和其他类型被忽略
DOMAIN-KEYWORD,example
IP-CIDR,192.0.2.0/24
IP-CIDR6,2001:db8::/32
+.example.com                 域名及其子域（.example.com 同）
example.com                   仅该域名
192.0.2.0/24                  网段，或单个地址
```

不填 `rules` 时，`pac` 模式按 [Loyalsoldier 的列表](https://github.com/Loyalsoldier/clash-rules)
直连中国大陆：`direct.txt`，即 v2fly 列表中的网站加上由中国境内域名服务器
解析的域名（dnsmasq-china-list）；`cncidr.txt`，即网段。填写的 `rules`
会替换这两个列表，因此其他地区用自己的列表即可：

```json
"rules": [
  "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/direct.txt",
  "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/cncidr.txt",
  "IP-CIDR,38.59.242.52/32,no-resolve",
  "_DOMAIN-SUFFIX,github.com",
  "!DOMAIN-KEYWORD,telemetry"
]
```

规则从不解析域名：域名规则匹配以域名给出的目标，IP 规则匹配以地址给出的目标。

**列表。** 启动时先从缓存加载，再在后台下载替换，之后每天更新（失败则
5 分钟后重试）。先直连下载，失败再经服务端下载。`cdn.jsdelivr.net` 上的
列表从国内也能良好访问的镜像（testingcf、gcore、jsdmirror 等）竞速获取，
GitHub 上的列表还会从 `raw.githubusercontent.com` 获取。
缓存位于用户缓存目录下的 `tsudoku/rules`，上限 32 MiB，最久未使用的先淘汰。

## DNS

走服务端的目标以域名原样发送、不在本地解析，由服务端的解析器回答，不受
本地 DNS 污染。只有直连的目标才在本地解析，且经 DNS over HTTPS。因此在
`pac` 模式下，把某地区网站设为直连的规则，同时决定了只有这些域名在本地
解析：在中国是中国列表，在别处是你给的列表。

默认 DoH 服务器为阿里 DNS（223.5.5.5）、DNSPod（1.12.12.12）、Cloudflare
（1.1.1.1）和 Google（8.8.8.8）。它们以 IP 寻址，连接时不做任何明文解析，
并校验证书。查询经过填充并在服务器间竞速，上次应答者优先，因此无论身在
何处，最终都由最近的可达服务器应答。只查询 IPv4 地址，以免 IPv6 路由不佳的
网络拖慢每次连接。应答按 TTL 缓存。全部失败时回退到
系统解析器。可用 `dns` 指定其他服务器，建议以 IP 寻址：

```json
"dns": ["https://1.1.1.1/dns-query", "https://8.8.4.4/dns-query"]
```

## 反向代理

客户端可以把它所在网络（例如家里）的服务暴露在服务端的一个端口上，即反代
端口，任何人都能经服务端的地址访问它们，家里无需开放端口。家里的客户端像
任何客户端一样经 tsudoku 连接服务端；访客说的是服务本身的协议，HTTP、SSH
或 Minecraft，服务端把访客的每个连接经这个会话送到家里的客户端。

```
浏览器、ssh、Minecraft ──► 203.0.113.7:8080 ══ tsudoku ══ 家里的客户端 ──► 192.168.1.1:80
```

服务端的 `reverse` 开启这个端口，每个用户的 `expose` 列出它可用的名字；家里
客户端的 `expose` 把名字对应到服务。服务端凭头几个字节区分协议。名字可以是：

| 名字 | 接收 |
|---|---|
| `/music` | 路径在 `/music` 之下的 HTTP 请求 |
| `/` | 其余所有 HTTP 请求 |
| `ssh` | SSH 连接 |
| `minecraft` | Minecraft 连接（Java 版） |
| `music.example.com` | 发往该主机的 HTTP 请求，有域名时可用 |
| `music.example.com/app` | 发往该主机、路径在 `/app` 之下的 HTTP 请求 |

HTTP 请求逐个路由，因此一个连接可以访问多个服务：先找最长匹配的主机加
路径，再找主机，再找单独的路径，最后是 `/`。路径按 `/` 边界匹配：`/music`
接收 `/music/x`，不接收 `/musicbox`。请求带有 `X-Forwarded-For`，即访客
地址。没有对应名字的 HTTP 请求得到 `404`，其他协议直接关闭。

- 反代端口是明文 HTTP，没有 TLS：访客发给 HTTP 服务的内容，包括密码，以
  明文穿过互联网。SSH 自身是加密的。
- SSH 与 Minecraft 不指明服务名，所以一个服务端只有一个 `ssh` 和一个
  `minecraft`。
- Minecraft 指 Java 版，走 TCP。基岩版走 UDP，不支持。
- 家里的客户端不需要 `listen`：有 `expose` 而没有 `listen` 时，它不当代理。
  同时写上 `listen` 则两者兼有。
- 家里的客户端为这些名字保持一个会话，走 TCP，或在启用时走 httpht；断开后
  1 s 重连，每失败一次等待加倍，最长 1 min。两个客户端暴露同一名字时，以
  后者为准。
- 家里的客户端只连接其 `expose` 中的地址；服务端无法访问其网络中的其他东西。
- 经反代端口的流量计入该用户的带宽与流量。

### 挂载

放在路径下的服务，能告诉它这个路径的，如 Navidrome 的 `ND_BASEURL`，写成
`host:port`；不能的，如 LuCI，写成 URL，由家里的客户端挂载：

```json
"expose": {"/luci": "http://192.168.1.1/", "/nas": "https://192.168.1.2:5001/"}
```

挂载的服务收到的请求，名字的路径换成了 URL 的路径，`/luci/cgi-bin/luci`
成为 `/cgi-bin/luci`，并带有 `X-Forwarded-Prefix: /luci`；它的重定向和
cookie 则换回名字的路径。页面内容不改写，所以 `/luci` 下的 LuCI 页面仍会
请求 `/luci-static/…` 与 `/cgi-bin/…`。这样的请求，即除 `/` 或主机外没有
名字接收的请求，服务端按 `Referer` 交给它所来自页面的名字；以此到达的页面
则用 `307` 重定向回名字之下。WebSocket 没有 `Referer`：它交给该浏览器最近
打开的名字，记在 cookie `tsudoku-mount` 里。

其局限：

- 同一浏览器同时打开两个挂载服务的页面时，它们的 WebSocket，以及不发送
  `Referer` 的页面的请求，可能串到另一方：交给最近打开的那个服务。刷新页面
  即恢复。有自己域名的服务没有这些问题。
- 页面用脚本把地址改到名字之外的路径，如 `history.pushState`，刷新后会落到
  `/`。
- `https://` 服务的证书不校验，因为家里设备的证书大多是自签的。会把
  `http://` 重定向到 `https://` 的服务须写成 `https://`；家里的客户端会对此
  给出警告。
- URL 的路径不构成限制：按 `Referer` 接收的请求原样到达服务。

## 链接

客户端配置也可以是一个链接：

```
tsudoku://SERVER-KEY:PRIVATE-KEY@203.0.113.7:443?mode=global&udp=off#name
```

服务端公钥与用户私钥作为用户名与密码，服务端作为 host，其余与默认值不同
的字段作为同名查询参数，值为 JSON，字符串也可直接写。
`tsudoku link -c client.json` 打印配置的链接，`tsudoku -link 'tsudoku://…'`
运行它。

## HTTP API

设了 `api.listen` 时，客户端提供 mihomo（Clash.Meta）的 HTTP API（在
tsudoku 有对应概念的范围内），服务端提供其用户的只读 API。两者的说明见
[入门](getting-started.zh_CN.md#api-参考)。

- 客户端 API 可列出与关闭连接，推送流量、内存与日志，列出规则与列表，
  重新下载列表，测试延迟，清空 DNS 缓存，切换模式、日志级别与全局模式的
  去向。服务端、`DIRECT` 与 `REJECT` 是其代理，`GLOBAL` 是全局模式的选择器；
  mihomo 的 `rule` 模式即 `pac`。所做修改不保存。
- 服务端 API 报告每个用户的配置限额、当月用量、双向字节与速度、打开的会话
  以及当前暴露的名字，并推送总流量。
- 设置了 secret 时，每个请求以 bearer token 携带它，WebSocket 也可用
  `?token=`。任何来源都可调用 API，所以不设 secret 时，能访问到该地址的
  一切都能使用它，包括那台机器浏览器里的网页：客户端 API 显示客户端访问的
  每个目标，并能切换模式。除非只有你能访问该地址，否则请设置 secret。
- 客户端的字节数是应用发送与接收的字节；服务端的是线上字节，与配额的计法
  相同。客户端只在开启 `api` 时跟踪连接。
