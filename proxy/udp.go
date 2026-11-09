package proxy

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/session"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

// Native UDP carries QUIC (docs/protocol.md, "UDP"). Each client socket is
// one native UDP session: an ASCII hello, then datagram-codec datagrams,
// each carrying one QUIC packet. udpServer and udpLink present these
// sessions to quic-go as the net.PacketConn it runs on, so that nothing
// QUIC-shaped reaches the wire, and nothing reaches QUIC that did not come
// from an authenticated session.

// socket is what quic-go may use of a *net.UDPConn besides reads and
// writes. Given SyscallConn, quic-go would read and write the file
// descriptor itself, past ReadFrom and WriteTo; without it, it leaves the
// socket buffers alone, so sized sets them.
type socket interface {
	Close() error
	LocalAddr() net.Addr
	SetDeadline(time.Time) error
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

// udpBuffer is the socket buffer size quic-go asks for.
const udpBuffer = 8 << 20

// sized raises the buffers of c towards udpBuffer, as far as the system
// allows.
func sized(c *net.UDPConn) *net.UDPConn {
	c.SetReadBuffer(udpBuffer)
	c.SetWriteBuffer(udpBuffer)
	return c
}

// udpServer is the server's sessions on one socket, one per client address.
// ReadFrom answers hellos and returns the QUIC packets of the sessions;
// WriteTo encodes a packet for the session of its address.
type udpServer struct {
	socket
	pc    *net.UDPConn
	b     *batch
	hs    *session.Server
	users *users.Users
	mu    sync.RWMutex
	peers map[netip.AddrPort]*udpPeer
	swept time.Time
}

type udpPeer struct {
	addr         *net.UDPAddr // as QUIC knows the peer
	p            *session.Packets
	user         *users.User
	hello, reply []byte
	send         func([][]byte) error
	seen         time.Time // of the last packet; owned by ReadFrom
}

func newUDPServer(pc *net.UDPConn, hs *session.Server, us *users.Users) *udpServer {
	return &udpServer{socket: pc, pc: sized(pc), b: newBatch(pc), hs: hs, users: us, peers: make(map[netip.AddrPort]*udpPeer), swept: time.Now()}
}

func (s *udpServer) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		pkt, from, err := s.b.read()
		if err != nil {
			return 0, nil, err
		}
		s.mu.RLock()
		u := s.peers[from]
		s.mu.RUnlock()
		switch {
		case u == nil:
			s.accept(pkt, from)
		case u.user.Count(len(pkt)):
			s.forget(from)
		case bytes.Equal(pkt, u.hello): // the server hello was lost
			s.pc.WriteToUDPAddrPort(u.reply, from)
		default:
			if msg, ok := u.p.Decode(pkt); ok && len(msg) > 0 {
				u.seen = time.Now()
				return copy(b, msg), u.addr, nil
			}
		}
	}
}

// accept answers a datagram from an unknown address if it is a valid hello,
// and forgets the addresses that have been silent for long.
func (s *udpServer) accept(hello []byte, from netip.AddrPort) {
	reply, p, uid, err := s.hs.AcceptPacket(hello)
	var user *users.User
	if err == nil {
		user, err = s.users.Admit(uid)
	}
	if err != nil || user.Count(len(hello)+len(reply)) {
		return // no reply, as from a closed port
	}
	now := time.Now()
	u := &udpPeer{addr: net.UDPAddrFromAddrPort(from), p: p, user: user, hello: bytes.Clone(hello), reply: reply, seen: now}
	write := s.b.writer(from)
	u.send = func(bs [][]byte) error {
		n := 0
		for _, b := range bs {
			n += len(b)
		}
		if user.Count(n) {
			s.forget(from)
			return nil
		}
		return write(bs)
	}
	s.mu.Lock()
	if now.Sub(s.swept) > peerIdle {
		for a, v := range s.peers {
			if now.Sub(v.seen) > peerIdle {
				delete(s.peers, a)
			}
		}
		s.swept = now
	}
	s.peers[from] = u
	s.mu.Unlock()
	s.pc.WriteToUDPAddrPort(reply, from)
}

// forget drops the session of a user out of data: its packets are dropped
// and its QUIC connection idles out.
func (s *udpServer) forget(a netip.AddrPort) {
	s.mu.Lock()
	delete(s.peers, a)
	s.mu.Unlock()
}

func (s *udpServer) peer(a net.Addr) *udpPeer {
	ua, ok := a.(*net.UDPAddr)
	if !ok {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.peers[ua.AddrPort()]
}

// WriteTo never fails: a packet that cannot be sent is lost, as on UDP,
// and QUIC recovers.
func (s *udpServer) WriteTo(b []byte, to net.Addr) (int, error) {
	if u := s.peer(to); u != nil {
		u.p.Encode(b, u.send)
	}
	return len(b), nil
}

// udpLink is a client session on a socket of its own, connected to the
// server.
type udpLink struct {
	socket
	conn   *net.UDPConn
	b      *batch
	write  func([][]byte) error
	server *net.UDPAddr
	hello  []byte
	p      *session.Packets
	finish func([]byte) error
	ready  atomic.Bool // the server hello arrived
}

func dialLink(hs *session.Client, server netip.AddrPort) (*udpLink, error) {
	ra := net.UDPAddrFromAddrPort(server)
	conn, err := net.DialUDP("udp", nil, ra)
	if err != nil {
		return nil, err
	}
	hello, p, finish, err := hs.PacketHello()
	if err != nil {
		conn.Close()
		return nil, err
	}
	b := newBatch(sized(conn))
	return &udpLink{socket: conn, conn: conn, b: b, write: b.writer(netip.AddrPort{}), server: ra, hello: hello, p: p, finish: finish}, nil
}

func (l *udpLink) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		pkt, _, err := l.b.read()
		if errors.Is(err, syscall.ECONNREFUSED) {
			continue // the server is not up (yet)
		}
		if err != nil {
			return 0, nil, err
		}
		if !l.ready.Load() {
			l.ready.Store(l.finish(pkt) == nil)
			continue
		}
		if msg, ok := l.p.Decode(pkt); ok && len(msg) > 0 {
			return copy(b, msg), l.server, nil
		}
	}
}

// WriteTo sends b to the server, preceded by the hello until the server
// hello arrives: QUIC's retransmissions also retransmit the hello. Like
// udpServer.WriteTo, it never fails.
func (l *udpLink) WriteTo(b []byte, _ net.Addr) (int, error) {
	if !l.ready.Load() {
		l.conn.Write(l.hello)
	}
	l.p.Encode(b, l.write)
	return len(b), nil
}
