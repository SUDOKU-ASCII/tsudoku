# tsudoku 协议，第 1 版

[English](protocol.md)

本文档是规范性的。关键词 MUST（必须）、SHOULD（应当）和 MAY（可以）的含义同
RFC 2119。标为*参考说明*的段落描述参考实现自行做出、对端无需复现的选择。
如与英文原版有出入，以英文原版为准。

目录：概览 · 记号 · 数独 · 字节流 · ASCII 编码 · 紧凑编码 · 数据报编码 · 填充 ·
密钥 · 握手 · 会话 · tsumux · 代理 · UDP · httpht · 版本 · 威胁模型 · 测试向量。

## 概览

客户端与服务端之间除密钥外不共享任何东西：服务端有一对静态 X25519 密钥
`s, S`，每个用户有一对密钥 `u, U`。客户端知道 `S` 和 `u`；服务端知道 `s`，
以及每个用户的凭据 `uid | U`。

```
TCP     client hello (ASCII) | packed c2s ...       一个端口同时提供
        server hello (ASCII) | packed s2c ...       TCP、UDP 与 httpht
        └ tsumux 帧：流（TCP）、数据报流（UDP over TCP）

UDP     client hello（ASCII，一个数据报），之后是数据报编码的数据报
        server hello（ASCII，一个数据报），之后是数据报编码的数据报
        └ QUIC 包：每个 UDP 关联一条流

httpht  上述 TCP 字节流，由 HTTP POST 请求承载
```

线上的一切都是数独符号：握手期间是提示（ASCII），之后是紧凑的 10 bit 符号。
客户端总是先发言，且从不等待服务端就发送数据（0-RTT）。服务端无法验证收到
的内容时，自己绝不回应：它把连接交给一个 fallback 服务。

## 记号

`|` 表示拼接。`uint16be(x)` 与 `uint64be(x)` 为大端序。`[a, b)` 为左闭右开
区间。`H` 为 SHA-256。密钥与凭据写作其原始字节的无填充 base64url（密钥 32
字节，凭据 40 字节）。

## 数独

盘面（grid）是一个已填满的 4×4 数独；格 `i ∈ [0, 16)` 位于第 `i/4` 行、第
`i%4` 列，取值属于 `[0, 4)`。每行、每列和四个 2×2 宫都恰好包含每个值一次。

`Grids` 按规范顺序列出全部 288 个盘面：深度优先搜索，按 0..15 的顺序填格，
每格按 0..3 升序尝试取值。

模板（template）是五个格的集合 `T = (c0 < c1 < c2 < c3 < c4)`。盘面 `g`
经 `T` 投影得到 10 bit 值

    project(g, T) = g[c0] | g[c1]<<2 | g[c2]<<4 | g[c3]<<6 | g[c4]<<8

若全部 288 个盘面的投影两两不同，则该模板是通用的。通用模板恰有 32 个。
`Templates` 按 `(c0, ..., c4)` 的字典序列出它们。

## 字节流

码表由密钥经一条确定性字节流派生。每个实现都 MUST 逐位复现它：

    k       = HMAC-SHA256(key, label)
    block_i = HMAC-SHA256(k, uint64be(i)),  i = 0, 1, 2, ...

各块依次拼接，按大端序读作 `uint32` 值。

- `Intn(n)` 取一个值 `v`，若 `v < 2^32 − (2^32 mod n)` 则接受，否则重取，
  返回 `v mod n`。当 `2^32 mod n = 0` 时，每次都接受。
- `Perm(n)` 从 `p = [0, 1, ..., n−1]` 开始，`i` 从 `n−1` 递减到 1，将
  `p[i]` 与 `p[Intn(i+1)]` 交换。

## ASCII 编码

ASCII 编码只承载握手。其码表以 `S` 的原始 32 字节为密钥。客户端到服务端的
标签为 `"tsudoku ascii up"`，服务端到客户端为 `"tsudoku ascii down"`。

`perm = Perm(288)` 取自字节流。字节 `b` 对应盘面 `Grids[perm[b]]`；盘面
`perm[256..287]` 不承载字节。

格 `c` 上值为 `v` 的提示是字节 `0x40 | v<<4 | c`。提示 `0x7F`（格 15 上的
值 3）以 `'\n'`（0x0A）发送。一个字节以四个位于不同格的提示发送，顺序任意，
这四个格上的值必须只在该字节的盘面中同时出现。编码器 SHOULD 在所有这样的
四元组中均匀随机地选取一个，并 SHOULD 打乱四个提示的顺序。填充字节为
`0x20..0x3F`，可以出现在任何提示之前。

解码器：

- 跳过填充；
- 把 `'\n'` 与 `0x7F` 都当作提示 `0x7F`；
- 对每组四个提示，求各自盘面集合的交集。

结果 MUST 恰为一个盘面，且该盘面 MUST 承载一个字节。任何其他输入字节都是
错误。线上每个字节都是可打印 ASCII 或 `'\n'`。

## 紧凑编码

紧凑编码在握手之后承载 TCP 会话的每个方向。其码表来自两条字节流（密钥见
握手一节）：

- 映射流：该方向的会话密钥（上行 `c2s`，下行 `s2c`），标签为
  `"tsudoku packed up"` 或 `"tsudoku packed down"`；
- 模板流：`c2s`，标签为 `"tsudoku packed templates"`，两个方向共用。

线上是一串 5 字节的组。一组按小端序读作 40 bit 整数，包含四个 10 bit 符号；
符号 `k` 为第 `10k..10k+9` 位。

码表派生：

1. 映射流：`grid = Perm(288)`。字节 `b ∈ [0, 256)` 对应盘面下标
   `grid[b]`；`grid[256..287]` 为备用盘面。
2. 模板流：依次为每个纪元（epoch）取一对值：`up = Intn(32)`，然后
   `down = (up + 1 + Intn(31)) mod 32`。上行使用模板 `up`，下行使用模板
   `down`，因此同一纪元内两个方向从不共用模板。

一个纪元为连续 16384 个符号（含填充），从该方向的第一个符号开始计数。在使用
模板 `t` 的纪元内，字节 `b` 是符号

    project(Grids[grid[b]], Templates[t])

其余 768 个符号值是填充：没有任何盘面投影到的 736 个值，加上 32 个备用盘面。
解码器 MUST 跳过填充。

编码器 MUST 让每次写入都结束在完整的组上，用填充补满最后一组。因此每次写入
在线上都是自包含的。编码器 SHOULD 从这 768 个值中均匀地抽取填充符号。

## 数据报编码

数据报编码承载原生 UDP。每个数据报都能独立解码，无论之前丢失或乱序了什么。
它的字节流与紧凑编码相同，只是标签中的 `"packed"` 换成 `"datagram"`。

码表派生：

1. 映射流：`grid = Perm(288)`，同紧凑编码。
2. 模板流：按紧凑编码的方式取模板对：先是基础模板，然后对 `s = 0..255`
   依次取模板 `sel[s]`。

一个数据报由一个或多个完整的组构成。第一个符号是选择符：字节 `s` 在基础模板
下的符号，`s` 由发送方均匀随机选取。之后的每个符号都是模板 `sel[s]` 下的
数据或填充，符号定义同紧凑编码。

出现以下任一情况时，接收方 MUST 丢弃该数据报：

- 长度为零，或不是 5 的倍数；
- 选择符不是基础纪元下的数据符号。

数据报的明文是其中依次排列的数据字节。

## 填充

`padding-rate` `r ∈ [0, 1]` 是本地设置，两端无需一致。编码器 SHOULD 平均
每个数据单元输出 `r` 个填充单元，位置随机。ASCII 编码的单元是提示，紧凑
编码与数据报编码的单元是符号。为对齐组而强制加入的填充计入 `r`。

*参考说明。* 参考实现的填充器把第 `m` 个填充放在它自己的数据单元窗口
`(m/r, (m+1)/r]` 中一个均匀随机的位置。因此位置是随机的，而数量与 `r` 的
偏差从不超过一个。随机性来自以操作系统随机数为种子的快速非密码学生成器；
它只在对端无需复现的选项之间做选择。

## 密钥

- `uid = H(u)[:8]`，即用户原始私钥的 SHA-256 的前 8 字节。只有用户自己能
  算出它。
- `credential = base64url(uid | U)`，服务端为用户保存的条目。

## 握手

握手遵循 Noise 的对称状态。令 `protocol` 为 ASCII 字符串 `"tsudoku/1"`。

    h = ck = H(protocol | S)
    absorb(x):    h = H(h | x)
    mix(dh):      prk = HKDF-Extract(salt = ck, ikm = dh)
                  ck  = HKDF-Expand(prk, "ck", 32)
                  returns HKDF-Expand(prk, "k", 32)
    key(label)  = HKDF-Expand(ck, label, 32)        (ck used as the PRK)
    xor(k, l, x)= x XOR SHAKE256(l | k)[:len(x)]
    tag(k, x)   = HMAC-SHA256(k, h | x)[:16]

`DH` 为 X25519。DH 输出全零时，握手 MUST 失败。

**扩展**是 `type(1) | len(1) | value` 形式的记录。类型 0 为填充，其值为任意
字节。接收方 MUST 忽略未知类型。发送方 SHOULD 加入一条随机长度的填充记录。

**Client hello。** 客户端生成临时密钥对 `e, E`，然后：

    absorb(E);                k1 = mix(DH(e, S))
    body  = uint64be(unix_ms) | extensions
    head  = xor(k1, "head", uid | uint16be(len(body)));   absorb(head)
    k2    = mix(DH(u, S))
    body' = xor(k2, "body", body);  t1 = tag(k2, body');  absorb(body' | t1)
    c2s   = key("c2s")
    message = E | head | body' | t1

**服务端检查。** 服务端读取 42 字节，派生 `k1` 并解开 `head` 的掩码。除非
以下各项全部满足，否则握手失败：

- `uid` 对应某个用户；
- `8 ≤ len(body) ≤ 1024`；
- `t1` 验证通过；
- `|now − unix_ms| ≤ 2 min`；
- `E[:16]` 至少在最近 4 分钟内未出现过。重放缓存 MUST 覆盖整个时间窗。

**Server hello。** 服务端生成 `f, F`，然后：

    absorb(F);  mix(DH(f, E));  k3 = mix(DH(f, U))
    head  = xor(k3, "head", uint16be(len(ext)));  absorb(head)
    ext'  = xor(k3, "body", ext);  t2 = tag(k3, ext');  absorb(ext' | t2)
    s2c   = key("s2c")
    message = F | head | ext' | t2

客户端要求 `len(ext) ≤ 1024` 且 `t2` 有效。注意上面吸收（absorb）的
`body'` 与 `ext'` 是掩码后的字节。

**性质。**

- 只有持有 `s` 者能生成 `t2`，只有持有 `u` 者能生成 `t1`。
- `c2s` 与 `s2c` 依赖临时 DH 结果：`c2s` 依赖 `DH(e, S)`，`s2c` 还依赖
  `DH(f, E)` 与 `DH(f, U)`。
- 字段与长度都经过掩码，所以 hello 中除了字母表以外没有任何固定之处。

**编码。** Client hello 用上行码表做 ASCII 编码，server hello 用下行码表。
每个 hello 之后紧跟该方向的紧凑字节流。

## 会话

在 TCP 上：

1. 客户端在一次写入中发送 hello 及其最初的紧凑字节（0-RTT）。
2. 客户端在第一次读取时验证 server hello。验证失败则会话结束。
3. 服务端在一次写入中发送 hello 及其最初的紧凑字节，所以它在线上的第一批
   字节的时机由其数据决定。

握手失败的服务端 MUST NOT 发送任何自己的内容。它 SHOULD 把连接交给
fallback（一个由运营者选定的服务），重放至今收到的每个字节，并双向转发其余
内容，使探测者只会与 fallback 对话。

*参考说明。* 参考服务端在以下情况判定握手失败：遇到第一个不属于 ASCII
字母表的字节（TLS 记录的第一个字节、HTTP 请求的第一个 `'\r'`）；hello
验证失败；1 s 内没有第一个字节（等待服务端先开口的客户端，例如 SMTP 或
SSH，会听到 fallback 的问候）；3 s 没有后续输入；总计 30 s；或输入达 16 KiB。
它要求配置 fallback，这样就不会有任何服务端以所有服务端共有的方式回应探测。
fallback 是 `host:port`，或 `http://`、`https://` URL，后者指同一个
`host:port`（默认端口 80 或 443）；无论哪种，连接都按原始字节转发，所以
fallback 可以是网站、端口转发或链中的下一跳代理。被封禁或流量配额用尽的
用户在验证通过之后以同样的方式握手失败；原生 UDP 的 hello 也是如此，它得
不到回复。

紧凑字节流承载 tsumux。

## tsumux

tsumux 是一串帧：

    type(1) | stream id(4, big endian) | length(2, big endian) | payload

`length ≤ 16384`。更大的长度是协议错误。协议错误会结束会话。

| type | 名称   | payload                          |
|------|--------|----------------------------------|
| 0x00 | data   | 流的字节                         |
| 0x01 | open   | kind(1) \| address               |
| 0x02 | fin    | 无：发送方不再写入               |
| 0x03 | reset  | 无：流双向中止                   |
| 0x04 | window | uint32be 额度增量                |
| 0x05 | dgram  | 一个数据报                       |
| 0x06 | ping   | 8 字节，在 pong 中回显           |
| 0x07 | pong   | 对应 ping 的 payload             |

- **类型。** 0x08..0x7F 保留；收到即为协议错误。0x80..0xFF 为扩展；不认识的
  接收方 MUST 跳过。
- **流 id。** 只有客户端打开流，使用从 1 开始、每次加 2 的奇数 id。偶数 id
  保留给以后版本中服务端打开的流。ping 与 pong 使用 id 0。对已在使用的 id、
  偶数 id 发送的 open 帧，或 payload 为空的 open 帧，是协议错误。发往未知
  id 的帧被忽略，因为它们会与关闭操作竞争。
- **种类。** 0 是到 open 帧中地址的字节流。1 是数据报流；其 open 地址为空。
  服务端 MUST 重置它不认识的种类的流。
- **0-RTT。** 数据与数据报 MAY 紧跟 open 帧发送。无法接受流的服务端会重置它。
- **流控。** 字节流的每个方向起始额度为 262144 字节。window 帧增加额度。
  发送方 MUST NOT 超出额度；超出接收方所授予额度的未读数据是协议错误。

  *参考说明。* 参考接收方在读完窗口的四分之一后归还额度。若窗口在不到两个
  往返时间内就被耗尽，它把窗口加倍，最大 16 MiB。因此读得慢的一方持有的
  数据从不超过它当前的窗口。
- **结束。** fin 表示半关闭。双方都发送 fin，或发生 reset 时，流结束。在
  收到对端 fin 之前关闭会发送 reset。
- **数据报。** dgram 帧不可靠。拥塞时发送方 MAY 丢弃而不排队，队列满时
  接收方 MAY 丢弃。
- **存活。** 一方 MUST 对每个 ping 回复 pong。仅有沉默不会结束会话：只有当
  自己发出的 ping 在 30 s 内毫无回音（任何帧都没有）时，一方才 MAY 结束会话。
  对于空闲的会话，一方 SHOULD NOT 比每两分钟一次更频繁地 ping，以便手机上的
  对端能让射频休眠。客户端 MAY 结束没有流的会话。在此之前，它 SHOULD 先
  ping 并等待 pong，以确保自己最后发送的帧已经送达。

  *参考说明。* 参考实现以 `[10 s, 20 s)` 内的随机间隔检查每个会话。只要有
  ping 与 pong 以外的帧到达，它就在检查时 ping，因为 pong 测得的往返时间是
  调整窗口所需的。它在第一次写入时 ping，并在沉默 10 s 后的任何写入时 ping，
  这样一旦有东西使用连接，死连接就能立即被发现。沉默两分钟后它也会 ping，
  以维持 NAT 映射并发现消失的对端。客户端会让一分钟内没有流、或一分钟内
  毫无回音的会话退役。退役的会话不再接受新流，新流会去往新会话，而不是一个
  可能已在不知不觉中断开的连接。待其流全部结束，它按上文所述结束。因此空闲
  的会话不发送任何东西。TCP keepalive 在沉默五分钟后才开始，而不是 Go 默认
  的 15 s。

*参考说明。* 参考写入器每次写入时，先收集控制帧与数据报，再从有数据且有
额度的流中轮流各取一帧数据帧，数据最多 64 KiB。因此一条大流量的流最多让
其他流延迟一次写入，卡住的流只占用它的窗口，控制帧从不排在数据之后，流控
也就不会死锁。

## 代理

地址使用 SOCKS5 编码：

    atyp(1) | host | port(2, big endian)

其中 atyp 1 为 IPv4（4 字节），3 为域名（一个长度字节 1..255，然后是域名），
4 为 IPv6（16 字节）。

- **TCP。** 种类 0 的 open 帧携带目标地址。服务端连接目标并双向转发字节。
- **UDP。** 每个数据报是 `address | payload`。客户端到服务端时地址是目的
  地址；服务端到客户端时是源地址。服务端经一个未连接的 UDP 套接字转发每个
  关联（full cone）。每个关联中，每个域名只解析一次。去掉前 3 个字节的
  SOCKS5 UDP 请求，本身就是一个 tsudoku 数据报。

客户端在同一端口接受 SOCKS5（CONNECT 与 UDP ASSOCIATE，无认证）和 HTTP
CONNECT。它把流分散到一个小的会话池中。

*参考说明。* 参考客户端按目标为每个连接、以及每个关联中的每个数据报选择
路由：拒绝、直连或代理。它用域名规则匹配域名，用 IP 规则匹配 IP 地址，从不
为了路由而解析域名。走代理的域名不经解析就交给服务端，由服务端的解析器回答，
不受本地 DNS 污染；直连的域名经 DNS over HTTPS 解析。因此，把某地区域名设为
直连的规则，同时也决定了只有这些域名在本地解析。

## UDP

服务端 MUST 在同一端口提供 TCP 与 UDP。客户端经原生 UDP 发送 UDP 关联；
禁用原生 UDP 时，则作为种类 1 的 tsumux 流发送（UDP over TCP）。

**原生 UDP 握手。**

1. 客户端把 ASCII 编码的 client hello 作为一个数据报发送。其填充有上限，
   使数据报不超过 1400 字节。参考实现的上限是
   `min(255, ⌊1400 / (4(1+r))⌋ − 70)` 字节的填充记录。
2. 服务端以一个数据报回复 ASCII 编码的 server hello。
3. 会话密钥与检查同 TCP。数据报使用数据报编码，分别以 `c2s` 和 `s2c` 为
   密钥。两端还派生 `export = HKDF-Expand(ck, "export", 32)`。

**分帧。** 每个数据报的明文为 `head(1) | body`，数据报 SHOULD NOT 超过
1400 字节。

- `head = 0`：`body` 是一条完整消息。
- 否则 `head = count<<4 | index`，其中 `2 ≤ count ≤ 15` 且
  `index < count`，`body = id(2, big endian) | piece`。一条消息是同一
  `id` 的各片按 index 顺序的拼接。发送方依次为分片的消息编号，每条消息
  `id` 加 1（mod 2^16）。

需要超过 15 个数据报的消息由发送方丢弃。接收方 MUST 限制保留的不完整消息
数量。参考实现保留 32 条：当消息 `id` 开始时，丢弃此时必已丢失的不完整消息
`id − 32`；若 32 条仍都未完成，则全部丢弃。空消息被忽略。

**会话。** 一个原生 UDP 会话对应一个客户端套接字，也就是一个客户端地址。

- 客户端在收到有效的 server hello 之前，在每个数据报前都发送 hello，这样
  无论什么在重传它的数据，也都会重传 hello。数据报 MAY 紧跟第一个 hello
  发送。
- 对来自同一地址、与已接受的 hello 逐字节相同的重复 hello，服务端以相同的
  回复应答。重放缓存会拒绝来自其他地址的该 hello。
- 对来自未知地址、又不是有效 hello 的数据报，服务端丢弃且不回复。一个地址
  60 s 没有有效数据报后，服务端 MAY 遗忘它。

**QUIC。** 每条消息是客户端与服务端之间一条 QUIC 连接的一个 QUIC 包
（RFC 9000），这样丢失的数据报在一个往返内就会重发，而不是等应用超时。

- TLS 1.3 使用 ALPN `"tsudoku"`。服务端出示种子为 `export` 的 Ed25519
  密钥的证书；客户端只接受该密钥，因此 TLS 认证的两端与会话相同，无需 CA
  或名称。
- 每个 UDP 关联是一条由客户端打开的双向流，承载消息
  `uint16be(length) | proxy datagram`。任一方通过重置流来结束关联。
- QUIC 包 SHOULD NOT 超过 1452 字节，这样每个包最多占两个数据报。

*参考说明。* 参考客户端保持一条 QUIC 连接，只提供 X25519，使其第一批数据
能放进一个包。空闲超时为 30 s。当连接承载着关联时，客户端以 `[10 s, 20 s)`
内的随机间隔发送一个空的 QUIC DATAGRAM 帧，以保持连接及其路径上的 NAT 存活。
新连接使用新的套接字和新的 hello。

## httpht

httpht 用 HTTP 请求承载会话的 TCP 字节流，使其能穿过 CDN 与 HTTP 代理。

**端口共用。** 服务端在其 TCP 端口上监听 httpht。tsudoku 握手失败、且以
`GET `、`POST `、`HEAD `、`PUT `、`DELETE `、`OPTIONS ` 或 `PATCH ` 开头
的连接按 HTTP/1.1 处理。由于 CDN 会复用回源连接，每个请求单独路由：httpht
请求交给 httpht，其他请求如同反向代理一般交给 fallback，没有 fallback 时
返回 `404`。

**令牌。** 每个请求都是 `POST <prefix>/<token>`。前缀由客户端配置选择，
服务端忽略它。

    token  = base64url(nonce(12) | masked(21) | tag(8) | padding(0..15))
    masked = (sid(16) | kind(1) | seq(uint32be)) XOR SHAKE256(k | nonce)[:21]
    tag    = HMAC-SHA256(k, nonce | masked)[:8]
    k      = H("tsudoku httpht" | S_text)

- `S_text` 是配置中的服务端公钥：即 base64url 字符串。
- `nonce` 与 `padding` 是随机的。
- `kind` 为 0 表示 push，1 表示 pull。
- 令牌无效、kind 未知或方法不对的请求不属于 httpht（见端口共用）。

因此路径每次都是新的、长度随机，只有前缀是固定的。

**连接。** 一个随机的 `sid` 命名一条被承载的连接。它的字节与 TCP 会话完全
相同。

- **Push。** 请求体携带最多 262144 字节的上行数据。Push 的 `seq` 从 0 计数。
  服务端在 16 的窗口内按 `seq` 重排 push，对重复的 push 和超出窗口的 push
  回复 `400`。字节被接受后，响应为空的 `200`；服务端 MAY 推迟响应作为背压。
  客户端最多同时保持 4 个进行中的 push。
- **Pull。** 响应以流式传输下行字节。服务端每次写入后都刷新，并在
  `[20 s, 40 s)` 内的随机时刻结束响应。Pull 的 `seq` 从 0 计数，新的 pull
  取代旧的。若 pull 的 `seq` 不大于已接受过的所有 pull，服务端以 `404` 拒绝，
  这样重复的请求永远不会把下行拆开。客户端始终恰好保持一个打开的 pull，一个
  结束就立刻打开下一个。服务端只在两次写入之间结束 pull，所以除非响应中断
  （这会结束连接），否则不会丢失任何字节。
- **响应。** 所有响应都带 `Cache-Control: no-store` 与
  `Content-Type: application/octet-stream`。请求都是路径唯一的 POST，所以
  缓存永远不会提供或冻结它们。
- **生命周期。**
  - Pull 0，或任何 `seq < 16` 的 push，都可以开始一条连接，因为并发的 push
    相互竞争。对未知 `sid` 的其他请求返回 `404`。
  - 服务端在 60 s 没有请求后结束连接。
  - 收到 `200` 以外的任何响应时，客户端判定连接失败。

位于 httpht 前面的 CDN MUST 流式透传响应，不能整体缓冲。否则下行延迟会升高
到 pull 的持续时间。

*参考说明。* 参考客户端用一个 URL 配置：其 scheme 选择是否使用 TLS
（`https`），host 是 TLS 服务器名与 `Host` 头，路径是前缀。它可以拨号到
URL 的 host 以外的地址，例如 CDN 的优选 IP。经 httpht 时，UDP 关联以 tsumux
数据报流传输。

## 版本

- 协议名 `"tsudoku/1"` 绑定在握手中。主版本不同的两端握手失败，于是服务端
  转入 fallback。
- 新能力加在 hello 扩展（未知则忽略）、tsumux 扩展帧 0x80..0xFF（未知则跳过）、
  新的流种类（未知则重置）以及服务端打开的偶数流 id 中。
- httpht 的 kind 2..255 保留。
- 以下固定常量属于第 1 版：
  - 各字节流标签；
  - 16384 符号的纪元；
  - 288 盘面的码表；
  - 各帧格式。

## 威胁模型

tsudoku 的目标是：对不持有密钥的观察者而言，其流量与平常的流量无法区分。
它还认证握手的两端。

- **握手。** 经过认证、防重放（时间窗加重放缓存）且前向安全：会话密钥依赖
  临时 DH。探测与重放只会到达 fallback，永远不会得到错误。
- **数据面。** 不加密，也不认证。会话密钥只选择数独码表，码表能隐藏结构，
  但不是密码：知道或猜到足够多明文的对手可以还原一个方向的映射，主动攻击者
  可以不被察觉地篡改字节。应用 MUST 端到端保护机密性与完整性，例如到目标的
  TLS。数据面的 AEAD 留待以后的版本。
- **凭据。** 用户的私钥同时也是其身份（`uid = H(u)[:8]`）。任何持有它的人
  都能以该用户身份行事。服务端运营者只持有凭据，凭据无法冒充用户。

## 测试向量

除特别注明外，所有字节均为十六进制。

**数独码表。**

    Grids[0]    = 0 1 2 3 2 3 0 1 1 0 3 2 3 2 1 0
    Grids[1]    = 0 1 2 3 2 3 0 1 1 2 3 0 3 0 1 2
    Grids[287]  = 3 2 1 0 1 0 3 2 2 3 0 1 0 1 2 3
    Templates[0] = (0 1 4 10 15)   Templates[1] = (0 1 4 11 14)
    Templates[31] = (3 6 9 12 13)

**字节流**，密钥 `"tsudoku"`，标签 `"test"`。

    first uint32s = 6f270c54 0871976d 9f6bdce8 5cc93a97
    Perm(288)[:16] = 71 31 146 235 202 268 205 80 96 59 124 20 123 256 277 5

**编码**，密钥 = `000102…1f`（32 字节）。

    ASCII "tsudoku ascii up": perm[0x00] = 82, perm[0x41] = 272, perm[0xff] = 42
      one encoding of "hi" (rate 0): "NUirqofX"
    packed, c2s = s2c = key:
      up grid[:8] = 217 238 272 182 274 3 10 48
      epoch template pairs (up, down) = (2, 15), (2, 20), (22, 24)
      up "tsudoku!" at rate 0 = 6c70919cd4ac6198dc36
    datagram, c2s = s2c = key:
      up grid[:4] = 34 45 179 68
      base pair = (17, 26), sel pairs [0..2] = (2, 9), (13, 0), (2, 3)
      up 8707e739c9 decodes to "abc"

**密钥**，私钥 = `0102…20`（32 字节）。

    private    = AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA
    public     = B6N8vBQgk8i3VdwbEOhstCY3StFqqFPtC9_AsrhtHHw
    uid        = ae216c2ef5247a37
    credential = riFsLvUkejcHo3y8FCCTyLdV3BsQ6Gy0JjdK0WqoU-0L38CyuG0cfA

**握手原语。** `S` 为上面的公钥。按顺序执行：

    h = ck                 = 9b06ffa5418b2bc5eab18638e5975e4a2489dadb16546cf892b101bd97eb5078
    absorb("abc"): h       = be23968ca5fbba9c9e19e20d1728bbc1a0c181eaca8b73d5da1923b121740cd3
    k = mix(42 × 32):  k   = b53b4aa7ff555bd560c0a07fd5921c91b41e8c920b186c6a696589d3c65542e8
                       ck  = 55809f6d569b6941558ca7ae1fb8c495234a87c273579320f3c977858e04c1e4
    key("c2s")             = e2f5fc310f4316b260b5718f4d0731987b4e1d652780e16588bc162568798bfd
    xor(k, "head", 00 × 10)= a7dcf57f51ffe89ab565
    tag(k, "abc")          = 9c30d94d72e097ab5a43bab8b8c1334f

**httpht**，`S_text` 同上。

    k = 2c66ddefbd1c0c9a23b08062a4e2739c02c488f598542e30f2afd3fb89c8b110
    token ST8n-enyjrbLB9C86nSBeBmRiQutZHk2a4UgG3e6dxQupABXvl9-16V_1aU44FQHpSUNDz8
      = sid 000102…0f, kind 1 (pull), seq 7
