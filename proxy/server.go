package proxy

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/mux"
	"github.com/SUDOKU-ASCII/tsudoku/session"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

const dialTimeout = 10 * time.Second

// Server accepts sessions and connects their streams to the targets.
type Server struct {
	// Users limits the users; their handshakes go to the fallback when
	// they are blocked or out of data. Nil: every user is unlimited.
	Users *users.Users
	// Outbound is the SOCKS5 server that targets are reached through;
	// nil reaches them directly.
	Outbound *Socks

	hs       *session.Server
	dialer   net.Dialer
	fallback *Fallback
	web      conns // HTTP connections, when served
	exposed  exposed
}

// NewServer returns a server whose failed connections go to fallback, nil
// for none. If web is not nil, connections that fail as an HTTP request
// are served by web instead, as by a web server on the same port; this is
// how httpht arrives, and web passes other requests on to the fallback.
func NewServer(hs *session.Server, fallback *Fallback, web http.Handler) *Server {
	s := &Server{hs: hs, dialer: net.Dialer{Timeout: dialTimeout}, fallback: fallback}
	if web != nil {
		s.web = make(conns)
		go (&http.Server{Handler: web, IdleTimeout: 2 * time.Minute, ErrorLog: quiet}).Serve(s.web)
	}
	return s
}

// Serve accepts connections on ln until ln fails.
func (s *Server) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.serveConn(c)
	}
}

func (s *Server) serveConn(c net.Conn) {
	p := &probe{Conn: c, start: time.Now()}
	sc, uid, err := s.hs.Handshake(p)
	var u *users.User
	if err == nil {
		u, err = s.Users.Admit(uid)
	}
	if err != nil {
		if u != nil { // known, but blocked or out of data
			logs.Debug.Printf("%v › %v · fallback: %v", u, c.RemoteAddr(), err)
		} else {
			logs.Debug.Printf("%v › fallback: %v", c.RemoteAddr(), err)
		}
		if s.web != nil && isHTTP(p.sent) {
			c.SetReadDeadline(time.Time{})
			s.web <- &replayed{c, io.MultiReader(bytes.NewReader(p.sent), c)}
			return
		}
		s.fallback.serve(c, p.sent, &s.dialer)
		return
	}
	defer u.Session()()
	p.Conn = u.Wire(c, len(p.sent))
	p.pass()
	sess := mux.Server(u.Throttle(sc))
	var who string // for the log; "" costs nothing to log
	if logs.Debug.On() {
		who = u.String() + " › " + c.RemoteAddr().String()
		logs.Debug.Printf("%s · session over %s", who, c.RemoteAddr().Network())
	}
	for {
		st, err := sess.Accept()
		if err != nil {
			logs.Debug.Printf("%s · session ends: %v", who, err)
			return
		}
		go s.serveStream(st, sess, u, who)
	}
}

func (s *Server) serveStream(st *mux.Stream, sess *mux.Session, u *users.User, who string) {
	switch st.Kind() {
	case mux.KindStream:
		s.connect(st, st.Addr(), who)
	case mux.KindDatagram:
		s.serveDatagrams(st, who)
	case mux.KindExpose:
		s.expose(st, sess, u)
	default: // a kind from a later version
		st.Close()
	}
}

// connect relays conn to the target whose address, encoded, is a.
func (s *Server) connect(conn net.Conn, a []byte, who string) {
	t, rest, err := parseAddr(a)
	if err != nil || len(rest) > 0 {
		conn.Close()
		return
	}
	var c net.Conn
	if s.Outbound != nil {
		c, err = s.Outbound.dial(a)
	} else {
		c, err = s.dialer.Dial("tcp", t.String())
	}
	if logs.Debug.On() {
		logs.Debug.Printf("%s · tcp %v%s", who, t, failure(err))
	}
	if err != nil {
		conn.Close()
		return
	}
	relay(conn, c)
}

// failure is ": err" for the log, "" for no error, or a rejection, which
// the action tells.
func failure(err error) string {
	if err == nil || err == errReject {
		return ""
	}
	return ": " + err.Error()
}

// Datagrams is one UDP association, carried by a mux datagram stream or a
// QUIC stream. Each datagram is an address followed by the payload.
type Datagrams interface {
	ReadDatagram() ([]byte, error)
	WriteDatagram([]byte) error
	Close() error
}

// serveDatagrams relays an association through a socket of its own, or
// an association of the outbound's.
func (s *Server) serveDatagrams(d Datagrams, who string) {
	defer d.Close()
	var u Datagrams
	var err error
	if s.Outbound != nil {
		u, err = s.Outbound.associate()
	} else {
		u, err = listenDatagrams(resolve)
	}
	logs.Debug.Printf("%s · udp%s", who, failure(err))
	if err != nil {
		return
	}
	defer u.Close()
	go func() {
		defer d.Close()
		pass(d, u)
	}()
	pass(u, d)
}

// pass writes to dst what src reads until src fails.
func pass(dst, src Datagrams) {
	for {
		p, err := src.ReadDatagram()
		if err != nil {
			return
		}
		dst.WriteDatagram(p)
	}
}

// sockDatagrams is an association on an unconnected UDP socket, so any host
// may answer (full cone): written datagrams go to their address, replies
// read carry their source address.
type sockDatagrams struct {
	*net.UDPConn
	resolve func(string) (netip.Addr, error)
	names   map[string]netip.Addr // resolved once per association
	// A read that fills the buffer may be truncated, but it also makes the
	// datagram too large for WriteDatagram, which drops it.
	buf [maxAddr + mux.MaxDatagram]byte
}

func listenDatagrams(resolve func(string) (netip.Addr, error)) (*sockDatagrams, error) {
	pc, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, err
	}
	return &sockDatagrams{UDPConn: pc, resolve: resolve, names: make(map[string]netip.Addr)}, nil
}

func (u *sockDatagrams) ReadDatagram() ([]byte, error) {
	n, from, err := u.ReadFromUDPAddrPort(u.buf[maxAddr:])
	if err != nil {
		return nil, err
	}
	h := appendAddr(u.buf[:0], addr{ip: from.Addr().Unmap(), port: from.Port()})
	msg := u.buf[maxAddr-len(h) : maxAddr+n]
	copy(msg, h)
	return msg, nil
}

// WriteDatagram drops what it cannot send, as UDP does.
func (u *sockDatagrams) WriteDatagram(p []byte) error {
	a, data, err := parseAddr(p)
	if err != nil {
		return nil
	}
	ip, ok := a.ip, a.ip.IsValid()
	if !ok {
		if ip, ok = u.names[a.host]; !ok {
			if ip, err = u.resolve(a.host); err != nil {
				return nil
			}
			u.names[a.host] = ip
		}
	}
	u.WriteToUDPAddrPort(data, netip.AddrPortFrom(ip, a.port))
	return nil
}

func resolve(host string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, err
	}
	return ips[0].Unmap(), nil
}
