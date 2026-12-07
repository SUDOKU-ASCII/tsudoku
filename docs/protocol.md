# tsudoku protocol, version 1

[中文](protocol.zh_CN.md)

This document is normative. The key words MUST, SHOULD and MAY are used as
in RFC 2119. Sections marked *informative* describe the reference
implementation where it makes choices that a peer never needs to reproduce.

Contents: Overview · Notation · Sudoku · Stream · ASCII codec ·
5-hint sudoku codec · Datagram codec · Padding · Keys · Handshake ·
Session · tsumux · Proxy · Reverse proxy · UDP · httpht · Versioning ·
Test vectors.

## Overview

A client and a server share nothing but keys: the server has a static X25519
key pair `s, S`, each user has a key pair `u, U`. The client knows `S` and
`u`; the server knows `s` and, per user, a credential `uid | U`.

```
TCP     client hello (ASCII) | packed c2s ...       one port serves TCP,
        server hello (ASCII) | packed s2c ...       UDP and httpht
        └ tsumux frames: streams (TCP), datagram streams (UDP over TCP)

UDP     client hello (ASCII, one datagram), then datagram-codec datagrams
        server hello (ASCII, one datagram), then datagram-codec datagrams
        └ QUIC packets: streams (UDP associations; TCP over UDP)

httpht  the TCP byte stream above, carried by HTTP POST requests
```

Everything on the wire is sudoku symbols: hints (ASCII) during the
handshake, packed 5-hint symbols afterwards. The client always speaks first
and never waits for the server before sending data (0-RTT). A server that
cannot verify what it receives never answers itself: it hands the
connection to a fallback service.

| Phase | Over | Codec | Tables keyed by | Carries |
|---|---|---|---|---|
| handshake | TCP, httpht | ASCII | `S` | client hello up, server hello down |
| handshake | native UDP | ASCII, one datagram each | `S` | client hello up, server hello down |
| session | TCP, httpht | packed | `c2s` up, `s2c` down | tsumux frames |
| session | native UDP | datagram | `c2s` up, `s2c` down | UDP framing, carrying QUIC packets |

| Plane | TCP and httpht | Native UDP |
|---|---|---|
| control | hellos; tsumux open, fin, reset, window, ping, pong | hellos; QUIC's own frames |
| data | tsumux data (TCP streams) and dgram (UDP over TCP) | QUIC stream data, one stream per UDP association or TCP connection |

## Notation

`|` concatenates. `uint16be(x)` and `uint64be(x)` are big-endian. `[a, b)` is
a half-open range. `H` is SHA-256. Keys and credentials are written as
unpadded base64url of their raw bytes (32-byte keys, 40-byte credentials).

## Sudoku

A grid is a solved 4×4 sudoku; cell `i ∈ [0, 16)` is row `i/4`, column
`i%4` and holds a value in `[0, 4)`. Rows, columns and the four 2×2 boxes
each hold every value once.

`Grids` lists all 288 grids in canonical order: a depth-first search filling
cells 0..15 in order and trying values 0..3 in ascending order at each cell.

A template is a set of five cells `T = (c0 < c1 < c2 < c3 < c4)`. Projecting
grid `g` through `T` gives the 10-bit value

    project(g, T) = g[c0] | g[c1]<<2 | g[c2]<<4 | g[c3]<<6 | g[c4]<<8

A template is universal if its projections of all 288 grids are distinct.
There are exactly 32 universal templates. `Templates` lists them in
lexicographic order of `(c0, ..., c4)`.

## Stream

Tables are derived from a key with a deterministic byte stream. Every
implementation MUST reproduce it bit for bit:

    k       = HMAC-SHA256(key, label)
    block_i = HMAC-SHA256(k, uint64be(i)),  i = 0, 1, 2, ...

The blocks are concatenated and read as big-endian `uint32` values.

- `Intn(n)` draws `v` and accepts it if `v < 2^32 − (2^32 mod n)`. If not,
  it draws again. It returns `v mod n`. When `2^32 mod n = 0`, every draw is
  accepted.
- `Perm(n)` starts from `p = [0, 1, ..., n−1]`. For `i` from `n−1` down
  to 1, it swaps `p[i]` with `p[Intn(i+1)]`.

## ASCII codec

The ASCII codec carries the handshake only. Its tables are keyed by the raw
32 bytes of `S`. The label is `"tsudoku ascii up"` for client to server and
`"tsudoku ascii down"` for server to client.

`perm = Perm(288)` of the stream. Byte `b` maps to grid `Grids[perm[b]]`;
grids `perm[256..287]` carry no byte.

A byte is sent as four hints, each a value at a cell, at distinct cells,
in any order, whose cell values occur together in exactly that grid. The
encoder SHOULD pick a quadruple uniformly among all such quadruples and
SHOULD shuffle the four hints. Padding bytes may appear before any hint.
Hints and padding take the bytes of the session's layout (see Layouts
under the 5-hint sudoku codec):

| Byte, dense | Byte, low-entropy | Meaning |
|---|---|---|
| `0x20..0x3F` | `0x10..0x17`, `0x80..0x87` | padding |
| `0x40..0x7E` | `0vv0cccc` (`b & 0x90 == 0`) | hint: value `v` at cell `c`; dense `0x40 \| v<<4 \| c` |
| `0x0A` (`'\n'`), `0x7F` | | dense hint `0x7F`: value 3 at cell 15, sent as `'\n'` |
| any other | any other | error |

The decoder skips padding and intersects the grid sets of each group of
four hints. The result MUST be exactly one grid, and that grid MUST carry a
byte. Every dense byte is printable ASCII or `'\n'`. The low-entropy bytes
are those of v1's entropy layout.

A low-entropy stream MUST begin with a byte that is not a dense byte: if
its first hint is one, the encoder puts a padding byte first. A server
thus tells the layout of a client hello by its first byte, and uses it for
the server hello and the whole session. A client knows its own.

## 5-hint sudoku codec

The 5-hint sudoku codec carries each direction of a TCP session after the
handshake. Its tables come from two streams (see Handshake for the keys):

- the mapping stream: the direction's session key (`c2s` up, `s2c` down)
  with label `"tsudoku packed up"` or `"tsudoku packed down"`;
- the template stream: `c2s` with label `"tsudoku packed templates"`,
  shared by both directions.

The wire is a sequence of 5-byte groups of four symbols each. How symbols
become bytes is the session's layout (see Layouts below), the one its
client hello is encoded in.

Table derivation:

1. Mapping stream: `grid = Perm(288)`. Byte `b ∈ [0, 256)` maps to grid
   index `grid[b]`; `grid[256..287]` are spare grids.
2. Template stream, for each epoch in turn, a pair:
   `up = Intn(32)`, then `down = (up + 1 + Intn(31)) mod 32`. Direction up
   uses template `up` and direction down template `down`, so the two
   directions never share a template in the same epoch.

An epoch is 16384 consecutive symbols, padding included. Epochs are counted
from the first symbol of the direction. Within an epoch with template `t`,
byte `b` is grid `grid[b]`, sent as that grid's symbol under `t`. The 32
spare grids are padding, and in the dense layout so are the 736 symbols no
grid projects to. Decoders MUST skip padding.

Encoders MUST end every write on a whole group, filling the last group with
padding. Every write is therefore self-contained on the wire. Encoders
SHOULD draw padding symbols uniformly from those of the layout.

### Layouts

**Dense.** A grid's symbol is its projection,

    project(Grids[g], Templates[t])

and a group, read as a little-endian 40-bit integer, holds four 10-bit
symbols: symbol `k` is bits `10k..10k+9`.

| Bits of a group | 0..9 | 10..19 | 20..29 | 30..39 |
|---|---|---|---|---|
| symbol | 0 | 1 | 2 | 3 |

| Symbol values, under the epoch's template | Count | Meaning |
|---|---|---|
| projections of `Grids[grid[b]]`, `b < 256` | 256 | byte `b` |
| projections of the spare grids `grid[256..287]` | 32 | padding |
| values no grid projects to | 736 | padding |

**Low-entropy.** A grid's symbol is its rank: the position of its
projection among the 288 projections under `t`, sorted in increasing order.
The template being universal, ranks are `0..287`, one per grid. A group's
symbols `s0..s3`, `s0` sent first, make the number

    v = ((s0 · 288 + s1) · 288 + s2) · 288 + s3,    v < 288⁴ < 93⁵

sent as five base-93 digits, most significant first, digit `d` as the byte
`A[d]`. The alphabet `A` holds these 93 bytes in increasing order:

- the bytes `b` with `b & 0x90 = 0` (64);
- `0x10..0x17` and `0x80..0x87` (16);
- `0x30..0x3C` (13).

They have 3.01 bits set on average and 61 of them are printable ASCII.
Padding is the 32 spare grids only. A decoder MUST fail on a group with a
byte outside `A` or with `v ≥ 288⁴`; on a TCP session that is a protocol
error, which closes it.

| Ranks, under the epoch's template | Count | Meaning |
|---|---|---|
| ranks of `Grids[grid[b]]`, `b < 256` | 256 | byte `b` |
| ranks of the spare grids `grid[256..287]` | 32 | padding |

Both layouts cost 5 bytes per 4 symbols. The layout is the same in both
directions and for the session's datagrams.

## Datagram codec

The datagram codec carries native UDP. Every datagram decodes on its own,
whatever was lost or reordered before it. Its streams are those of the
5-hint sudoku codec with `"datagram"` in place of `"packed"` in the labels.

Table derivation:

1. Mapping stream: `grid = Perm(288)`, as in the 5-hint sudoku codec.
2. Template stream, pairs drawn as in the 5-hint sudoku codec: first the base
   template, then for `s = 0..255` the template `sel[s]`.

A datagram is one or more whole groups in the session's layout. Its first
symbol is the selector: the symbol of byte `s` under the base template,
with `s` chosen uniformly at random by the sender. Every later symbol is
data or padding under template `sel[s]`, with symbols defined as in the
5-hint sudoku codec.

| Symbol | Template | Content |
|---|---|---|
| 0 | base | selector: the symbol of byte `s`, `s` random |
| 1, 2, ... | `sel[s]` | data and padding |

A receiver MUST drop a datagram if any of these holds:

- its length is zero or not a multiple of 5;
- a group is not one of the layout;
- its selector is not a data symbol under the base template.

The datagram's plaintext is its data bytes in order.

## Padding

`padding-rate` `r ∈ [0, 1]` is a local setting; peers need not agree on it.
An encoder SHOULD emit on average `r` padding units per data unit, placed at
random. A unit is a hint for ASCII and a symbol for the 5-hint sudoku and
datagram codecs. Padding forced by group alignment counts towards `r`.

*Informative.* The reference padder places pad `m` at a uniformly random
point of its own window `(m/r, (m+1)/r]` of data units. Placement is thus
random, and the count never drifts from `r` by more than one pad.
Randomness comes from a fast non-cryptographic generator seeded from the
OS; it only selects among choices the peer never needs to reproduce.

| Where | Unit | Amount | Placement |
|---|---|---|---|
| hellos, ASCII codec | a byte `0x20..0x3F` | `r` per hint | random, before any hint |
| hellos, extensions | a padding record | random length; the reference: 0..255 bytes on TCP, at most `min(255, ⌊1400 / (4(1+r))⌋ − 70)` on UDP | in the masked body, under the tag |
| 5-hint sudoku codec (TCP, httpht) | a padding symbol | `r` per data symbol, plus the fill of each write's last group | random |
| 5-hint sudoku codec, blur | a padding symbol | the reference: 0..255, uniform, per write of at most 32 KiB | after the write's data |
| datagram codec (native UDP) | a padding symbol | `r` per data symbol, plus the fill of the last group | random |
| httpht paths | token padding | 0..15 bytes, random | end of the token |

*Informative.* The reference blurs the length of each short write: a
write of at most 32 KiB, and so every write whose length shows as a packet
length on the wire, ends with a uniformly random run of 0..255 padding symbols. Two
writes of the same plaintext, such as pings, window updates or a TLS
handshake inside a stream, thus take some 65 different lengths on the
wire. Longer writes are bulk, cut into segments by TCP, and carry no blur,
so throughput pays nothing for it. Peers need no support: decoders skip
padding wherever it is.

Nothing rounds lengths to fixed sizes or shapes timing. A native UDP
datagram is about `1.25 (1 + r)` times as long as the QUIC packet in it,
plus up to one group.

## Keys

- `uid = H(u)[:8]`, the first 8 bytes of SHA-256 of the user's raw private
  key. Only the user can compute it.
- `credential = base64url(uid | U)`, the server's entry for a user.

| Key | Bytes | Held by | Made | Used for |
|---|---|---|---|---|
| `s`, `S` | 32 each | server; `S` by clients too | once | handshake DH; `S` keys the ASCII tables and httpht tokens |
| `u`, `U` | 32 each | user; `U` by the server, in the credential | once | handshake DH |
| `uid` | 8 | user; the server, in the credential | `H(u)[:8]` | names the user in the client hello, masked |
| credential | 40 | server | `uid \| U` | the server's entry for a user |
| `e, E` | 32 each | client | every hello | forward secrecy |
| `f, F` | 32 each | server | every hello | forward secrecy |
| `c2s` | 32 | both ends | `key("c2s")`, after the client hello | tables up; datagram and packed templates |
| `s2c` | 32 | both ends | `key("s2c")`, after the server hello | tables down |
| `export` | 32 | both ends, native UDP | `HKDF-Expand(ck, "export", 32)` | seed of QUIC's Ed25519 key |

## Handshake

The handshake follows the Noise symmetric state. Let `protocol` be the
ASCII string `"tsudoku/1"`.

    h = ck = H(protocol | S)
    absorb(x):    h = H(h | x)
    mix(dh):      prk = HKDF-Extract(salt = ck, ikm = dh)
                  ck  = HKDF-Expand(prk, "ck", 32)
                  returns HKDF-Expand(prk, "k", 32)
    key(label)  = HKDF-Expand(ck, label, 32)        (ck used as the PRK)
    xor(k, l, x)= x XOR SHAKE256(l | k)[:len(x)]
    tag(k, x)   = HMAC-SHA256(k, h | x)[:16]

`DH` is X25519. An all-zero DH output MUST fail the handshake.

**Extensions** are records `type(1) | len(1) | value`. Type 0 is padding;
its value is any bytes. Receivers MUST ignore unknown types. Senders
SHOULD add one padding record of random length.

| Type | Name | Value |
|---|---|---|
| 0 | padding | any bytes |
| 1..255 | unassigned | ignored |

**Client hello.** The client generates an ephemeral key pair `e, E`, then:

    absorb(E);                k1 = mix(DH(e, S))
    body  = uint64be(unix_ms) | extensions
    head  = xor(k1, "head", uid | uint16be(len(body)));   absorb(head)
    k2    = mix(DH(u, S))
    body' = xor(k2, "body", body);  t1 = tag(k2, body');  absorb(body' | t1)
    c2s   = key("c2s")
    message = E | head | body' | t1

| Field | Bytes | Plaintext | Masked with | Authenticated by |
|---|---|---|---|---|
| `E` | 32 | ephemeral public key | none | `t1`, through `h` |
| `head` | 10 | `uid(8) \| len(body)(2)` | `k1`, from `DH(e, S)` | `t1`, through `h` |
| `body'` | `len(body)`, 8..1024 | `uint64be(unix_ms) \| extensions` | `k2`, from `DH(e, S)` and `DH(u, S)` | `t1` |
| `t1` | 16 | `tag(k2, body')` | none | |

**Server checks.** The server reads 42 bytes, then derives `k1` and
unmasks `head`. It fails the handshake unless:

- `uid` names a user;
- `8 ≤ len(body) ≤ 1024`;
- `t1` verifies;
- `|now − unix_ms| ≤ 2 min`;
- `E[:16]` was not seen in the last 4 minutes, at least. The replay cache
  MUST cover the whole time window.

**Server hello.** The server generates `f, F`, then:

    absorb(F);  mix(DH(f, E));  k3 = mix(DH(f, U))
    head  = xor(k3, "head", uint16be(len(ext)));  absorb(head)
    ext'  = xor(k3, "body", ext);  t2 = tag(k3, ext');  absorb(ext' | t2)
    s2c   = key("s2c")
    message = F | head | ext' | t2

| Field | Bytes | Plaintext | Masked with | Authenticated by |
|---|---|---|---|---|
| `F` | 32 | ephemeral public key | none | `t2`, through `h` |
| `head` | 2 | `len(ext)` | `k3`, from `DH(f, E)` and `DH(f, U)` | `t2`, through `h` |
| `ext'` | `len(ext)`, 0..1024 | extensions | `k3` | `t2` |
| `t2` | 16 | `tag(k3, ext')` | none | |

The client requires `len(ext) ≤ 1024` and a valid `t2`. Note that the
`body'` and `ext'` absorbed above are the masked bytes.

**Properties.**

- Only the holder of `s` can produce `t2`, and only the holder of `u` can
  produce `t1`.
- `c2s` and `s2c` depend on ephemeral DH results: `c2s` on `DH(e, S)`, and
  `s2c` also on `DH(f, E)` and `DH(f, U)`.
- Fields and lengths are masked, so nothing in a hello is fixed except its
  alphabet. The `uid` travels masked under `k1`, which takes `s` to
  derive; with a fresh `E` in every hello, it never repeats on the wire.

**Encoding.** The client hello is ASCII encoded with the up table and the
server hello with the down table. Each is followed directly by that
direction's packed stream.

## Session

On TCP:

1. The client sends its hello together with its first packed bytes in one
   write (0-RTT).
2. The client verifies the server hello on its first read. A failure ends
   the session.
3. The server sends its hello together with its first packed bytes in one
   write, so its first bytes on the wire are timed by its data.

A server that fails a handshake MUST NOT send anything of its own. It
SHOULD hand the connection to a fallback, a service of the operator's
choosing, replaying every byte received so far and relaying the rest both
ways, so that a probe only ever talks to the fallback.

*Informative.* The reference server fails a handshake at the first byte
outside the layout its first byte tells (an HTTP request at its first
`'\r'`, a TLS record within its first few bytes), when the hello fails to
verify, after 1 s without a first byte (a client that waits for the server
to speak, as SMTP or SSH do, hears the fallback's greeting), 3 s without
further input, 30 s in all, or 16 KiB of input. It requires a fallback, so
that no server answers probes in a way common to all servers. A fallback
is `host:port` or an `http://` or `https://` URL, which names the same
`host:port` (port 80 or 443 by default); either way the connection is
relayed raw, so a fallback can be a website, a port forward or the next
proxy of a chain. A user that is blocked, or has used up their data quota,
fails the handshake the same way, after it verifies; so does a native UDP
hello, which gets no reply.

The packed streams carry tsumux.

## tsumux

tsumux is a sequence of frames:

    type(1) | stream id(4, big endian) | length(2, big endian) | payload

`length ≤ 16384`. A larger length is a protocol error. A protocol error
ends the session.

| Field | Bytes | Value |
|---|---|---|
| type | 1 | below |
| stream id | 4, big endian | the stream; 0 for ping and pong |
| length | 2, big endian | `≤ 16384` |
| payload | length | by type |

| type | name | plane | payload |
|------|--------|---------|----------------------------------|
| 0x00 | data | data | stream bytes |
| 0x01 | open | control | kind(1) \| address |
| 0x02 | fin | control | none: sender writes no more |
| 0x03 | reset | control | none: stream aborted both ways |
| 0x04 | window | control | uint32be credit increment |
| 0x05 | dgram | data | one datagram |
| 0x06 | ping | control | 8 bytes, echoed in a pong |
| 0x07 | pong | control | the ping's payload |

| kind | stream | open address | carries |
|---|---|---|---|
| 0 | byte stream | target | TCP: data, with flow control |
| 1 | datagram stream | empty | UDP over TCP: dgram, each an `address \| payload` |
| 2 | expose | names | names served on the server's reverse port; see Reverse proxy |

- **Types.** 0x08..0x7F are reserved; receiving one is a protocol error.
  0x80..0xFF are extensions; receivers that do not know one MUST skip it.
- **Stream ids.** The client opens streams with odd ids starting at 1 and
  increasing by 2. The server opens streams with even ids starting at 2,
  only as Reverse proxy allows. Ping and pong use id 0. An open frame for
  an id already in use, an id of the receiver's own parity, an even id on a
  session where the server may not open streams, or with an empty payload
  is a protocol error. Frames for unknown ids are ignored, since they race
  closes.
- **Kinds.** 0 is a byte stream to the address in the open frame. 1 is a
  datagram stream; its open address is empty. 2 exposes names (see Reverse
  proxy). A server MUST reset a stream of a kind it does not know.
- **0-RTT.** Data and datagrams MAY follow an open frame at once. A server
  that cannot take a stream resets it.
- **Flow control.** Each direction of a byte stream starts with 262144
  bytes of credit. Window frames add credit. A sender MUST NOT exceed its
  credit; unread data beyond what a receiver granted is a protocol error.

  *Informative.* The reference receiver returns credit after reading a
  quarter of its window. It doubles the window, up to 16 MiB, when the
  window was drained in under two round trips. Slow readers therefore
  never hold more than their current window.
- **Ending.** fin half-closes. A stream ends when both sides have sent fin,
  or on reset. Closing before the peer's fin sends reset.
- **Datagrams.** dgram frames are unreliable. A sender MAY drop them under
  congestion instead of queueing them, and a receiver MAY drop them when
  its queue is full.
- **Liveness.** A side MUST answer every ping with a pong. Silence alone
  does not end a session: a side MAY end one only when a ping of its own
  has heard nothing back, no frame at all, for 30 s. A side SHOULD NOT
  ping a session at rest more often than every two minutes, so that a
  peer on a phone can let its radio sleep. A client MAY end a session
  that has no streams. Before it does, it SHOULD ping and wait for the
  pong, so that the frames it sent last have arrived.

  *Informative.* The reference implementation checks each session at
  random intervals in `[10 s, 20 s)`. It pings at a check while frames
  other than ping and pong arrive, since pongs measure the round-trip
  time that window tuning needs. It pings on its first write, and on any
  write after 10 s of silence, so a dead connection is found out as soon
  as something uses it. It pings after two minutes of silence, which
  keeps NAT mappings and finds vanished peers. The client retires a
  session that has had no stream, or has heard nothing, for a minute.
  A retired session takes no new streams, so new streams go to a new
  session rather than to a connection that may have died unnoticed. Once
  its streams have ended, it ends as above. A session at rest thus sends
  nothing. TCP keepalives start after five minutes of silence rather than
  Go's 15 s.

*Informative.* The reference writer gathers each write from control
frames and datagrams first, then data frames from the streams that have
data and credit, one frame per stream in turn, up to 64 KiB of data. A
bulk stream thus delays others by at most one write, a stalled stream
holds only its window, and control frames never wait behind data, so flow
control cannot deadlock.

| Constant | Value |
|---|---|
| largest payload | 16384 bytes |
| initial credit, each direction of a byte stream | 262144 bytes |
| silence after a ping of one's own before a side MAY end the session | 30 s |
| least interval between pings of a session at rest | 2 min |

## Proxy

Addresses use the SOCKS5 encoding:

    atyp(1) | host | port(2, big endian)

where atyp 1 is IPv4 (4 bytes), 3 is a domain name (a length byte, 1..255,
then the name) and 4 is IPv6 (16 bytes).

| atyp | host | address bytes |
|---|---|---|
| 1 | IPv4, 4 bytes | 7 |
| 3 | length(1), then a name of 1..255 bytes | 4 + length |
| 4 | IPv6, 16 bytes | 19 |

- **TCP.** A kind-0 open frame, or the head of a kind-0 QUIC stream,
  carries the target address. The server dials the target and relays bytes
  both ways.
- **UDP.** Every datagram is `address | payload`. From client to server the
  address is the destination; from server to client it is the source. The
  server relays each association through one unconnected UDP socket (full
  cone). It resolves each domain name once per association. A SOCKS5 UDP
  request minus its first 3 bytes is already a tsudoku datagram.

The client accepts SOCKS5 (CONNECT and UDP ASSOCIATE, no authentication)
and HTTP CONNECT on one port. It spreads streams over a small pool of
sessions.

*Informative.* The reference client routes each connection, and each
datagram of an association, by its target: reject, direct or proxy. It
matches domain names against domain rules and IP addresses against IP
rules, and never resolves a name to route it. A proxied name goes to the
server unresolved, so the server's resolver answers it, out of reach of
local DNS tampering; a direct name is resolved by DNS over HTTPS. Thus
the rules that send a region's domains direct also decide that only those
are resolved locally.

## Reverse proxy

A client MAY expose services of its side on the server's reverse port,
where anyone reaches them in their own protocols. The client names each
service; the server decides which names a user may take.

- **Expose.** The client opens a kind-2 tsumux stream whose open address
  lists the names, each `len(1) | name` with `len ≥ 1`. The server answers
  on the stream with one byte per name, in order: 0 if it takes the name,
  1 if not. Neither side sends more. The names stay exposed until the
  stream ends, by a reset or with the session.
- **Server-opened streams.** While the client has an expose stream open on
  a session, the server MAY open streams on that session, with even ids.
  Such a stream is of kind 0; its address is `len(1) | name | address`,
  where the name is one the server took from this session and the address
  is the visitor's, in the SOCKS5 encoding, for the client's logs. The
  client connects the stream to the name's service and relays bytes both
  ways, or resets it. Data MAY follow the open frame at once.
- **Native UDP.** Kind 2 is not used on QUIC streams; a server resets it
  there, as any unknown kind.

| Stream | Opened by | Address | Then |
|---|---|---|---|
| expose, kind 2 | client | names, each `len(1) \| name` | server: a byte per name, 0 taken, 1 refused |
| exposed, kind 0, even id | server | `len(1) \| name \| visitor address` | the service's bytes, both ways |

*Informative.* The reference server takes a name if it is in the form
below, the user's configuration lists it, or `*`, and the server has a
reverse port; a later expose of the same name wins. A name is a host in
lower case, a host and a path prefix (`example.com/music`), a path prefix
alone (`/music`, or `/` for any), `ssh` or `minecraft`; a path prefix
other than `/` does not end in `/`. The reverse port is a TCP port of its own. The server
reads the first bytes of each connection there:

| First bytes | Name |
|---|---|
| an HTTP request | per request: the longest exposed host and path prefix, at `/` boundaries, else path prefix alone; `404` for none. Each request goes over a stream of its own, with `X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto` |
| `SSH-` | `ssh` |
| a Minecraft handshake | `minecraft` |
| anything else | none: the connection is closed |

The bytes read go out with the open frame, or after it.

## UDP

A server MAY serve native UDP; if it does, on the same port as TCP, where
it takes both stream kinds, as on TCP. A client sends UDP associations over
native UDP, or as kind-1 tsumux streams (UDP over TCP). It MAY send TCP
connections over native UDP too (TCP over UDP), instead of as kind-0 tsumux
streams.

**Native UDP handshake.**

1. The client sends the ASCII-encoded client hello as one datagram. Its
   padding is bounded so that the datagram fits 1400 bytes. The reference
   bound is `min(255, ⌊1400 / (4(1+r))⌋ − 70)` padding-record bytes.
2. The server answers with the ASCII-encoded server hello as one datagram.
3. Session keys and checks are as for TCP. Datagrams use the datagram codec,
   keyed with `c2s` and `s2c` respectively. Both ends also derive
   `export = HKDF-Expand(ck, "export", 32)`.

**Framing.** Each datagram's plaintext is `head(1) | body`, and datagrams
SHOULD NOT exceed 1400 bytes.

- `head = 0`: `body` is one whole message.
- otherwise `head = count<<4 | index`, with `2 ≤ count ≤ 15` and
  `index < count`, and `body = id(2, big endian) | piece`. A message is the
  concatenation of the pieces with one `id`, in index order. A sender
  numbers its fragmented messages in turn, adding 1 to `id` (mod 2^16)
  for each.

| head | body |
|---|---|
| 0 | a whole message |
| `count<<4 \| index`, `2 ≤ count ≤ 15`, `index < count` | `id(2, big endian) \| piece` |

Senders drop messages that would need more than 15 datagrams. Receivers
MUST bound how many partial messages they keep. The reference keeps 32:
when a message `id` begins, it drops the partial message `id − 32`, which
is lost by then, and all of them if 32 are still pending. Empty messages
are ignored.

**Session.** One native UDP session is one client socket, so one client
address.

- The client sends the hello before each datagram until a valid server
  hello arrives, so whatever retransmits its data also retransmits the
  hello. Data datagrams MAY follow the first hello at once.
- The server answers a byte-identical repeat of the accepted hello from the
  same address with the same reply. The replay cache rejects that hello
  from anywhere else.
- The server drops datagrams from unknown addresses that are not a valid
  hello, without reply. It MAY forget an address after 60 s without a
  valid datagram.

**QUIC.** Each message is one QUIC packet (RFC 9000) of one QUIC
connection between the client and the server, so lost datagrams are
resent within a round trip instead of when the application times out.

- TLS 1.3 uses ALPN `"tsudoku"`. The server presents a certificate for
  the Ed25519 key whose seed is `export`; the client accepts that key
  alone, so TLS authenticates the same ends as the session, without CAs
  or names.
- Each UDP association, and each TCP connection over UDP, is one
  client-opened bidirectional stream. The stream starts with its kind, as
  a tsumux open frame does:

  | kind | then |
  |---|---|
  | 0 | the target address, then the TCP bytes |
  | 1 | messages `uint16be(length) \| proxy datagram` |

  A server MUST reset a stream of an unknown kind. A kind-0 stream ends as
  a TCP connection does: FIN half-closes, a reset aborts both ways. A side
  that has sent FIN MUST NOT then reset its sending part, which would
  discard its unacknowledged data; it may still stop reading. Either side
  ends an association by resetting the stream.
- QUIC packets SHOULD NOT exceed 1452 bytes, so each takes at most two
  datagrams.

*Informative.* The reference client keeps one QUIC connection, offering
X25519 alone so that its first flight fits one packet. Its idle timeout
is 30 s. While the connection carries streams, the client sends an
empty QUIC DATAGRAM frame at random intervals in `[10 s, 20 s)` to keep
it, and the NATs on its path, alive. A new connection starts with a new
socket and a new hello. Both ends use BBR congestion control: on a long
path with random loss, a loss-based controller such as Reno keeps a small
fraction of the bandwidth.

A native UDP datagram, outermost first:

| Layer | Layout | See |
|---|---|---|
| datagram | whole 5-byte groups: selector, then data and padding symbols | Datagram codec |
| plaintext | `head(1) \| body` | Framing |
| message | one QUIC packet, whole or in pieces | QUIC |
| QUIC stream, one per association or TCP connection | `kind(1)`, then for kind 0 `address \| TCP bytes`, for kind 1 `uint16be(length) \| proxy datagram`, repeated | QUIC |
| proxy datagram | `address \| payload` | Proxy |

## httpht

httpht carries the TCP byte stream of a session over HTTP requests, so
that it can pass through CDNs and HTTP proxies.

**Port sharing.** The server listens for httpht on its TCP port. A
connection that fails the tsudoku handshake and begins with `GET `,
`POST `, `HEAD `, `PUT `, `DELETE `, `OPTIONS ` or `PATCH ` is served as
HTTP/1.1. Each request is routed on its own, since CDNs pool origin
connections: httpht requests go to httpht, any other request to the
fallback, as by a reverse proxy, or `404` without one.

**Tokens.** Every request is `POST <prefix>/<token>`. The prefix is chosen
by the client configuration and ignored by the server.

    token  = base64url(nonce(12) | masked(21) | tag(8) | padding(0..15))
    masked = (sid(16) | kind(1) | seq(uint32be)) XOR SHAKE256(k | nonce)[:21]
    tag    = HMAC-SHA256(k, nonce | masked)[:8]
    k      = H("tsudoku httpht" | S_text)

- `S_text` is the server public key as configured: the base64url string.
- `nonce` and `padding` are random.
- `kind` is 0 for push and 1 for pull.
- A request with an invalid token, an unknown kind or another method is
  not httpht's (see Port sharing).

| Token field | Bytes | Value |
|---|---|---|
| nonce | 12 | random |
| masked | 21 | `sid(16) \| kind(1) \| seq(4)`, masked |
| tag | 8 | `HMAC-SHA256(k, nonce \| masked)[:8]` |
| padding | 0..15 | random |

Paths are therefore fresh, of random length, and fixed only in the prefix.

**Connections.** A random `sid` names one carried connection. Its bytes are
exactly those of a TCP session.

- **Push.** The request body carries up to 262144 upstream bytes. Push
  `seq` counts from 0. The server reorders pushes by `seq` within a window
  of 16 and rejects repeats and pushes beyond the window with `400`. The response is
  an empty `200` once the bytes are accepted; the server MAY delay it as
  backpressure. Clients keep at most 4 pushes in flight, and send no push
  16 or more beyond the oldest one not yet answered.
- **Pull.** The response streams downstream bytes. The server flushes after
  every write and ends the response at a random time in `[20 s, 40 s)`.
  Pull `seq` counts from 0, and a newer pull supersedes an older one. The
  server refuses with `404` a pull whose `seq` is not above every pull it
  has accepted, so a repeated request never splits the downstream. The
  client keeps exactly one pull open, opening the next as soon as one ends.
  The server ends a pull only between writes, so no byte is lost unless the
  response breaks, which ends the connection.
- **Responses.** All carry `Cache-Control: no-store` and
  `Content-Type: application/octet-stream`. Requests are POSTs with
  unique paths, so caches never serve or freeze them.
- **Lifecycle.**
  - Pull 0, or any push with `seq < 16`, may start a connection, since
    concurrent pushes race each other. Other requests for an unknown
    `sid` get `404`.
  - The server ends a connection after 60 s without requests.
  - A client fails its connection on any response other than `200`.

| | push, kind 0 | pull, kind 1 |
|---|---|---|
| carries | upstream | downstream |
| request body | up to 262144 bytes | empty |
| response | empty `200` once the bytes are accepted | the bytes, streamed, until a random time in `[20 s, 40 s)` |
| `seq` | from 0; reordered within 16; repeats get `400` | from 0; above every pull accepted, else `404` |
| in flight | at most 4 | exactly 1 |

A CDN in front of httpht MUST pass streaming responses through without
buffering them whole. Otherwise downstream latency rises to the pull
duration.

*Informative.* The reference client is configured with a URL, whose scheme
chooses TLS (`https`) or not, whose host is the TLS server name and the
`Host` header, and whose path is the prefix. It may dial another address
than the URL's host, such as a preferred IP address of the CDN. It speaks
HTTP/1.1 or HTTP/2, or HTTP/3 to an `https` URL, with a QUIC handshake
shaped like Chrome's; the server only ever sees what the CDN forwards. Over
httpht, UDP associations travel as tsumux datagram streams.

## Versioning

- The protocol name `"tsudoku/1"` is bound into the handshake. Peers of
  different major versions fail the handshake, so the server falls back.
- New capabilities go in hello extensions (ignored when unknown), tsumux
  extension frames 0x80..0xFF (skipped when unknown), new stream kinds,
  of tsumux and QUIC streams alike (reset when unknown).
- httpht kinds 2..255 are reserved.
- Fixed constants are part of version 1:
  - the stream labels;
  - the 16384-symbol epoch;
  - the 288-grid tables;
  - the frame layouts.


## Test vectors

All bytes are hex unless noted.

**Sudoku tables.**

    Grids[0]    = 0 1 2 3 2 3 0 1 1 0 3 2 3 2 1 0
    Grids[1]    = 0 1 2 3 2 3 0 1 1 2 3 0 3 0 1 2
    Grids[287]  = 3 2 1 0 1 0 3 2 2 3 0 1 0 1 2 3
    Templates[0] = (0 1 4 10 15)   Templates[1] = (0 1 4 11 14)
    Templates[31] = (3 6 9 12 13)

**Stream**, key `"tsudoku"`, label `"test"`.

    first uint32s = 6f270c54 0871976d 9f6bdce8 5cc93a97
    Perm(288)[:16] = 71 31 146 235 202 268 205 80 96 59 124 20 123 256 277 5

**Codecs**, key = `000102…1f` (32 bytes).

    ASCII "tsudoku ascii up": perm[0x00] = 82, perm[0x41] = 272, perm[0xff] = 42
      one encoding of "hi" (rate 0): "NUirqofX"
      one low-entropy encoding of "hi" (rate 0): 072a406d400d6a61
    packed, c2s = s2c = key:
      up grid[:8] = 217 238 272 182 274 3 10 48
      epoch template pairs (up, down) = (2, 15), (2, 20), (22, 24)
      up "tsudoku!" at rate 0 = 6c70919cd4ac6198dc36
      up "tsudoku!" at rate 0, low-entropy = 050b1661412b816f0b60
      low-entropy alphabet A[0], A[64], A[92] = 00 4b 87
      low-entropy group of ranks 256, 184, 36, 142 = 6c834c0586
    datagram, c2s = s2c = key:
      up grid[:4] = 34 45 179 68
      base pair = (17, 26), sel pairs [0..2] = (2, 9), (13, 0), (2, 3)
      up 8707e739c9 decodes to "abc"
      up 243130620c, low-entropy, decodes to "abc"

**Keys**, private key = `0102…20` (32 bytes).

    private    = AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA
    public     = B6N8vBQgk8i3VdwbEOhstCY3StFqqFPtC9_AsrhtHHw
    uid        = ae216c2ef5247a37
    credential = riFsLvUkejcHo3y8FCCTyLdV3BsQ6Gy0JjdK0WqoU-0L38CyuG0cfA

**Handshake primitives.** `S` is the public key above. Run in order:

    h = ck                 = 9b06ffa5418b2bc5eab18638e5975e4a2489dadb16546cf892b101bd97eb5078
    absorb("abc"): h       = be23968ca5fbba9c9e19e20d1728bbc1a0c181eaca8b73d5da1923b121740cd3
    k = mix(42 × 32):  k   = b53b4aa7ff555bd560c0a07fd5921c91b41e8c920b186c6a696589d3c65542e8
                       ck  = 55809f6d569b6941558ca7ae1fb8c495234a87c273579320f3c977858e04c1e4
    key("c2s")             = e2f5fc310f4316b260b5718f4d0731987b4e1d652780e16588bc162568798bfd
    xor(k, "head", 00 × 10)= a7dcf57f51ffe89ab565
    tag(k, "abc")          = 9c30d94d72e097ab5a43bab8b8c1334f

**httpht**, `S_text` as above.

    k = 2c66ddefbd1c0c9a23b08062a4e2739c02c488f598542e30f2afd3fb89c8b110
    token ST8n-enyjrbLB9C86nSBeBmRiQutZHk2a4UgG3e6dxQupABXvl9-16V_1aU44FQHpSUNDz8
      = sid 000102…0f, kind 1 (pull), seq 7
