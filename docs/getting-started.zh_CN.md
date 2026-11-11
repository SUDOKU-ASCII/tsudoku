# 入门

<p align="center"><a href="getting-started.md">English</a> · <a href="../README.zh_CN.md">README</a> · <a href="configuration.zh_CN.md">配置</a> · <a href="protocol.zh_CN.md">协议规范</a></p>

本文一步步搭建服务端与客户端，并说明 HTTP API。各配置字段的含义见
[配置](configuration.zh_CN.md)。

- [安装](#安装)
- [密钥](#密钥)
- [服务端](#服务端)
- [客户端](#客户端)
- [多用户](#多用户)
- [选择 fallback](#选择-fallback)
- [链式代理](#链式代理)
- [经 CDN 使用 httpht](#经-cdn-使用-httpht)
- [暴露家里的网络](#暴露家里的网络)
- [Docker](#docker)
- [面板](#面板)
- [API 参考](#api-参考)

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

在 Docker 中运行服务端见 [Docker](#docker)。

## 密钥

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

用户可以在自己的机器上运行 keygen，只把凭据发来，私钥就不会离开那台机器。
为什么不共享任何秘密，见[配置](configuration.zh_CN.md#密钥)。

## 服务端

在 203.0.113.7 上的服务端，`server.json`：

```json
{
  "listen": ":443",
  "private-key": "服务端私钥",
  "users": [
    {"alias": "alice", "key": "alice 的凭据", "bandwidth": [100, 20], "data": 500}
  ],
  "fallback": "www.example.com:443"
}
```

在防火墙放行 443 端口的 TCP 与 UDP，然后运行：

```sh
tsudoku -c server.json
```

alice 可用下行 100 Mbit/s、上行 20 Mbit/s，每月 500 GB。握手失败的连接，
例如浏览器的，会到达 `www.example.com:443`。

## 客户端

在 alice 的机器上，`client.json`：

```json
{
  "listen": "127.0.0.1:1080",
  "server": "203.0.113.7:443",
  "server-key": "服务端公钥",
  "private-key": "alice 的私钥"
}
```

```sh
tsudoku -c client.json
```

`127.0.0.1:1080` 是同一端口上的 SOCKS5 与 HTTP 代理。把应用或系统的代理
设为它：

```sh
export https_proxy=http://127.0.0.1:1080 http_proxy=http://127.0.0.1:1080
curl -x socks5h://127.0.0.1:1080 https://www.example.com
```

客户端默认 `pac` 模式：中国大陆直连，其余走服务端。`"mode": "global"`
则全部走服务端；其他地区的规则见[配置](configuration.zh_CN.md#分流)。

客户端配置也可以链接的形式发出。链接含有私钥，须私下发送：

```sh
tsudoku link -c client.json       # 打印 tsudoku://…
tsudoku -link 'tsudoku://…'       # 运行链接对应的客户端
```

## 多用户

对每个用户：

1. 运行 `tsudoku keygen`，或由用户自己运行并发来凭据。
2. 把凭据加入服务端的 `users`，并起一个用于日志的别名：
   `{"alias": "carol", "key": "carol 的凭据"}`。
3. 给用户一份客户端配置，或其链接（`tsudoku link -c carol.json`）。
4. 重启服务端；用户在启动时读取。

吊销用户就设 `"blocked": true` 或删除该项；换密钥就替换凭据。用量按凭据
记录在 `server.json` 旁的 `server.usage.json` 中。

## 选择 fallback

fallback 是非用户在这个端口上看到的东西：

| `fallback` | 端口看起来像 |
|---|---|
| `www.example.com:443` 或 `https://www.example.com` | 该网站，包括 TLS |
| `127.0.0.1:8080` | 本机 Web 服务 |
| `127.0.0.1:22` | 端口转发：SSH |
| `203.0.113.8:443` | 链式：下一跳代理，由它自己回应探测 |

同一台机器上你自己运行的网站最为一致：地址、证书与页面互相吻合。

## 链式代理

服务端的 fallback 若是另一个 tsudoku 服务端，它就把那个服务端的客户端转发
过去，无需它们的密钥：

```
客户端 ──► A（203.0.113.7）──fallback──► B（203.0.113.8）──► 互联网
```

服务端 A，有它自己的用户：

```json
{
  "listen": ":443",
  "private-key": "A 的私钥",
  "users": [{"alias": "alice", "key": "A 上的用户凭据"}],
  "fallback": "203.0.113.8:443"
}
```

B 的客户端连接 A，用 B 的公钥；原生 UDP 过不了 fallback，所以 UDP 走 TCP
会话：

```json
{
  "server": "203.0.113.7:443",
  "server-key": "B 的公钥",
  "private-key": "B 上的用户私钥",
  "udp": "off"
}
```

它的流量从 B 出去，计入它在 B 上的配额。

## 经 CDN 使用 httpht

服务端设 `"httpht": {"enable": true}`。把一个 CDN 域名（这里是
`cdn.example.com`）回源到服务端的端口，并关闭响应缓冲。客户端：

```json
{
  "httpht": {"enable": true, "host": "https://cdn.example.com:443/any/prefix"},
  "server": "104.16.1.1:443",
  "server-key": "服务端公钥",
  "private-key": "用户私钥"
}
```

`server` 是实际拨号的 CDN 地址，例如优选 IP；不填则拨 `cdn.example.com`。
`"udp": "force"` 走 HTTP/3。

## 暴露家里的网络

家里的客户端可以把所在网络的服务暴露在服务端的一个端口上，即反代端口，
家里无需开放端口：

```
浏览器、ssh、Minecraft ──► 203.0.113.7:8080 ══ tsudoku ══ 家里的客户端 ──► 192.168.1.1:80
```

服务端开一个反代端口，并允许该用户使用的名字：

```json
{
  "listen": ":443",
  "reverse": ":8080",
  "private-key": "服务端私钥",
  "users": [
    {"alias": "home", "key": "用户凭据",
     "expose": ["/music", "/luci", "ssh", "minecraft"]}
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
    "/luci": "http://192.168.1.1/",
    "ssh": "192.168.1.10:22",
    "minecraft": "192.168.1.20:25565"
  }
}
```

| 访客 | 到达 |
|---|---|
| `http://203.0.113.7:8080/music/` | Navidrome，需设 `ND_BASEURL=/music` |
| `http://203.0.113.7:8080/luci/` | OpenWrt 的 LuCI |
| `ssh -p 8080 user@203.0.113.7` | SSH 服务器 |
| Minecraft，服务器地址 `203.0.113.7:8080` | Minecraft 服务器 |

Navidrome 可以告诉它路径；LuCI 不能，所以写成 URL，由家里的客户端原样
挂载在 `/luci` 下。

在服务端防火墙放行 8080/tcp。反代端口是明文 HTTP：不要在不可信的网络上
经它向 HTTP 服务发送密码。名字如何匹配见[配置](configuration.zh_CN.md#反向代理)，
挂载做不到的事见[挂载](configuration.zh_CN.md#挂载)。

## Docker

镜像运行服务端。首次启动时由环境变量写出配置，此后每次启动都为每个用户打
印一条链接：

```sh
docker build -t tsudoku .         # 或 make docker
docker run -d --name tsudoku --restart unless-stopped --network host \
  -v tsudoku:/etc/tsudoku \
  -e TSUDOKU_FALLBACK=www.example.com:443 \
  -e TSUDOKU_HOST=203.0.113.7 \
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
同一端口：`-p 443:443/tcp -p 443:443/udp`。要开启用户 API，在
`/etc/tsudoku/server.json` 中加上 `api` 并重启。

## 面板

客户端提供 mihomo（Clash.Meta）的 API，因此为它做的面板可直接用于 tsudoku：
[zashboard](https://github.com/Zephyruso/zashboard)、
[metacubexd](https://github.com/MetaCubeX/metacubexd) 与
[Yacd-meta](https://github.com/MetaCubeX/Yacd-meta)。它们显示连接、流量、
规则与日志，可切换模式、选择全局模式的去向、测试延迟。

在 `client.json` 中加上 `api`：

```json
"api": {"listen": "127.0.0.1:9090", "secret": "一串足够长的随机字符", "ui": "/opt/zashboard"}
```

`secret` 可选，但能使用 API 的人能看到客户端访问的每个网站，并能关闭其
连接；不设 secret 时，这就是能访问到该地址的任何人，包括你浏览器里的网页。
`openssl rand -hex 16` 可生成一个。`ui` 可选，是面板文件所在目录，在
`/ui/` 提供：

```sh
curl -LO https://github.com/Zephyruso/zashboard/releases/latest/download/dist.zip
unzip dist.zip && mv dist /opt/zashboard
```

然后打开 `http://127.0.0.1:9090/ui/`，填入地址 `http://127.0.0.1:9090` 与
secret。zashboard 也接受写在 URL 中：

```
http://127.0.0.1:9090/ui/#/setup?hostname=127.0.0.1&port=9090&secret=一串足够长的随机字符
```

在线托管的面板，如 `https://board.zash.run.place` 或
`https://yacd.metacubex.one`，在 Chrome 与 Firefox 中无需 `ui` 即可使用，
前提是 API 在 `127.0.0.1` 上；HTTPS 页面不能调用其他地址上的明文 HTTP API，
因此 API 在局域网上时，用 `ui` 提供面板，并从 API 自己的地址打开。

tsudoku 在面板中的对应：

| 面板 | tsudoku |
|---|---|
| 模式 `rule` | `pac` |
| 模式 `global`、`direct` | 相同 |
| 以 `server` 命名、类型为 `Tsudoku` 的代理 | 走服务端 |
| `DIRECT`、`REJECT` | 直连、拒绝 |
| 代理组 `GLOBAL` | 全局模式的去向：服务端（默认）、`DIRECT` 或 `REJECT` |
| 规则 `Local` | 本地网络与名字，总是直连 |
| 每个列表一个规则集，如 `ads` | `rules` 中的一个列表，或同一动作的单条规则 |
| 规则 `Match` | 模式的默认去向：`pac` 下为服务端，`global` 下为 `GLOBAL` |

经 API 能改的只有模式、日志级别与 `GLOBAL` 的选择，且都不写入
`client.json`：重启即回到配置文件。规则不能禁用，也没有 TUN、代理提供者
和配置重载。

服务端经自己的只读 API 提供各用户的用量与速度。在 `server.json` 中加上：

```json
"api": {"listen": "127.0.0.1:9091", "secret": "一串足够长的随机字符"}
```

在服务端上读取，或在别处经 SSH 隧道读取
（`ssh -L 9091:127.0.0.1:9091 203.0.113.7`）：

```sh
curl -H 'Authorization: Bearer 一串足够长的随机字符' http://127.0.0.1:9091/users
```

## API 参考

### 通用

- 设置了 secret 时，每个请求都带它：`Authorization: Bearer SECRET`；CORS
  预检请求与客户端的 `/ui/` 除外。WebSocket 也可以用 `?token=SECRET`。不带
  则得到 `401 {"message": "Unauthorized"}`。未设置 secret 时不拒绝任何请求。
- 任何来源都可调用 API（`Access-Control-Allow-Origin: *`，并允许私有网络
  访问）：保护它的是 secret。
- 请求与应答体为 JSON。出错时为 `{"message": "…"}`，状态码 4xx 或 5xx；
  修改成功时为 `204 No Content`。
- 流：请求 WebSocket 时为 JSON 文本消息的 WebSocket，否则为分块传输的
  JSON 行，每条消息一行。
- 接受 `?interval=毫秒` 的流以此为周期，默认 1000，至少 100。
- 字节数单位为字节，速度为字节每秒，时间为 RFC 3339。

```sh
S='Authorization: Bearer SECRET'
curl -H "$S" http://127.0.0.1:9090/configs
curl -H "$S" -X PATCH -d '{"mode": "global"}' http://127.0.0.1:9090/configs
curl -H "$S" -N http://127.0.0.1:9090/traffic          # 每秒一行
websocat 'ws://127.0.0.1:9090/logs?level=debug&token=SECRET'
```

### 客户端

| 请求 | 应答 |
|---|---|
| `GET /` | `{"hello": "tsudoku"}` |
| `GET /version` | `{"version": "tsudoku 版本", "meta": true}` |
| `GET /configs` | 设置，见下 |
| `PATCH /configs` | 修改 `mode` 与 `log-level` |
| `GET /proxies` | `{"proxies": {名字: 代理, …}}` |
| `GET /proxies/{name}` | 一个代理 |
| `PUT /proxies/GLOBAL` | `{"name": 名字}`：全局模式的去向 |
| `GET /proxies/{name}/delay` | 测试一个代理：`{"delay": 毫秒}` |
| `GET /group` | `{"proxies": [GLOBAL]}` |
| `GET /group/GLOBAL` | 代理 `GLOBAL` |
| `GET /group/GLOBAL/delay` | 同时测试其成员：`{名字: 毫秒, …}` |
| `GET /rules` | `{"rules": [规则, …]}` |
| `GET /providers/rules` | `{"providers": {名字: 提供者, …}}`：下载的列表 |
| `PUT /providers/rules/{name}` | 立即下载一个列表 |
| `GET /providers/proxies` | `{"providers": {}}` |
| `GET /connections` | 连接，见下；WebSocket 则持续推送，`?interval=` |
| `DELETE /connections` | 关闭所有连接 |
| `DELETE /connections/{id}` | 关闭一个连接 |
| `GET /traffic` | 流，每秒：`{"up", "down", "upTotal", "downTotal"}` |
| `GET /memory` | 流，每秒：`{"inuse": 字节, "oslimit": 0}` |
| `GET /logs` | 日志行的流，`?level=`、`?format=structured` |
| `POST /cache/dns/flush` | 清空 DNS 缓存 |
| `GET /ui/` | `api.ui` 中的文件，无需 secret |

**`GET /configs`**

```json
{
  "mode": "rule", "mode-list": ["rule", "global", "direct"],
  "log-level": "info",
  "mixed-port": 1080, "port": 0, "socks-port": 0, "redir-port": 0, "tproxy-port": 0,
  "allow-lan": false, "bind-address": "127.0.0.1",
  "ipv6": false, "tun": {"enable": false}
}
```

`mixed-port` 与 `bind-address` 取自 `listen`，`allow-lan` 表示是否监听
环回以外的地址；客户端只有一个端口，其余端口为 `0`。

**`PATCH /configs`** 接受 `{"mode": "rule" | "global" | "direct"}`（或
`pac`）、`{"log-level": "error" | "warning" | "info" | "debug" |
"silent"}`，或二者兼有。其他字段一律 `400`：它们由配置文件决定。`silent`
即 `error`，tsudoku 最少的日志。首次切换到 `rule` 时下载列表。

**代理**

```json
{
  "name": "203.0.113.7:443", "type": "Tsudoku",
  "alive": true, "udp": true,
  "history": [{"time": "2026-11-10T21:43:40+08:00", "delay": 265}]
}
```

`type` 为 `Tsudoku`（服务端，以 `server` 命名）、`Direct`、`Reject`，或
`Selector`（`GLOBAL`），后者另有 `"all": [服务端, "DIRECT", "REJECT"]` 与
`"now"`。`history` 保存最近 10 次测试，失败的 `delay` 为 `0`；`alive` 表示
最近一次是否通过。`xudp`、`tfo`、`hidden`、`icon`、`extra` 总是 `false`、
`""` 或 `{}`。

**延迟测试**：`?url=URL&timeout=毫秒`，以及 mihomo 写法的 `&expected=`
（`204`、`200/204`、`200-299`）。测试是经该代理对 `url` 发出的 `HEAD`
请求，含建立连接的时间：经服务端，或用客户端的 DNS 直连，`REJECT` 则不发。
测试 `GLOBAL` 即测试它选中的代理。应答为 `{"delay": 毫秒}`；超时为 `504`，
其他失败或状态码不符为 `503`。代理组测试只返回通过的成员。

**规则**

```json
{"index": 1, "type": "RuleSet", "payload": "ads", "proxy": "REJECT", "size": 976,
 "extra": {"disabled": false}}
```

规则按尝试的顺序排列：`Local`，各列表与单条规则，最后是 `Match`。
`payload` 是列表名：`ads`；URL 列表取 URL 的最后一段，如 `direct.txt`；
`rules` 中的单条规则按动作归为 `inline-direct`、`inline-proxy` 与
`inline-reject`。`size` 是条目数，`Local` 与 `Match` 为 `-1`。`global` 与
`direct` 模式下，拒绝规则以外的都是 `disabled`。

**规则提供者**

```json
{"name": "direct.txt", "type": "Rule", "vehicleType": "HTTP", "behavior": "classical",
 "format": "text", "ruleCount": 117893, "updatedAt": "2026-11-10T09:12:01+08:00",
 "url": "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/direct.txt"}
```

`updatedAt` 是列表上次下载的时间，从未下载则为零时间。
`PUT /providers/rules/{name}` 立即下载，完成后才应答，失败则为 `503` 并
附错误。

**`GET /connections`**

```json
{
  "uploadTotal": 7165, "downloadTotal": 17288, "memory": 12167432,
  "connections": [{
    "id": "4c0e8a9e-…", "start": "2026-11-10T21:45:02+08:00",
    "upload": 325, "download": 4120,
    "chains": ["203.0.113.7:443", "GLOBAL"], "rule": "Match", "rulePayload": "",
    "metadata": {
      "network": "tcp", "type": "Socks5",
      "sourceIP": "127.0.0.1", "sourcePort": "53122",
      "host": "www.example.com", "destinationIP": "", "destinationPort": "443",
      "inboundIP": "127.0.0.1", "inboundPort": "1080", "inboundName": "tsudoku",
      "dnsMode": "normal", "process": "", "processPath": "", "specialRules": "", "sniffHost": ""
    }
  }]
}
```

- `upload` 与 `download` 是应用发送与接收的字节；两个总数是客户端启动以来
  所有连接之和。
- `type` 为 `Socks5`、`HTTP`，或 `HTTPS`（`CONNECT`）。`host` 是以域名
  给出的目标，`destinationIP` 是以地址给出的目标。
- `chains` 是连接的去向，若由全局模式选择则其后为 `GLOBAL`。`rule` 为
  `Local`；`RuleSet`，列表名在 `rulePayload` 中；或 `Match`，即由模式决定。
- 一个 SOCKS5 UDP 关联，每条去向各算一个连接，以该去向的第一个目标显示。

**`GET /traffic`** 每秒发送上一秒的字节数 `up` 与 `down`，以及启动以来的
总数 `upTotal` 与 `downTotal`，计法同 `/connections`。

**`GET /logs`** 对 `?level=`（默认 `info`）及以上的每一行发送
`{"type": 级别, "payload": 行}`。`?format=structured` 则发送
`{"time": "15:04:05", "level": 级别, "message": 行, "fields": []}`。级别为
`error`、`warning`、`info`、`debug` 与 `silent`。以 `debug` 订阅时，无论
`log` 设为什么都能收到 debug 行；这些行只在有人订阅时才生成。

### 服务端

| 请求 | 应答 |
|---|---|
| `GET /` | `{"hello": "tsudoku"}` |
| `GET /version` | `{"version": "tsudoku 版本"}` |
| `GET /users` | `{"users": [用户, …]}`，按配置顺序；WebSocket 则持续推送，`?interval=` |
| `GET /users/{name}` | 一个用户，按别名或十六进制 UID；没有则 `404` |
| `GET /traffic` | 流，每秒：全体用户的 `{"up", "down", "upTotal", "downTotal"}` |

**用户**

```json
{
  "alias": "alice", "uid": "85bd1ea0103e43bc", "blocked": false,
  "bandwidth": [100, 20], "quota": 500000000000,
  "month": "2026-11", "used": 24453,
  "down": 17288, "up": 7165, "downSpeed": 11237, "upSpeed": 5387,
  "sessions": 2, "expose": ["/music"], "exposed": ["/music"]
}
```

| 字段 | |
|---|---|
| `alias`、`uid` | 用户别名，及其凭据的 UID |
| `blocked` | 配置中的 `blocked` |
| `bandwidth` | `[下行, 上行]`，单位 Mbit/s；`0` 为不限 |
| `quota` | 每月字节数；`0` 为不限 |
| `month`、`used` | 配额所在的月份，及当月已用字节，双向合计 |
| `down`、`up` | 服务端启动以来发往与来自该用户的字节 |
| `downSpeed`、`upSpeed` | 上一秒内的字节每秒 |
| `sessions` | 当前打开的会话：TCP、httpht 与原生 UDP |
| `expose` | 该用户可暴露的名字 |
| `exposed` | 该用户的客户端当前暴露的名字 |

所有计数都是线上字节，含填充与分帧，与配额的计法相同。`/traffic` 中，
`up` 是从用户到服务端，`down` 是从服务端到用户。API 不修改任何东西：用户
仍在 `server.json` 中编辑。
