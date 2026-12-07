![tsudoku: 4×4 sudoku](assets/logo.png)

<p align="center"><a href="README.zh_CN.md">中文</a> · <a href="docs/getting-started.md">Getting started</a> · <a href="docs/configuration.md">Configuration</a> · <a href="docs/protocol.md">Protocol</a></p>

tsudoku is a proxy whose traffic is sudoku puzzles: every byte on the wire
is a hint of a 4×4 sudoku, the handshake keeping the v1 4-hint scheme so
that it looks like ASCII, and 5-hint sudoku after it, with padding at
random places. The handshake is authenticated, replay-protected, forward
secret and 0-RTT. A connection the server cannot verify goes to the
fallback service you specify. One port serves TCP, native UDP (QUIC
inside sudoku datagrams) and httpht (sessions over HTTP requests, for
CDNs).

The tsu is ツー (tsū), English "two" as Japanese says it: tsudoku is
sudoku, version two.

To install and set up a server and its clients, see
[getting started](docs/getting-started.md), which also documents the APIs.
Every field of a configuration, and how each part behaves, is in
[configuration](docs/configuration.md). The protocol is specified in
[docs/protocol.md](docs/protocol.md).

## Features

- Every byte on the wire is a hint of a 4×4 sudoku: it looks like
  printable ASCII during the handshake, and 5-hint sudoku after it; or,
  if the client asks, low-entropy bytes throughout, as in the original
  sudoku's entropy layout. Padding is inserted at random positions.
- The handshake is X25519 in the manner of Noise: mutually authenticated,
  forward secret, replay-protected (a replay cache within a 2-minute
  window) and 0-RTT, the first request being sent with the hello. Fields
  and lengths are masked by sudoku.
- The server relays a connection it cannot verify to the fallback service,
  which can be any backend or a blackhole. The fallback can also be another
  tsudoku server, whose clients are then relayed to it, achieving proxy
  chaining.
- The server reaches targets directly or through a SOCKS5 outbound to
  other tools, TCP and UDP, leaving names to be routed on by sing-box,
  say.
- One port serves TCP; native UDP inbound, using QUIC streams with BBR
  congestion control to carry UDP, and TCP as well when the client forces
  UDP transport; and httpht, carrying sessions in HTTP/3 (QUIC) requests,
  which can pass through a CDN.
- Tables are derived per session and per direction. The two directions
  never use the same template, and the template changes every 16384
  symbols.
- tsumux multiplexes streams over one session. An idle session sends
  nothing.
- Users have one credential each, with an optional bandwidth limit and
  monthly data quota. The server stores only credentials, no user private
  keys.
- The client routes in `pac`, `global` or `direct` mode, with the China
  lists by default (custom two-way routing rules are also possible), and
  DNS over HTTPS for direct traffic.
- A client can expose services of its own network, HTTP, SSH and
  Minecraft, on one port of the server, without a port opened at home.
  HTTP services are told apart by path, and one that knows nothing of a
  path, such as OpenWrt's LuCI, is mounted under one.
- A client configuration can be a short link. A Docker image runs a
  server and prints its users' links.
- The client serves a mihomo-like API, so its dashboards (zashboard,
  metacubexd, Yacd-meta) show and control it; the server serves a
  read-only API of its users' usage and speed.
- Pure Go, a single binary. Dependencies: sagernet/quic-go, BBR from
  sing-quic, and x/net.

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

**The handshake is text.** There each hint names its cell: value $v$ in
cell $c$ is the byte `0x40 | v<<4 | c`, a letter or one of
``@[\]^_`{|}~``, padding being a space, a digit or other punctuation. As
the cells may then vary with the grid, four hints suffice, whose values
occur together in the byte's grid alone. A hello thus reads as a line of
jumbled text.

**A session can also be low-entropy.** With the client field
`low-entropy`, the handshake takes the hint bytes of the original sudoku's
entropy layout: value $v$ in cell $c$ is the byte `v<<5 | c`, padding
being `0x10..0x17` or `0x80..0x87`, and the first byte, never one of the
text ones, tells the server the layout. After it, the symbol of a grid is
the rank of its projection among the 288 under the template, from 0 to
287. Four ranks make a number below $288^4 < 93^5$, written as five
base-93 digits over a fixed alphabet of 93 bytes, those of the entropy
layout and `0x30..0x3C`: as many bytes as before. Every byte of the
session then has about 3 bits set, and padding after the handshake is the
32 spare grids alone.

## License

Copyright (C) 2026 saba

tsudoku is free software: you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option)
any later version. See [LICENSE](LICENSE).
