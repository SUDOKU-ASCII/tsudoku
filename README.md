![tsudoku: 4×4 sudoku](assets/logo.png)

<p align="center"><a href="README.zh_CN.md">中文</a> · <a href="docs/getting-started.md">Getting started</a> · <a href="docs/configuration.md">Configuration</a> · <a href="docs/protocol.md">Protocol</a></p>

tsudoku is a proxy whose traffic is sudoku: every byte on the wire is a
hint of a 4×4 sudoku, the handshake keeping the v1 4-hint scheme so that
it looks like ASCII, and 5-hint sudoku once the handshake is over, with
optional padding at random places. The handshake is authenticated,
replay-protected, forward secret and 0-RTT. A connection the server
cannot verify goes to the fallback. One port serves TCP, native UDP (QUIC
inside sudoku datagrams) and httpht (sessions over HTTP requests, for
CDNs).

The tsu is ツー (tsū), English "two" as Japanese says it: tsudoku is
sudoku, version two.

To install and set up a server and its clients, see
[getting started](docs/getting-started.md), which also documents the APIs.
Every field of a configuration, and how each part behaves, is in
[configuration](docs/configuration.md). The protocol is specified in
[docs/protocol.md](docs/protocol.md).

A server can be installed on Linux (amd64 or arm64) with one command, which
also installs `tsudoku-dash`, a panel to manage it from the terminal:

```sh
bash <(curl -fsSL https://raw.githubusercontent.com/SUDOKU-ASCII/tsudoku/main/install.sh)
```

The desktop and Android client is
[tsudoku-client](https://github.com/SUDOKU-ASCII/tsudoku-client).

## Features

- A simple protocol design: built on the mathematics of sudoku and the
  experience of its predecessor's users, this version is a more rounded
  implementation that performs better.
- The handshake is X25519 in the manner of Noise: mutually authenticated,
  forward secret, and replay-protected under 0-RTT. The handshake masks
  its timing with the predecessor's inflated sudoku, leaving fewer
  features and getting past homegrown firewalls of all kinds, the GFW
  among them.
- The server relays any connection it cannot verify to the fallback, which
  can be any backend, or a blackhole (a port nothing listens on).
> The fallback can also be another tsudoku server: its clients then reach
> it through the tsudoku server in between, chaining proxies.
- The server can reach other tools through an optional SOCKS5 outbound,
  TCP and UDP, such as a sing-box inbound, for routing and chaining on the
  server side.
- TCP and UDP inbounds both, UDP carried on QUIC streams with BBR
  congestion control. When the client forces UDP transport and turns on
  httpht, sessions can be carried in HTTP/3 (QUIC) requests, to pass
  through a CDN.
- Tables are derived per session and per direction. The two directions
  never use the same template at once, and the template of a stream
  changes periodically.
- tsumux, a multiplexer of its own, carries many streams over one session,
  performing better than yamux, smux and the like; thanks to tsudoku's
  mathematics, its keepalive is steadier and spends less power.
- The client supports `pac` and `global`, with the mainland China lists by
  default (custom two-way routing rules are also possible), and resolves
  direct traffic over DNS over HTTPS.
- A client can expose services of its LAN, such as HTTP, SSH and
  Minecraft, on one port of the server as a reverse proxy: one public port
  is all it needs, and HTTP services are told apart by path.
- The client serves a mihomo-like API, so its dashboards (zashboard,
  metacubexd, Yacd-meta) show and control it; the server serves a
  read-only API of its users' usage and speed.

## How it works

Let $C = \lbrace 0, \dots, 15 \rbrace$ be the cells, cell $i$ in row $\lfloor i/4 \rfloor$ and column $i \bmod 4$, and $V = \lbrace 0, 1, 2, 3 \rbrace$ the values.
A grid is a map $g\colon C \to V$ that is a bijection on every row, column and 2×2 box; $\mathcal G$ is the set of grids.
For $T \subseteq C$, the projection $\pi_T\colon \mathcal G \to V^T$ restricts a grid to $T$.
Each claim below can be checked by enumerating $\mathcal G$.

**Proposition 1.** $\lvert \mathcal G \rvert = 288 = 4! \cdot 12$.

The permutations $S_4$ of the values act freely on $\mathcal G$, with 12
orbits. As $288 > 256$, there are injections
$\sigma\colon \lbrace 0, \dots, 255 \rbrace \to \mathcal G$, each leaving 32 grids
spare: $288!/32! \approx 10^{549.4}$ of them. tsudoku's table is one, derived
from a session key by HMAC-SHA256, so at most $2^{256}$ tables can occur.

**Proposition 2.** Call $T$ universal if $\pi_T$ is injective. A universal
set has at least 5 cells, and exactly 32 have 5.

- For $\lvert T \rvert = 4$, $\lvert V^T \rvert = 4^4 = 256 < 288$, so by pigeonhole
  no $\pi_T$ is injective; enumeration shows $\lvert \pi_T(\mathcal G) \rvert \le 148$.
- For $\lvert T \rvert = 5$, exactly 32 of the $\binom{16}{5} = 4368$ sets are
  universal: the *templates*. Each is 3 cells of one box and 2 on a
  diagonal of the opposite box, $4 \cdot \binom{4}{3} \cdot 2 = 32$, as in
  the logo.

This is not the least number of clues: 4 hints pin down any one grid (4 is
the minimum for 4×4 sudoku), but where those 4 lie depends on the grid. A
code needs cells fixed across all grids, so that the receiver knows which
cell each hint fills, and that takes 5.

```
     grid               template            on the wire

  1 2 │ 3 4           1 2 │ · ·
  3 4 │ 1 2           3 · │ · ·           1 2 3 4 1
  ────┼────    ──►    ────┼────    ──►    5 hints of 2 bits:
  2 1 │ 4 3           · · │ 4 ·           one 10-bit symbol
  4 3 │ 2 1           · · │ · 1
```

**Proposition 3.** A byte costs 10 bits, the least for hints in fixed cells.

For a template $c_0 < \dots < c_4$, the symbol of $g$ is
$\sum_j g(c_j)\, 4^j \in \lbrace 0, \dots, 1023 \rbrace$: five hints of 2 bits. The
rate is $8/10$, four symbols packing into 5 bytes. By proposition 2, a
code that writes hints in fixed cells needs 5 of them, 10 bits. Decoding
solves nothing: $\pi_T \circ \sigma$ is injective, and the receiver looks up
its inverse.

**Proposition 4.** Under any template, 768 of the 1024 symbols carry no
byte, and are padding.

$\pi_T(\mathcal G)$ has 288 values, 256 of them in the image of
$\pi_T \circ \sigma$; the rest are the 736 values no grid projects to and the
projections of the 32 spare grids. Padding is drawn uniformly from these
768 and put in at random, at a rate $r$, so that data is about
$0.8/(1+r)$ of the bits on the wire.

**The tables change with key, direction and time.** Each session has a
$\sigma$ for each direction. Symbols fall into epochs of 16384, and each
epoch draws a pair of templates $(t_\uparrow, t_\downarrow)$ from the key
stream, $t_\uparrow \ne t_\downarrow$: one of $32 \cdot 31 = 992$. In a
datagram, the first symbol is a selector $s \in \lbrace 0, \dots, 255 \rbrace$ that
the sender picks at random, and the rest use template $\mathrm{sel}[s]$, so
that each datagram decodes on its own.

**The handshake is ASCII text both ways.** There each hint names its cell: value $v$ in
cell $c$ is the byte `0x40 | v<<4 | c`, a letter or one of
``@[\]^_`{|}~``; padding is a space, a digit or other punctuation, and
the cells may vary with the grid.

**A session can be low-entropy.** With the client field `low-entropy`,
the handshake takes the hint bytes of v1 sudoku's entropy layout: value
$v$ in cell $c$ is the byte `v<<5 | c`, padding being `0x10..0x17` or
`0x80..0x87`. After the handshake, the symbol of a grid is the rank of
its projection among the 288 under the template, from 0 to 287, and four
ranks make a number below $288^4 < 93^5$.

## License

Copyright (C) 2026 saba

tsudoku is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option)
any later version. See [LICENSE](LICENSE).
