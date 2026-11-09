![tsudoku：每个字节，都是一道数独](assets/logo.zh_CN.png)

<p align="center"><a href="README.md">English</a> · <a href="docs/protocol.zh_CN.md">协议规范</a></p>

tsudoku 是一个流量即数独谜题的代理：线上每个字节都是 4×4 数独的提示，
握手阶段是 ASCII，之后是紧凑符号，并在随机位置插入填充。握手经过认证、
防重放、前向安全，且 0-RTT。服务端无法验证的连接一律不作回应，而是交给
你指定的 fallback 服务。一个端口同时承载 TCP、原生 UDP（数独数据报内的
QUIC）和 httpht（以 HTTP 请求承载会话，可过 CDN）。

名字里的 tsu 取自ツー（tsū），即日语对英语 two 的读法：tsudoku 是 sudoku 的
第二版。

协议规范见 [docs/protocol.zh_CN.md](docs/protocol.zh_CN.md)（[英文原版](docs/protocol.md)）。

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


## 安装

每个 [release](https://github.com/SUDOKU-ASCII/tsudoku/releases) 都附有
Linux、macOS、Windows、OpenBSD 的 amd64 与 arm64 可执行文件，以及 Android 的
arm64 可执行文件。在 Linux 服务器上：

```sh
curl -LO https://github.com/SUDOKU-ASCII/tsudoku/releases/latest/download/tsudoku-linux-amd64
install -m 755 tsudoku-linux-amd64 /usr/local/bin/tsudoku
```

也可以自行构建，需要 Go 1.26 及以上：

```sh
make                       # 得到 ./tsudoku；或 go build ./cmd/tsudoku
make release               # 所有平台，输出到 dist/
make test
```

在 Docker 中运行服务端见 [Docker](#docker)。之后：

1. 生成服务端与每个用户的密钥（见下文密钥）。
2. 写好服务端的 `server.json`（见服务端），并在防火墙放行其端口的 TCP 与
   UDP。
3. 为每个用户写好 `client.json`（见客户端），或发给他们链接（见链接）。
4. 在服务端运行 `tsudoku -c server.json`，在各客户端运行 `tsudoku -c
   client.json`，再把应用的代理设为客户端的 `listen`，即 SOCKS5 与 HTTP
   代理。

### 密钥

`tsudoku keygen` 打印一对新密钥，以及其私钥对应的凭据。服务端运行一次，
每个用户各运行一次：

```
private-key: …
public-key:  …
credential:  …
```

| 输出 | 服务端那次 keygen | 某个用户那次 keygen |
|---|---|---|
| `private-key` | 填入 `server.json` 的 `private-key` | 填入该用户客户端的 `private-key` |
| `public-key` | 填入每个客户端的 `server-key` | 不用 |
| `credential` | 不用 | 填入服务端 `users` 中该用户的 `key` |

两端只凭公钥互相认证，不共享任何秘密：

- 客户端知道服务端的公钥。只有持有服务端私钥者才能读懂 hello 并作答，所以
  客户端不会和冒充者通信。服务端私钥只留在 `server.json` 里；一旦泄露，生成
  新的，并把新的 `server-key` 发给各客户端。
- 服务端知道每个用户的凭据：用户的公钥和 UID（私钥 SHA-256 的前 8 字节）。
  hello 中经掩码的 UID 告诉服务端该核对谁的密钥，只有该用户的私钥能通过。
  凭据不能用来连接，所以 `server.json` 中没有任何能让人冒充用户的东西。
- 用户私钥只留在该用户手里。一旦泄露，封禁该用户或换掉其凭据即可，其他用户
  不受影响。

### 多用户

每个用户各有一对密钥，因此可以分别限速、计量和吊销。对每个用户：

1. 运行 `tsudoku keygen`。更好的做法是由用户自己运行，只把凭据发来，私钥
   就不会离开用户的机器。
2. 把凭据加入服务端的 `users`，并起一个用于日志的别名：
   `{"alias": "carol", "key": "凭据"}`。
3. 把服务端地址与公钥发给用户，可以是客户端配置或其链接
   （`tsudoku link -c carol.json`）；其中含有私钥，须私下发送。
4. 重启服务端；用户在启动时读取。

吊销用户就设 `"blocked": true` 或删除该项；换密钥就替换凭据。Docker 镜像
用 `tsudoku-user` 完成这些步骤。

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
  "httpht": {"enable": true}
}
```

| 字段 | 默认 | |
|---|---|---|
| `listen` | | TCP 与 UDP 地址 |
| `private-key` | | 服务端私钥 |
| `users` | | 用户，见用户 |
| `fallback` | 必填 | 握手失败的连接交给谁 |
| `udp` | `on` | `on`：在同一端口提供原生 UDP；`off`：只有 TCP |
| `httpht.enable` | `false` | 在同一端口提供 httpht |
| `reverse` | | 反代端口的 TCP 地址，如 `:8080`；见反向代理 |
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
| `203.0.113.7:443` | 链式：下一跳代理，由它自己回应探测；见链式代理 |

不发任何字节、等服务端先开口的探测，1 s 后即交给 fallback，于是听到的是
fallback 的问候。开启 httpht 时，不属于 httpht 的 HTTP 请求逐个交给
fallback，如同反向代理。

### 链式代理

服务端的 fallback 若是另一个 tsudoku 服务端，它就把那个服务端的客户端转发
过去，因为这些握手它无法验证。它不需要那些客户端的任何密钥，也读不到它们
的流量：

```
客户端 ──► A ──fallback──► B ──► 互联网
```

服务端 A，有它自己的用户：

```json
{
  "listen": ":443",
  "private-key": "A 的私钥",
  "users": [{"alias": "alice", "key": "A 上的用户凭据"}],
  "fallback": "b.example.com:443"
}
```

B 的客户端连接 A，用 B 的公钥：

```json
{
  "server": "a.example.com:443",
  "server-key": "B 的公钥",
  "private-key": "B 上的用户私钥",
  "udp": "off"
}
```

- 它的流量从 B 出去，只计入它在 B 上的配额。同一端口上 A 自己的用户从 A
  出去。
- 原生 UDP 过不了 fallback：`udp` 为 `on` 时客户端的 UDP 不通，为 `force`
  时全部不通。为 `off` 时 UDP 经 TCP 会话承载。
- A 与 B 都开启 httpht 时，httpht 也能通过：A 把不属于自己的请求交给 B。
- 对 A 的探测，最终看到的是 B 的 fallback。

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
| `server` | | 服务端 `host:port`，或 `httpht.host` 实际拨号的地址 |
| `server-key` | | 服务端公钥；有它即为客户端配置 |
| `private-key` | | 用户私钥 |
| `listen` | `127.0.0.1:1080`；有 `expose` 时为无 | SOCKS5（TCP 与 UDP）和 HTTP 代理，同一端口 |
| `udp` | `on` | `on`：UDP 走原生 UDP；`off`：走 TCP 会话；`force`：TCP 也走原生 UDP，不回落；配合 httpht 则走 HTTP/3 |
| `httpht.enable` | `false` | 经 httpht 连接 |
| `httpht.host` | `http://server` | httpht 的 URL 前缀 |
| `conns` | `2` | 连接池中的会话数 |
| `mode` | `pac` | `pac`、`global` 或 `direct` |
| `rules` | 中国大陆列表 | 见分流 |
| `dns` | 见 DNS | DNS over HTTPS 服务器 |
| `expose` | | 要暴露的服务，`{"名字": "host:port"}`；见反向代理 |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug` |

### httpht 与 CDN

```json
{
  "httpht": {"enable": true, "host": "https://cdn.example.com:443/any/prefix"},
  "server": "104.16.1.1:443",
  "server-key": "…",
  "private-key": "…"
}
```

`host` 是一个 URL，`https` 即开启 TLS。其 host 是 TLS SNI 和 `Host` 头，
路径是自选前缀。`server` 若填写，则是实际拨号的地址，例如 CDN 优选 IP；否则用 URL 的 host。
走 httpht 时 UDP 也经会话承载，`udp` 只决定 HTTP 版本：`force` 走 HTTP/3，
QUIC 握手形如 Chrome，需 `https` URL；否则走 HTTP/1.1 或 HTTP/2。CDN 必须
流式转发响应，不能整体缓冲。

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

服务端（203.0.113.7）开一个反代端口，并允许该用户使用的名字：

```json
{
  "listen": ":443",
  "reverse": ":8080",
  "private-key": "服务端私钥",
  "users": [
    {"alias": "home", "key": "用户凭据",
     "expose": ["/music", "/", "ssh", "minecraft"]}
  ],
  "fallback": "www.example.com:443"
}
```

家里的客户端把这些名字对应到服务：

```json
{
  "server": "203.0.113.7:443",
  "server-key": "服务端公钥",
  "private-key": "用户私钥",
  "expose": {
    "/music": "127.0.0.1:4533",
    "/": "192.168.1.1:80",
    "ssh": "192.168.1.10:22",
    "minecraft": "192.168.1.20:25565"
  }
}
```

| 访客 | 到达 |
|---|---|
| `http://203.0.113.7:8080/music/` | Navidrome，需设 `ND_BASEURL=/music` |
| `http://203.0.113.7:8080/` | OpenWrt 的 LuCI |
| `ssh -p 8080 user@203.0.113.7` | SSH 服务器 |
| Minecraft，服务器地址 `203.0.113.7:8080` | Minecraft 服务器 |

服务端凭头几个字节区分协议。名字可以是：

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
tsudoku://SERVER-KEY:PRIVATE-KEY@example.com:443?mode=global&udp=off#name
```

服务端公钥与用户私钥作为用户名与密码，服务端作为 host，其余与默认值不同
的字段作为同名查询参数，值为 JSON，字符串也可直接写。

```sh
./tsudoku -c server.json          # 运行服务端或客户端
./tsudoku link -c client.json     # 打印客户端的链接
./tsudoku -link 'tsudoku://…'     # 运行链接对应的客户端
```

## Docker

镜像运行服务端。首次启动时由环境变量写出配置，此后每次启动都为每个用户打
印一条链接：

```sh
docker build -t tsudoku .         # 或 make docker
docker run -d --name tsudoku --restart unless-stopped --network host \
  -v tsudoku:/etc/tsudoku \
  -e TSUDOKU_FALLBACK=www.example.com:443 \
  -e TSUDOKU_HOST=example.com \
  -e TSUDOKU_USERS=alice,bob \
  tsudoku
docker logs tsudoku
```

`docker-compose.yml` 用 `docker compose up -d` 做同样的事。

| 变量 | 默认 | |
|---|---|---|
| `TSUDOKU_FALLBACK` | 必填 | `fallback` |
| `TSUDOKU_PORT` | `443` | 端口，TCP 与 UDP |
| `TSUDOKU_USERS` | `default` | 用户别名，逗号分隔 |
| `TSUDOKU_UDP` | `on` | `udp`：`on` 或 `off` |
| `TSUDOKU_HTTPHT` | `false` | `httpht.enable` |
| `TSUDOKU_PADDING` | `0` | `padding-rate` |
| `TSUDOKU_REVERSE` | | `reverse`：反向代理的 TCP 端口 |
| `TSUDOKU_HOST` | 公网 IP | 链接中服务端的域名或地址 |
| `TSUDOKU_HTTPHT_HOST` | | 链接中的 `httpht.host`，如 CDN 的 URL |
| `TZ` | UTC | 流量配额所用的时区 |

`TSUDOKU_HOST` 以上的变量只在首次启动时读取：此后配置就是
`/etc/tsudoku/server.json`，照常编辑，重启后生效；预先放好的则原样使用。
`TSUDOKU_HOST` 与 `TSUDOKU_HTTPHT_HOST` 在每次打印链接时读取。未设
`TSUDOKU_HOST` 时，向 api.ipify.org、ifconfig.me 或 icanhazip.com 查询公
网 IPv4 地址。

```sh
docker exec tsudoku tsudoku-link            # 所有用户的链接
docker exec tsudoku tsudoku-link alice      # alice 的
docker exec tsudoku tsudoku-user add carol  # 新用户及其链接
docker exec tsudoku tsudoku-user del carol
docker exec tsudoku tsudoku-user list
docker restart tsudoku                      # 增删的用户生效
```

服务端只需要用户的凭据，链接却需要用户的私钥：镜像把它们存在
`/etc/tsudoku/clients/ALIAS.json`，仅 root 可读。链接发出后删掉该用户的文
件，用户不受影响，只是不能再打印其链接。链接的端口、`udp` 与
`padding-rate` 取自 `server.json`，其余客户端字段取自用户的文件，例如
`"mode": "global"` 或 `"udp": "force"`。

用 `--network host` 时服务端监听宿主机的端口。用 `-p` 时，TCP 与 UDP 映射
同一端口：`-p 443:443/tcp -p 443:443/udp`。

## 许可证

Copyright (C) 2026 saba

tsudoku 是自由软件：你可以依据自由软件基金会发布的 GNU 通用公共许可证
第 3 版，或（由你选择）任何更新的版本，再分发和/或修改它。见
[LICENSE](LICENSE)。
