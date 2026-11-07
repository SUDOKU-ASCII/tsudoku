# tsudoku

[English](README.md)

tsudoku 是一个流量即数独谜题的代理：线上每个字节都是 4×4 数独的提示，
握手阶段是 ASCII，之后是紧凑符号，并在随机位置插入填充。握手经过认证、
防重放、前向安全，且 0-RTT。服务端无法验证的连接一律不作回应，而是交给
你指定的 fallback 服务。一个端口同时承载 TCP、原生 UDP（数独数据报内的
QUIC）和 httpht（以 HTTP 请求承载会话，可过 CDN）。

协议规范见 [docs/protocol.md](docs/protocol.md)。

## 构建

```sh
go build ./cmd/tsudoku     # 需要 Go 1.26 及以上
./tsudoku keygen
```

`keygen` 打印一对密钥及其凭据。服务端运行一次，每个用户各运行一次：

```
private-key: …   服务端的，或用户的私钥
public-key:  …   服务端公钥填入客户端的 server-key
credential:  …   用户凭据填入服务端的 users
```

## 服务端

```json
{
  "listen": ":443",
  "private-key": "服务端私钥",
  "users": [
    {"alias": "alice", "key": "用户凭据", "bandwidth": [100, 20], "data": 500},
    {"alias": "bob", "key": "用户凭据", "blocked": true}
  ],
  "fallback": "www.example.com:443",
  "httpht": true
}
```

| 字段 | 默认 | |
|---|---|---|
| `listen` | | TCP 与 UDP 地址 |
| `private-key` | | 服务端私钥 |
| `users` | | 用户，见用户 |
| `fallback` | 必填 | 握手失败的连接交给谁 |
| `udp` | `true` | 在同一端口提供原生 UDP |
| `httpht` | `false` | 在同一端口提供 httpht |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug`，见日志 |

### 用户

| 字段 | 默认 | |
|---|---|---|
| `key` | | 用户凭据 |
| `alias` | 十六进制 UID | 日志中的用户名 |
| `bandwidth` | 不限 | `[下行, 上行]`，单位 Mbit/s，按载荷计；`0` 为不限 |
| `data` | 不限 | 每月线上流量，单位 GB（10⁹ 字节），双向合计 |
| `blocked` | `false` | 拒绝该用户 |

一个用户的所有会话（TCP、httpht 与原生 UDP）共享其带宽与流量。被封禁或
流量用尽的用户，其握手与未知用户一样交给 fallback；流量用尽时，该用户
现有的会话随即结束。流量按自然月计，以服务端本地时间为准。用量保存在
配置文件旁，`server.json` 对应 `server.usage.json`，按用户 key 记录，
因此改 alias 保留用量，换 key 则重新计；每分钟及退出时保存。

### Fallback

所有握手失败的连接（扫描器、重放、浏览器）连同已发送的字节，原样转发给
fallback。因此探测者只能看到 fallback：它的证书、页面、banner、时延。
没有静默模式：一个沉默或以自己方式回应的服务端，会和所有其他 tsudoku
服务端长得一样。

fallback 可以是 `host:port`，或 `http://`、`https://` URL（等同
`host:80`、`host:443`）：

| `fallback` | 端口看起来像 |
|---|---|
| `www.example.com:443` 或 `https://www.example.com` | 该网站，包括 TLS |
| `127.0.0.1:8080` | 本机 Web 服务 |
| `127.0.0.1:22` | 端口转发：SSH |
| `203.0.113.7:443` | 链式：下一跳代理，由它自己回应探测 |

不发任何字节、等服务端先开口的探测，1 s 后即交给 fallback，于是听到的是
fallback 的问候。开启 httpht 时，不属于 httpht 的 HTTP 请求逐个交给
fallback，如同反向代理。

## 客户端

```json
{
  "listen": "127.0.0.1:1080",
  "server": "example.com:443",
  "server-key": "服务端公钥",
  "private-key": "用户私钥"
}
```

| 字段 | 默认 | |
|---|---|---|
| `server` | | 服务端 `host:port`，或 `url` 实际拨号的地址 |
| `server-key` | | 服务端公钥；有它即为客户端配置 |
| `private-key` | | 用户私钥 |
| `listen` | `127.0.0.1:1080` | SOCKS5（TCP 与 UDP）和 HTTP 代理，同一端口 |
| `udp` | `true` | 原生 UDP；`false`：UDP 走 TCP 会话 |
| `url` | | 经 httpht 连接此 URL；隐含 `httpht` |
| `httpht` | `false` | 经 httpht 连接 `http://server` |
| `conns` | `2` | 连接池中的会话数 |
| `mode` | `pac` | `pac`、`global` 或 `direct` |
| `rules` | 中国大陆列表 | 见分流 |
| `dns` | 见 DNS | DNS over HTTPS 服务器 |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug`，见日志 |

### httpht 与 CDN

```json
{
  "url": "https://cdn.example.com/any/prefix",
  "server": "104.16.1.1:443",
  "server-key": "…",
  "private-key": "…"
}
```

`https` 即开启 TLS。URL 的 host 是 TLS SNI 和 `Host` 头，路径是自选前缀。
`server` 若填写，则是实际拨号的地址，例如 CDN 优选 IP；否则用 URL 的 host。
走 httpht 时 UDP 也经会话承载。CDN 必须流式转发响应，不能整体缓冲。

### 分流

`mode` 决定目标去向：

- `pac`：按 `rules`；未命中的走服务端。
- `global`：全部走服务端。
- `direct`：全部直连。

无论何种模式，广告与跟踪一律拒绝（[秋风广告规则](https://github.com/TG-Twilight/AWAvenue-Ads-Rule)），
本地目标一律直连：环回、私有（如 `192.168.0.0/16`）、链路本地与共享地址
（`100.64.0.0/10`，Tailscale 所用），以及不含点或以 `.local`、`.localhost`、
`.lan`、`.internal`、`.home.arpa` 结尾的域名。`global` 与 `direct` 模式只保留 `!` 规则。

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

### DNS

走服务端的目标以域名原样发送、不在本地解析，由服务端的解析器回答，不受
本地 DNS 污染。只有直连的目标才在本地解析，且经 DNS over HTTPS。因此在
`pac` 模式下，把某地区网站设为直连的规则，同时决定了只有这些域名在本地
解析：在中国是中国列表，在别处是你给的列表。

默认 DoH 服务器为阿里 DNS（223.5.5.5）、DNSPod（1.12.12.12）、Cloudflare
（1.1.1.1）和 Google（8.8.8.8）。它们以 IP 寻址，连接时不做任何明文解析，
并校验证书。查询经过填充并在服务器间竞速，上次应答者优先，因此无论身在
何处，最终都由最近的可达服务器应答。应答按 TTL 缓存。全部失败时回退到
系统解析器。可用 `dns` 指定其他服务器，建议以 IP 寻址：

```json
"dns": ["https://1.1.1.1/dns-query", "https://8.8.4.4/dns-query"]
```

## 链接

客户端配置也可以是一个链接：

```
tsudoku://SERVER-KEY:PRIVATE-KEY@example.com:443?mode=global&udp=false#name
```

服务端公钥与用户私钥作为用户名与密码，服务端作为 host，其余与默认值不同
的字段作为同名查询参数，值为 JSON，字符串也可直接写。

```sh
./tsudoku -c server.json          # 运行服务端或客户端
./tsudoku link -c client.json     # 打印客户端的链接
./tsudoku -link 'tsudoku://…'     # 运行链接对应的客户端
```

## 日志

两端都把日志写到标准错误，一个事件一行，主语在前：

```
2026/11/07 15:04:05 INFO  server on [::]:443, tcp+udp, 2 users, fallback https://www.example.com
2026/11/07 15:04:09 DEBUG 203.0.113.9:40112 alice: tcp example.com:443
```

| `log` | 新增 |
|---|---|
| `error` | 需要运维处理的问题，如用量无法保存 |
| `warn` | 服务端连不上，或不接受客户端的密钥；列表下载失败 |
| `info` | 启动、列表加载、服务端恢复连通、用户流量用尽、新的一月 |
| `debug` | 每个会话、每个连接及其分流结果，以及每个转给 fallback 的失败握手 |

默认 `info` 只记录低频事件。客户端在服务端开始失败时记一次、恢复时记
一次，而不是每次尝试都记。低于所设级别的日志只花一次比较：关闭 `debug`
时，每个连接不多分配任何内存。

## 安全

握手认证双方且前向安全，但数据面不加密：会话密钥只选择数独表，它隐藏结构
却不是密码。请使用端到端加密，例如到目标的 HTTPS。详见
[docs/protocol.md](docs/protocol.md#threat-model) 中的威胁模型。
