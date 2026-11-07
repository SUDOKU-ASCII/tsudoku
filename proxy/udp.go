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
)

// Native UDP carries QUIC (docs/protocol.md, "UDP"). Each client socket is
// one native UDP session: an ASCII hello, then datagram-codec datagrams,
// each carrying one QUIC packet. udpServer and udpLink present these
// sessions to quic-go as the net.PacketConn it runs on, so that nothing
// QUIC-shaped reaches the wire, and nothing reaches QUIC that did not come
// from an authenticated session.

// socket is what quic-go may use of a *net.UDPConn besides reads and
// writes: deadlines, buffer sizes and the DF bit. Leaving out ReadMsgUDP
// and WriteMsgUDP keeps quic-go to ReadFrom and WriteTo.
type socket interface {
	Close() error
	LocalAddr() net.Addr
	SetDeadline(time.Time) error
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
	SetReadBuffer(int) error
	SetWriteBuffer(int) error
	SyscallConn() (syscall.RawConn, error)
}

// udpServer is the server's sessions on one socket, one per client address.
// ReadFrom answers hellos and returns the QUIC packets of the sessions;
// WriteTo encodes a packet for the session of its address.
type udpServer struct {
	socket
	pc    *net.UDPConn
	hs    *session.Server
	mu    sync.RWMutex
	peers map[netip.AddrPort]*udpPeer
	swept time.Time
}

type udpPeer struct {
	addr         *net.UDPAddr // as QUIC knows the peer
	p            *session.Packets
	hello, reply []byte
	send         func([]byte) error
	seen         time.Time // of the last packet; owned by ReadFrom
}

func newUDPServer(pc *net.UDPConn, hs *session.Server) *udpServer {
	return &udpServer{socket: pc, pc: pc, hs: hs, peers: make(map[netip.AddrPort]*udpPeer), swept: time.Now()}
}

func (s *udpServer) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, from, err := s.pc.ReadFromUDPAddrPort(b)
		if err != nil {
			return 0, nil, err
		}
		pkt := b[:n]
		s.mu.RLock()
		u := s.peers[from]
		s.mu.RUnlock()
		switch {
		case u == nil:
			s.accept(pkt, from)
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
	reply, p, _, err := s.hs.AcceptPacket(hello)
	if err != nil {
		return // no reply, as from a closed port
	}
	now := time.Now()
	u := &udpPeer{addr: net.UDPAddrFromAddrPort(from), p: p, hello: bytes.Clone(hello), reply: reply, seen: now,
		send: func(b []byte) error { _, err := s.pc.WriteToUDPAddrPort(b, from); return err }}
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
	server *net.UDPAddr
	hello  []byte
	p      *session.Packets
	finish func([]byte) error
	ready  atomic.Bool // the server hello arrived
}

func dialLink(hs *session.Client, server string) (*udpLink, error) {
	ra, err := net.ResolveUDPAddr("udp", server)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUDP("udp", nil, ra)
	if err != nil {
		return nil, err
	}
	hello, p, finish, err := hs.PacketHello()
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &udpLink{socket: conn, conn: conn, server: ra, hello: hello, p: p, finish: finish}, nil
}

func (l *udpLink) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, err := l.conn.Read(b)
		if errors.Is(err, syscall.ECONNREFUSED) {
			continue // the server is not up (yet)
		}
		if err != nil {
			return 0, nil, err
		}
		pkt := b[:n]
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

func (l *udpLink) write(b []byte) error {
	_, err := l.conn.Write(b)
	return err
}
