![tsudoku：每个字节，都是一道数独](assets/logo.zh_CN.png)

<p align="center"><a href="README.md">English</a> · <a href="docs/getting-started.zh_CN.md">入门</a> · <a href="docs/protocol.zh_CN.md">协议规范</a></p>

tsudoku 是一个流量即数独谜题的代理：线上每个字节都是 4×4 数独的提示，
握手阶段是 ASCII，之后是紧凑符号，并在随机位置插入填充。握手经过认证、
防重放、前向安全，且 0-RTT。服务端无法验证的连接一律不作回应，而是交给
你指定的 fallback 服务。一个端口同时承载 TCP、原生 UDP（数独数据报内的
QUIC）和 httpht（以 HTTP 请求承载会话，可过 CDN）。

名字里的 tsu 取自ツー（tsū），即日语对英语 two 的读法：tsudoku 是 sudoku 的
第二版。

安装与搭建服务端、客户端见 [docs/getting-started.zh_CN.md](docs/getting-started.zh_CN.md)，
其中也有 API 的说明。协议规范见 [docs/protocol.zh_CN.md](docs/protocol.zh_CN.md)（[英文原版](docs/protocol.md)）。

## 特点

- 线上的每个字节都是 4×4 数独的提示：握手阶段为可打印 ASCII，之后为
  10 bit 符号。填充插在随机位置；没有任何字段（包括长度）取固定值。
- 握手采用仿 Noise 的 X25519：双向认证、前向安全、防重放（2 分钟时间窗
  加重放缓存）、0-RTT，首个请求随握手一并发送。字段与长度均经过掩码。
- 服务端不回应无法验证的连接，也不回应等待服务端先发送的连接，而是将其
  转发给配置的 fallback 服务。
- 一个端口同时提供 TCP；原生 UDP，即数独数据报中的 QUIC 流，使用 BBR
  拥塞控制，承载 UDP，客户端选择时也承载 TCP；以及 httpht，以 HTTP 请求
  承载会话，可经过 CDN。
- 码表按会话、按方向生成。上下行从不使用同一模板，模板每 16384 个符号
  更换一次。
- tsumux 在一个会话上复用多条流。空闲的会话不发送任何数据。
- 每个用户一个凭据，可设带宽上限和每月流量配额。服务端只保存凭据，凭据
  不能用于冒充用户。
- 客户端支持 `pac`、`global`、`direct` 三种分流模式，默认使用中国大陆
  列表，直连流量经 DNS over HTTPS 解析。配置可以链接形式分享。
- 客户端提供 mihomo 的 API，其面板（zashboard、metacubexd、Yacd-meta）可
  查看并控制它；服务端提供用户用量与速度的只读 API。
- 纯 Go 实现，单一可执行文件。依赖：sagernet/quic-go、sing-quic 的 BBR
  与 x/net。

## 原理

记格集合 $C = \lbrace 0, \dots, 15 \rbrace$，格 $i$ 位于第 $\lfloor i/4 \rfloor$ 行、第 $i \bmod 4$ 列；值集合 $V = \lbrace 0, 1, 2, 3 \rbrace$。
盘面是映射 $g\colon C \to V$，它在每行、每列、每个 2×2 宫上都是双射；全体盘面记为 $\mathcal G$。
对 $T \subseteq C$，投影 $\pi_T\colon \mathcal G \to V^T$ 把盘面限制到 $T$ 上。
以下每个结论都可由穷举 $\mathcal G$ 验证。

**命题 1.** $\lvert \mathcal G \rvert = 288 = 4! \cdot 12$。

值的置换群 $S_4$ 在 $\mathcal G$ 上自由作用，共 12 条轨道。由于 $288 > 256$，
存在单射 $\sigma\colon \lbrace 0, \dots, 255 \rbrace \to \mathcal G$，并余下 32 个盘面；
这样的单射共 $288!/32! \approx 10^{549.4}$ 个。tsudoku 的码表是其中之一，由会话
密钥经 HMAC-SHA256 确定性派生，因此实际可达的码表至多 $2^{256}$ 个。

**命题 2.** 若 $\pi_T$ 是单射，称 $T$ 是通用的。通用集至少含 5 格，含 5 格的恰有 32 个。

- $\lvert T \rvert = 4$ 时，$\lvert V^T \rvert = 4^4 = 256 < 288$，由鸽巢原理 $\pi_T$
  不可能是单射；穷举表明 $\lvert \pi_T(\mathcal G) \rvert$ 至多为 148。
- $\lvert T \rvert = 5$ 时，$\binom{16}{5} = 4368$ 个子集中恰有 32 个是通用的，称为
  *模板*。每个模板由某个宫中的 3 格与对角宫中一条对角线上的 2 格组成：
  $4 \cdot \binom{4}{3} \cdot 2 = 32$，与 logo 中的一样。

这与最少提示数是两回事：每个盘面都能被 4 个提示唯一确定（4 是 4×4 数独的
最少提示数），但这 4 格的位置随盘面而变。编码需要对所有盘面同时成立的固定
位置，接收方才知道每个提示属于哪一格，因此需要 5 格。

```
     盘面                 模板                线上

  1 2 │ 3 4           1 2 │ · ·
  3 4 │ 1 2           3 · │ · ·           1 2 3 4 1
  ────┼────    ──►    ────┼────    ──►    5 个提示，各 2 bit：
  2 1 │ 4 3           · · │ 4 ·           一个 10 bit 符号
  4 3 │ 2 1           · · │ · 1
```

**命题 3.** 一个字节占 10 bit；在固定位置写出提示的编码中，这是下界。

对模板 $c_0 < \dots < c_4$，盘面 $g$ 的符号是 $\sum_j g(c_j)\, 4^j \in \lbrace 0, \dots, 1023 \rbrace$，
即 5 个各 2 bit 的提示。码率为 $8/10$，每 4 个符号恰好装入 5 个字节。由命题 2，
任何在固定位置写出提示的编码都至少需要 5 个提示，即 10 bit。解码无需求解
数独：$\pi_T \circ \sigma$ 是单射，接收方查它的逆表即可。

**命题 4.** 在任一模板下，1024 个符号值中有 768 个不对应字节，用作填充。

$\pi_T(\mathcal G)$ 有 288 个值，其中 256 个属于 $\pi_T \circ \sigma$ 的像；其余是没有
任何盘面投影到的 736 个值，以及 32 个备用盘面的投影。填充从这 768 个值中均匀
抽取，以填充率 $r$ 插在随机位置，数据约占线上比特的 $0.8/(1+r)$。

**码表随密钥、方向与时间变化。** 每个会话的上下行各有一个 $\sigma$。符号每
16384 个为一个纪元，每个纪元从密钥流抽取一对模板 $(t_\uparrow, t_\downarrow)$，
$t_\uparrow \ne t_\downarrow$，共 $32 \cdot 31 = 992$ 种。数据报中，首个符号是发送方
随机选取的选择符 $s \in \lbrace 0, \dots, 255 \rbrace$，其余符号使用模板 $\mathrm{sel}[s]$，
因此每个数据报都能独立解码。

**握手是一段文本。** 握手中每个提示自带格号：格 $c$ 上的值 $v$ 写作字节
`0x40 | v<<4 | c`，即一个字母或 ``@[\]^_`{|}~`` 之一；填充则是空格、数字或
其他标点。由于格的位置可以随盘面而变，4 个提示就够了：它们的值只在该字节
的盘面中同时出现。因此 hello 读起来像一行杂乱的文字。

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

## 配置

`tsudoku -c 文件` 按文件运行服务端或客户端：含 `server-key` 的是客户端配置。
下面列出全部字段，本节末尾是包含全部字段的完整示例；
[入门](docs/getting-started.zh_CN.md)一步步搭建较小的配置。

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
| `expose` | | 要暴露的服务，`{"名字": "host:port"}`；见反向代理 |
| `api` | | 面板 API；见 API |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug` |

### API

| 字段 | 默认 | |
|---|---|---|
| `api.listen` | 无 | API 的 TCP 地址，如 `127.0.0.1:9090` |
| `api.secret` | 有 `listen` 时必填 | 每个请求携带的 bearer token |
| `api.ui` | 无 | 仅客户端：面板文件目录，在 `/ui/` 提供 |

`api` 不进入链接。

### 完整示例

服务端，包含全部字段：alice 限速下行 100 Mbit/s、上行 20 Mbit/s，每月
500 GB，可在反代端口暴露 `/music` 与 `ssh`；bob 被禁用。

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

alice 的客户端，包含全部字段：在 `listen` 上做代理，同时暴露所在网络的
两个服务；`httpht.host` 只在 `httpht.enable` 开启时使用。取默认值的字段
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
  "expose": {"/music": "192.168.1.10:4533", "ssh": "192.168.1.1:22"},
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
接收 `/music/x`，不接收 `/musicbox`。放在路径下的服务须告诉它这个路径，
如 Navidrome 的 `ND_BASEURL`；不能设置的，如 LuCI，就放在 `/`，或给它一个
自己的域名。请求带有 `X-Forwarded-For`，即访客地址。没有对应名字的 HTTP
请求得到 `404`，其他协议直接关闭。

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
[入门](docs/getting-started.zh_CN.md#api-参考)。

- 客户端 API 可列出与关闭连接，推送流量、内存与日志，列出规则与列表，
  重新下载列表，测试延迟，清空 DNS 缓存，切换模式、日志级别与全局模式的
  去向。服务端、`DIRECT` 与 `REJECT` 是其代理，`GLOBAL` 是全局模式的选择器；
  mihomo 的 `rule` 模式即 `pac`。所做修改不保存。
- 服务端 API 报告每个用户的配置限额、当月用量、双向字节与速度、打开的会话
  以及当前暴露的名字，并推送总流量。
- 每个请求以 bearer token 携带 secret，WebSocket 也可用 `?token=`。secret
  必填，因为客户端 API 显示客户端访问的每个目标；带着它，任何来源都可调用。
- 客户端的字节数是应用发送与接收的字节；服务端的是线上字节，与配额的计法
  相同。客户端只在开启 `api` 时跟踪连接。

## 许可证

Copyright (C) 2026 saba

tsudoku 是自由软件：你可以依据自由软件基金会发布的 GNU 通用公共许可证
第 3 版，或（由你选择）任何更新的版本，再分发和/或修改它。见
[LICENSE](LICENSE)。
