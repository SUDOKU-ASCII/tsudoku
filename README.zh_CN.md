![tsudoku：每个字节，都是一道数独](assets/logo.zh_CN.png)

<p align="center"><a href="README.md">English</a> · <a href="docs/protocol.zh_CN.md">协议规范</a></p>

tsudoku 是一个流量即数独谜题的代理：线上每个字节都是 4×4 数独的提示，
握手阶段是 ASCII，之后是紧凑符号，并在随机位置插入填充。握手经过认证、
防重放、前向安全，且 0-RTT。服务端无法验证的连接一律不作回应，而是交给
你指定的 fallback 服务。一个端口同时承载 TCP、原生 UDP（数独数据报内的
QUIC）和 httpht（以 HTTP 请求承载会话，可过 CDN）。

协议规范见 [docs/protocol.zh_CN.md](docs/protocol.zh_CN.md)（[英文原版](docs/protocol.md)）。

## 特点

- 线上的每个字节都是 4×4 数独的提示：握手阶段为可打印 ASCII，之后为
  10 bit 符号。填充插在随机位置；没有任何字段（包括长度）取固定值。
- 握手采用仿 Noise 的 X25519：双向认证、前向安全、防重放（2 分钟时间窗
  加重放缓存）、0-RTT，首个请求随握手一并发送。字段与长度均经过掩码。
- 服务端不回应无法验证的连接，也不回应等待服务端先发送的连接，而是将其
  转发给配置的 fallback 服务。
- 一个端口同时提供 TCP；原生 UDP，即数独数据报中的 QUIC 流，使用 BBR
  拥塞控制；以及 httpht，以 HTTP 请求承载会话，可经过 CDN。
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

4×4 数独有 4 行、4 列和 4 个 2×2 的宫，每行、每列、每宫都恰好包含 1、2、3、4
各一次。tsudoku 建立在关于它的四个事实上，每一个都能用电脑瞬间验证。

**1. 一共有 288 个填满的盘面。** 一个字节有 256 种取值，所以每个字节都能
分到一个专属盘面，还多出 32 个。哪个字节对应哪个盘面，是每个会话由密钥
生成的一张码表。

**2. 5 个提示就能锁定盘面，4 个永远不够。** 谜题就是把盘面大部分格子擦掉，
只要剩下的格子（提示）只有唯一解，就足以代表整个盘面。4 个格子最多只有
4⁴ = 256 种组合，比 288 少，所以无论选哪 4 格，总有几个盘面在这 4 格上
长得一样（最好的选法也只能区分 148 个）。5 格就可以：从 16 格里选 5 格共有
4368 种选法，其中恰好 32 种（称为*模板*）能把 288 个盘面全部区分开。每个
模板都是在某个宫里取 3 格，再在对角的宫里取一条对角线上的 2 格，就像 logo
里那样：

```
     盘面                 模板                线上

  1 2 │ 3 4           1 2 │ · ·
  3 4 │ 1 2           3 · │ · ·           1 2 3 4 1
  ────┼────    ──►    ────┼────    ──►    5 个提示，各 2 bit：
  2 1 │ 4 3           · · │ 4 ·           一个 10 bit 符号
  4 3 │ 2 1           · · │ · 1
```

**3. 一个字节占 10 bit。** 每个提示是 4 个值之一，即 2 bit，所以一个字节
变成 5 个提示、10 bit：数据量的 1.25 倍，每 4 个符号恰好打包成 5 个字节。
接收方查表即可还原，并不需要真的去解数独。直接写出提示的方式不可能更省：
数独规则排除了大部分取值组合，被排除的部分就是冗余。

**4. 四分之三的取值是填充。** 10 bit 共有 1024 种取值，一个模板下只有
288 种对应盘面，其中只有 256 种对应字节。其余 768 种没有任何含义：填充
可以是其中任意一个，放在任意位置，接收方直接跳过。

**握手是一段文本。** 握手时每个提示是一个字符，`0x40 | 值<<4 | 格`：一个
字母或 ``@[\]^_`{|}~`` 之一；填充则是空格、数字或其他标点。一个字节用
4 个提示表示，这 4 个提示只在它的盘面里同时出现，所以握手消息读起来就像
一行杂乱的文字。

**密钥决定码表：** 每个字节对应哪个盘面，每段符号使用哪个模板。每个会话、
每个方向都不同。

**这不是加密。** 无论码表多么保密，把每个字节换成一个盘面都只是替换，
足够多的已知明文就能把它还原出来。tsudoku 让流量看起来像谜题，保密要靠
到目标的 TLS。详见[安全](#安全)。

## 构建

```sh
make                       # 或 go build ./cmd/tsudoku；需要 Go 1.26 及以上
./tsudoku keygen
```

`make release` 为 Linux、macOS、Windows 的 amd64 与 arm64 构建，输出到
`dist/`；`make test` 运行测试。在 Docker 中运行服务端见 [Docker](#docker)。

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
  "httpht": {"enable": true}
}
```

| 字段 | 默认 | |
|---|---|---|
| `listen` | | TCP 与 UDP 地址 |
| `private-key` | | 服务端私钥 |
| `users` | | 用户，见用户 |
| `fallback` | 必填 | 握手失败的连接交给谁 |
| `udp` | `true` | 在同一端口提供原生 UDP |
| `httpht.enable` | `false` | 在同一端口提供 httpht |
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
| `server` | | 服务端 `host:port`，或 `httpht.host` 实际拨号的地址 |
| `server-key` | | 服务端公钥；有它即为客户端配置 |
| `private-key` | | 用户私钥 |
| `listen` | `127.0.0.1:1080` | SOCKS5（TCP 与 UDP）和 HTTP 代理，同一端口 |
| `udp` | `true` | 原生 UDP；`false`：UDP 走 TCP 会话 |
| `httpht.enable` | `false` | 经 httpht 连接 |
| `httpht.host` | `http://server` | httpht 的 URL 前缀 |
| `conns` | `2` | 连接池中的会话数 |
| `mode` | `pac` | `pac`、`global` 或 `direct` |
| `rules` | 中国大陆列表 | 见分流 |
| `dns` | 见 DNS | DNS over HTTPS 服务器 |
| `padding-rate` | `0` | 每个数据单元的填充量，取值 `[0, 1]` |
| `log` | `info` | `error`、`warn`、`info` 或 `debug`，见日志 |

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
| `TSUDOKU_UDP` | `true` | `udp` |
| `TSUDOKU_HTTPHT` | `false` | `httpht.enable` |
| `TSUDOKU_PADDING` | `0` | `padding-rate` |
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
`"mode": "global"`。

用 `--network host` 时服务端监听宿主机的端口。用 `-p` 时，TCP 与 UDP 映射
同一端口：`-p 443:443/tcp -p 443:443/udp`。

## 日志

两端都把日志写到标准错误，一个事件一行，主语在前，以 `›` 隔开：

```
2026-11-07 15:04:05  INFO   server listening on [::]:443 · tcp+udp · 2 users · fallback https://www.example.com
2026-11-07 15:04:09  DEBUG  alice › 203.0.113.9:40112 · tcp example.com:443
2026-11-07 15:04:09  DEBUG  127.0.0.1:53122 › tcp github.com:443 → proxy
```

在终端中，时间变暗、级别着色、主语加粗，分流结果按去向着色，设置了
`NO_COLOR` 时除外；写入文件或 journald 时为纯文本。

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
[docs/protocol.zh_CN.md](docs/protocol.zh_CN.md#威胁模型) 中的威胁模型。

## 许可证

Copyright (C) 2026 saba

tsudoku 是自由软件：你可以依据自由软件基金会发布的 GNU 通用公共许可证
第 3 版，或（由你选择）任何更新的版本，再分发和/或修改它。见
[LICENSE](LICENSE)。
