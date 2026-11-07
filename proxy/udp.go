package proxy

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/session"
)

// Native UDP: each association is one client socket, one session and, on
// the server, one client address. An empty message is a keepalive, which
// the server echoes.
const (
	udpIdle    = 60 * time.Second // silence that ends an association
	keepMin    = 15 * time.Second // keepalives fall at random in [min, max)
	keepMax    = 25 * time.Second
	udpBacklog = 128 // datagrams queued per association
)

var errIdle = errors.New("proxy: association idle")

// packets recycles the buffers of datagrams queued to associations.
var packets = sync.Pool{New: func() any { return new([session.MaxPacket]byte) }}

func recycle(b []byte) { packets.Put((*[session.MaxPacket]byte)(b[:session.MaxPacket])) }

// ServeUDP serves native UDP sessions on pc until pc fails. Datagrams that
// are neither from a known address nor a valid hello get no reply.
func (s *Server) ServeUDP(pc *net.UDPConn) error {
	var mu sync.Mutex
	peers := make(map[netip.AddrPort]*udpPeer)
	buf := make([]byte, 64<<10)
	for {
		n, from, err := pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			return err
		}
		pkt := buf[:n]
		mu.Lock()
		u := peers[from]
		mu.Unlock()
		switch {
		case u == nil:
			reply, p, _, err := s.hs.AcceptPacket(pkt)
			if err != nil {
				continue
			}
			u = &udpPeer{pc: pc, to: from, p: p, hello: bytes.Clone(pkt), reply: reply,
				in: make(chan []byte, udpBacklog), idle: time.NewTimer(udpIdle), done: make(chan struct{})}
			mu.Lock()
			peers[from] = u
			mu.Unlock()
			pc.WriteToUDPAddrPort(reply, from)
			go func() {
				ServeDatagrams(u)
				mu.Lock()
				delete(peers, from)
				mu.Unlock()
			}()
		case bytes.Equal(pkt, u.hello): // the server hello was lost
			pc.WriteToUDPAddrPort(u.reply, from)
		case len(pkt) <= session.MaxPacket: // larger ones no client sends
			b := packets.Get().(*[session.MaxPacket]byte)
			select {
			case u.in <- b[:copy(b[:], pkt)]:
			default: // backlog full: drop, as UDP would
				packets.Put(b)
			}
		}
	}
}

// udpPeer is the server end of a native UDP association.
type udpPeer struct {
	pc           *net.UDPConn
	to           netip.AddrPort
	p            *session.Packets
	hello, reply []byte
	in           chan []byte
	held         []byte // the packet of the last message returned
	idle         *time.Timer
	done         chan struct{}
	once         sync.Once
}

// ReadDatagram returns the next message; it is valid until the next call.
func (u *udpPeer) ReadDatagram() ([]byte, error) {
	if u.held != nil {
		recycle(u.held)
		u.held = nil
	}
	for {
		select {
		case pkt := <-u.in:
			msg, ok := u.p.Decode(pkt)
			if ok {
				u.idle.Reset(udpIdle)
			}
			if ok && len(msg) > 0 {
				u.held = pkt
				return msg, nil
			}
			recycle(pkt)
			if ok {
				u.WriteDatagram(nil)
			}
		case <-u.idle.C:
			return nil, errIdle
		case <-u.done:
			return nil, net.ErrClosed
		}
	}
}

func (u *udpPeer) WriteDatagram(msg []byte) error {
	return u.p.Encode(msg, func(b []byte) error {
		_, err := u.pc.WriteToUDPAddrPort(b, u.to)
		return err
	})
}

func (u *udpPeer) Close() error {
	u.once.Do(func() { close(u.done) })
	return nil
}

// DialUDP opens a native UDP association. It does not wait for the server:
// datagrams written right away follow the hello.
func (c *Client) DialUDP() (Datagrams, error) {
	u := &udpClient{c: c, done: make(chan struct{})}
	if err := u.relink(); err != nil {
		return nil, err
	}
	go u.keepalive()
	return u, nil
}

// udpClient is the client end of a native UDP association. A server silent
// for udpIdle gets a fresh link: a new socket, so a new client address.
type udpClient struct {
	c        *Client
	link     atomic.Pointer[udpLink]
	lastRecv atomic.Int64 // unix ns
	buf      [64 << 10]byte
	done     chan struct{}
	once     sync.Once
}

type udpLink struct {
	conn   net.Conn
	hello  []byte
	p      *session.Packets
	finish func([]byte) error
	ready  atomic.Bool // the server hello arrived
}

func (u *udpClient) relink() error {
	conn, err := net.Dial("udp", u.c.server)
	if err != nil {
		return err
	}
	hello, p, finish, err := u.c.hs.PacketHello()
	if err != nil {
		conn.Close()
		return err
	}
	l := &udpLink{conn: conn, hello: hello, p: p, finish: finish}
	u.lastRecv.Store(time.Now().UnixNano())
	if old := u.link.Swap(l); old != nil {
		old.conn.Close()
	}
	select {
	case <-u.done:
		conn.Close()
	default:
		conn.Write(hello)
	}
	return nil
}

// keepalive resends the hello until the server answers, then keeps the
// association alive, and relinks when the server has gone silent.
func (u *udpClient) keepalive() {
	retry := time.Second
	for {
		l := u.link.Load()
		wait := keepMin + rand.N(keepMax-keepMin)
		if !l.ready.Load() {
			wait, retry = retry, min(2*retry, keepMax)
		}
		select {
		case <-time.After(wait):
		case <-u.done:
			return
		}
		switch {
		case time.Since(time.Unix(0, u.lastRecv.Load())) > udpIdle:
			if u.relink() == nil {
				retry = time.Second
			}
		case !l.ready.Load():
			l.conn.Write(l.hello)
		default:
			u.WriteDatagram(nil)
		}
	}
}

// ReadDatagram returns the next message; it is valid until the next call.
func (u *udpClient) ReadDatagram() ([]byte, error) {
	for {
		l := u.link.Load()
		n, err := l.conn.Read(u.buf[:])
		if err != nil {
			select {
			case <-u.done:
				return nil, net.ErrClosed
			default:
			}
			if u.link.Load() != l || errors.Is(err, syscall.ECONNREFUSED) {
				continue // relinked, or the server is not up (yet)
			}
			return nil, err
		}
		pkt := u.buf[:n]
		if !l.ready.Load() {
			if l.finish(pkt) == nil {
				l.ready.Store(true)
				u.lastRecv.Store(time.Now().UnixNano())
			}
			continue
		}
		if msg, ok := l.p.Decode(pkt); ok {
			u.lastRecv.Store(time.Now().UnixNano())
			if len(msg) > 0 {
				return msg, nil
			}
		}
	}
}

func (u *udpClient) WriteDatagram(msg []byte) error {
	l := u.link.Load()
	return l.p.Encode(msg, func(b []byte) error {
		_, err := l.conn.Write(b)
		return err
	})
}

func (u *udpClient) Close() error {
	u.once.Do(func() {
		close(u.done)
		u.link.Load().conn.Close()
	})
	return nil
}
