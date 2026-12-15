![tsudoku：4×4 数独](assets/logo.zh_CN.png)

<p align="center"><a href="README.md">English</a> · <a href="docs/getting-started.zh_CN.md">入门</a> · <a href="docs/configuration.zh_CN.md">配置</a> · <a href="docs/protocol.zh_CN.md">协议规范</a></p>

tsudoku 是一个流量即数独谜题的代理：线上每个字节都是 4×4 数独的提示，握手阶段沿用v1 4提示方案使外观形如 ASCII，之后是5提示的数独，并可在随机位置插入填充。握手阶段有认证、防重放、前向安全，且 0-RTT。服务端无法验证的连接均交由用户指定的 fallback 服务。同端口可同时承载 TCP、原生 UDP（数独数据报内的QUIC）和 httpht（以 HTTP 请求承载会话，可过 CDN）。

名字里的 tsu 取自ツー（tsū），即日语对英语 two 的读法：tsudoku 是 sudoku 的第二版。

安装与搭建服务端、客户端见[入门](docs/getting-started.zh_CN.md)，其中也有API的说明。配置的全部字段及各部分如何运作见[配置](docs/configuration.zh_CN.md)。协议规范见 [docs/protocol.zh_CN.md](docs/protocol.zh_CN.md)（[英文原版](docs/protocol.md)）。

## 特点

- 线上的每个字节都是 4×4 数独的提示：握手阶段形如可打印 ASCII，之后为5提示的数独；客户端也可要求全程使用低熵字节，与原版 sudoku 的熵布局相同。填充在任意随机位置。
- 握手采用类 Noise 的 X25519：双向认证、前向安全、防重放（2分钟窗口内重放缓存）、0-RTT，首个请求随握手一并发送。字段与长度均经过数独掩码。
- 服务端对于无法验证的连接，将其转发给 fallback 服务，可以回落给任意后端，也可以使之黑洞。同时fallback对象可以是另一台 tsudoku 服务端，其客户端由此被转发过去，实现链式代理。
- 服务端直连目标，或经一个 SOCKS5 出站连接其他工具，TCP 与 UDP 皆可，域名可交由 sing-box 等继续分流。
- 一个端口同时提供 TCP、原生 UDP 入站，使用 QUIC 流 BBR 拥塞控制承载 UDP，客户端强制UDP传输时也承载 TCP、以及 httpht，以 HTTP3（QUIC） 请求承载会话，可经过 CDN。
- 码表按会话、按方向生成。上下行不使用同一模板，模板每 16384 个符号更换一次。
- tsumux 在一个会话上复用多条流。空闲的会话不发送数据。
- 每个用户一个凭据，可设带宽上限和每月流量配额。服务端只保存凭据、不含用户私钥。
- 客户端支持 `pac`、`global`、`direct` 三种分流模式，默认使用中国大陆列表（也可自定义二元分流规则），直连流量经 DNS over HTTPS 解析。
- 客户端可以把所在网络的服务，HTTP、SSH 与 Minecraft，暴露在服务端的一个端口上，家里无需开放端口。HTTP 服务按路径区分，不认识路径的服务，如 OpenWrt 的 LuCI，挂载在一个路径下。
- 客户端配置可用短链接。Docker 镜像运行服务端，并打印其用户的链接。
- 客户端提供类 mihomo 的 API，支持面板（zashboard、metacubexd、Yacd-meta）可查看并控制它；服务端提供用户用量与速度的只读 API。
- 纯 Go 实现，单一可执行文件。依赖：sagernet/quic-go、sing-quic 的 BBR 与 x/net。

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
16384 个为一个epoch，每个epoch从密钥流抽取一对模板 $(t_\uparrow, t_\downarrow)$，
$t_\uparrow \ne t_\downarrow$，共 $32 \cdot 31 = 992$ 种。数据报中，首个符号是发送方
随机选取的选择符 $s \in \lbrace 0, \dots, 255 \rbrace$，其余符号使用模板 $\mathrm{sel}[s]$，
因此每个数据报都能独立解码。

**握手是一段文本。** 握手中每个提示自带格号：格 $c$ 上的值 $v$ 写作字节
`0x40 | v<<4 | c`，即一个字母或 ``@[\]^_`{|}~`` 之一；填充是空格、数字或
其他标点，格的位置可以随盘面而变。

**会话可选低熵。** 客户端设置 `low-entropy` 后，握手改用v1 sudoku 熵布局
的提示字节：格 $c$ 上的值 $v$ 写作字节 `v<<5 | c`，填充为 `0x10..0x17` 或
`0x80..0x87`；握手之后，盘面的符号改为其投影在该模板下 288 个投影中的序号，即 0 到 287，四个序号组成一个小于 $288^4 < 93^5$ 的数。

## 许可证

Copyright (C) 2026 saba

tsudoku 是自由软件：你可以依据自由软件基金会发布的 GNU 通用公共许可证
第 3 版，或（由你选择）任何更新的版本，再分发和/或修改它。见
[LICENSE](LICENSE)。
