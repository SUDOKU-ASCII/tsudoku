package proxy

import (
	"encoding/hex"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/route"
)

// Tracker keeps the connections a client carries and counts their bytes,
// for the API. A nil *Tracker keeps nothing and costs nothing.
type Tracker struct {
	mu       sync.Mutex
	conns    map[*Tracked]struct{}
	up, down uint64 // of the closed connections
}

// Tracked is a connection: a TCP connection, or one way of a UDP
// association, through the server or direct.
type Tracked struct {
	ID      string
	Network string // tcp or udp
	Type    string // Socks5, HTTP, or HTTPS for CONNECT
	Source  netip.AddrPort
	Inbound netip.AddrPort // the client's listen
	Host    string         // the target's name; "" if given by address
	IP      netip.Addr     // the target's address; invalid if given by name
	Port    uint16
	Action  route.Action
	Rule    string // the rule that routed it, as route.Router.Route names it
	Start   time.Time

	up, down atomic.Uint64
	close    func() error
	t        *Tracker
}

func NewTracker() *Tracker { return &Tracker{conns: make(map[*Tracked]struct{})} }

// Totals returns the bytes sent up and received down so far. Connections
// count only their own bytes, so that they share no counter.
func (t *Tracker) Totals() (up, down uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	up, down = t.up, t.down
	for c := range t.conns {
		up += c.up.Load()
		down += c.down.Load()
	}
	return up, down
}

// Conns returns the open connections, oldest first.
func (t *Tracker) Conns() []*Tracked {
	t.mu.Lock()
	cs := make([]*Tracked, 0, len(t.conns))
	for c := range t.conns {
		cs = append(cs, c)
	}
	t.mu.Unlock()
	slices.SortFunc(cs, func(a, b *Tracked) int { return a.Start.Compare(b.Start) })
	return cs
}

// Close closes the connection of that ID, or every one for "", and
// reports whether there was one.
func (t *Tracker) Close(id string) bool {
	found := false
	for _, c := range t.Conns() {
		if id == "" || c.ID == id {
			c.close()
			found = true
		}
	}
	return found
}

func (c *Tracked) Up() uint64   { return c.up.Load() }
func (c *Tracked) Down() uint64 { return c.down.Load() }

func (c *Tracked) count(up bool, n int) {
	if n <= 0 {
		return
	}
	if up {
		c.up.Add(uint64(n))
	} else {
		c.down.Add(uint64(n))
	}
}

// remove forgets c, keeping its bytes in the totals. Bytes counted after
// it, by a read or write racing the close, are not kept.
func (c *Tracked) remove() {
	t := c.t
	t.mu.Lock()
	if _, ok := t.conns[c]; ok {
		delete(t.conns, c)
		t.up += c.up.Load()
		t.down += c.down.Load()
	}
	t.mu.Unlock()
}

// add keeps c, giving it an ID, and returns it.
func (t *Tracker) add(c *Tracked, close func() error) *Tracked {
	var id [16]byte
	for i := 0; i < 16; i += 8 {
		v := rand.Uint64()
		for j := range 8 {
			id[i+j] = byte(v >> (8 * j))
		}
	}
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80 // a version 4 UUID
	h := hex.EncodeToString(id[:])
	c.ID = h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
	c.Start, c.t, c.close = time.Now(), t, close
	t.mu.Lock()
	t.conns[c] = struct{}{}
	t.mu.Unlock()
	return c
}

// conn tracks conn, upstream of the application, as c.
func (t *Tracker) conn(conn net.Conn, c *Tracked) net.Conn {
	if t == nil {
		return conn
	}
	tc := &trackedConn{Conn: conn}
	tc.c = t.add(c, tc.Close)
	return tc
}

type trackedConn struct {
	net.Conn
	c *Tracked
}

func (tc *trackedConn) Read(b []byte) (int, error) {
	n, err := tc.Conn.Read(b)
	tc.c.count(false, n)
	return n, err
}

func (tc *trackedConn) Write(b []byte) (int, error) {
	n, err := tc.Conn.Write(b)
	tc.c.count(true, n)
	return n, err
}

func (tc *trackedConn) CloseWrite() error {
	if cw, ok := tc.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return tc.Close()
}

func (tc *trackedConn) Close() error {
	tc.c.remove()
	return tc.Conn.Close()
}

// datagrams tracks d as c.
func (t *Tracker) datagrams(d Datagrams, c *Tracked) Datagrams {
	if t == nil {
		return d
	}
	td := &trackedDatagrams{Datagrams: d}
	td.c = t.add(c, td.Close)
	return td
}

type trackedDatagrams struct {
	Datagrams
	c *Tracked
}

func (td *trackedDatagrams) ReadDatagram() ([]byte, error) {
	p, err := td.Datagrams.ReadDatagram()
	td.c.count(false, len(p))
	return p, err
}

func (td *trackedDatagrams) WriteDatagram(p []byte) error {
	td.c.count(true, len(p))
	return td.Datagrams.WriteDatagram(p)
}

func (td *trackedDatagrams) Close() error {
	td.c.remove()
	return td.Datagrams.Close()
}
