package proxy

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/mux"
	"github.com/SUDOKU-ASCII/tsudoku/session"
)

const negotiateTimeout = 30 * time.Second

// Client serves SOCKS5 and HTTP proxy requests on one listener and carries
// them to the server over a small pool of sessions.
type Client struct {
	server string
	hs     *session.Client
	slots  []slot
	next   atomic.Uint32
	quicMu sync.Mutex
	quic   *quicConn // native UDP

	// Dial connects to the server for a new session; by default over TCP.
	Dial func() (net.Conn, error)
	// OpenUDP opens a UDP association. By default it is a datagram stream
	// on a session (UDP over TCP).
	OpenUDP func() (Datagrams, error)
}

type slot struct {
	mu   sync.Mutex
	sess *mux.Session
}

// NewClient returns a client of the server at address server that spreads
// streams over up to conns sessions, each dialed when first needed.
func NewClient(server string, hs *session.Client, conns int) *Client {
	c := &Client{server: server, hs: hs, slots: make([]slot, max(conns, 1))}
	c.Dial = func() (net.Conn, error) { return net.DialTimeout("tcp", server, dialTimeout) }
	c.OpenUDP = func() (Datagrams, error) { return c.open(mux.KindDatagram, nil) }
	return c
}

// open opens a stream on the next session of the pool. Open never waits for
// the server, so on a live session this costs no round trip.
func (c *Client) open(kind byte, a []byte) (*mux.Stream, error) {
	sl := &c.slots[c.next.Add(1)%uint32(len(c.slots))]
	sess, err := c.session(sl)
	if err != nil {
		return nil, err
	}
	st, err := sess.Open(kind, a)
	if err != nil { // the session died since: redial once
		if sess, err = c.session(sl); err == nil {
			st, err = sess.Open(kind, a)
		}
	}
	return st, err
}

func (c *Client) session(sl *slot) (*mux.Session, error) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if sl.sess != nil {
		select {
		case <-sl.sess.Done():
		default:
			return sl.sess, nil
		}
	}
	conn, err := c.Dial()
	if err != nil {
		return nil, err
	}
	sc, err := c.hs.Handshake(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	sl.sess = mux.Client(sc)
	return sl.sess, nil
}

// Serve accepts proxy requests on ln until ln fails.
func (c *Client) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go c.serveConn(conn)
	}
}

func (c *Client) serveConn(conn net.Conn) {
	conn.SetDeadline(time.Now().Add(negotiateTimeout))
	r := bufio.NewReader(conn)
	b, err := r.Peek(1)
	var st *mux.Stream
	if err == nil {
		if b[0] == 5 {
			st, err = c.socks(conn, r)
		} else {
			st, err = c.http(conn, r)
		}
	}
	if err != nil || st == nil {
		conn.Close()
		return
	}
	conn.SetDeadline(time.Time{})
	if n := r.Buffered(); n > 0 { // read along with the request
		b, _ := r.Peek(n)
		if _, err := st.Write(b); err != nil {
			st.Close()
			conn.Close()
			return
		}
	}
	relay(conn, st)
}

var errCommand = errors.New("proxy: unsupported command")

// socks negotiates SOCKS5 without authentication. CONNECT returns the
// stream; UDP ASSOCIATE runs the association and returns no stream.
func (c *Client) socks(conn net.Conn, r *bufio.Reader) (*mux.Stream, error) {
	h, err := r.Peek(2) // version, method count, methods
	if err != nil {
		return nil, err
	}
	if _, err := r.Discard(2 + int(h[1])); err != nil {
		return nil, err
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return nil, err
	}
	h, err = r.Peek(5) // version, command, reserved, address
	if err != nil {
		return nil, err
	}
	n := addrSize(h[3:])
	if h[0] != 5 || n == 0 {
		return nil, errAddr
	}
	req := make([]byte, 3+n)
	if _, err := io.ReadFull(r, req); err != nil {
		return nil, err
	}
	a := req[3:]
	if _, _, err := parseAddr(a); err != nil {
		return nil, err
	}
	switch req[1] {
	case 1: // CONNECT
		st, err := c.open(mux.KindStream, a)
		if err != nil {
			socksReply(conn, 1, netip.AddrPort{})
			return nil, err
		}
		// Reply at once rather than after the server dials: the first
		// request bytes then travel with the open frame.
		return st, socksReply(conn, 0, netip.AddrPort{})
	case 3: // UDP ASSOCIATE
		return nil, c.associate(conn, r)
	}
	socksReply(conn, 7, netip.AddrPort{})
	return nil, errCommand
}

func socksReply(conn net.Conn, code byte, bound netip.AddrPort) error {
	ip := bound.Addr().Unmap()
	if !ip.IsValid() {
		ip = netip.IPv4Unspecified()
	}
	_, err := conn.Write(appendAddr([]byte{5, code, 0}, addr{ip: ip, port: bound.Port()}))
	return err
}

// associate relays UDP between the application and the server for as long
// as the SOCKS connection stays open.
func (c *Client) associate(conn net.Conn, r io.Reader) error {
	local := conn.LocalAddr().(*net.TCPAddr)
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: local.IP, Zone: local.Zone})
	if err != nil {
		socksReply(conn, 1, netip.AddrPort{})
		return err
	}
	defer pc.Close()
	d, err := c.OpenUDP()
	if err != nil {
		socksReply(conn, 1, netip.AddrPort{})
		return err
	}
	defer d.Close()
	if err := socksReply(conn, 0, pc.LocalAddr().(*net.UDPAddr).AddrPort()); err != nil {
		return err
	}
	conn.SetDeadline(time.Time{})

	peer := conn.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	var app atomic.Pointer[netip.AddrPort] // where replies go
	go func() {
		defer d.Close()
		var buf [3 + mux.MaxDatagram]byte
		for {
			n, from, err := pc.ReadFromUDPAddrPort(buf[:])
			if err != nil {
				return
			}
			// Only the SOCKS client may use the association; fragments
			// are not supported.
			if from.Addr().Unmap() != peer || n < 3 || buf[2] != 0 {
				continue
			}
			if p := app.Load(); p == nil || *p != from {
				f := from
				app.Store(&f)
			}
			d.WriteDatagram(buf[3:n])
		}
	}()
	go func() {
		defer pc.Close()
		var buf [3 + mux.MaxDatagram]byte
		for {
			p, err := d.ReadDatagram()
			if err != nil {
				return
			}
			if to := app.Load(); to != nil {
				n := copy(buf[3:], p)
				pc.WriteToUDPAddrPort(buf[:3+n], *to)
			}
		}
	}()
	io.Copy(io.Discard, r)
	return nil
}

// http serves HTTP CONNECT and plain proxy requests.
func (c *Client) http(conn net.Conn, r *bufio.Reader) (*mux.Stream, error) {
	req, err := http.ReadRequest(r)
	if err != nil {
		return nil, err
	}
	host := req.Host
	if _, _, err := net.SplitHostPort(host); err != nil && req.Method != http.MethodConnect {
		host = net.JoinHostPort(req.URL.Hostname(), "80")
	}
	a, err := parseHostPort(host)
	if err != nil {
		io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\n\r\n")
		return nil, err
	}
	st, err := c.open(mux.KindStream, appendAddr(nil, a))
	if err != nil {
		io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return nil, err
	}
	if req.Method == http.MethodConnect {
		_, err = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	} else {
		// Pass the request on in origin form and close after it, so the
		// next request, maybe for another host, comes on a new connection.
		req.Header.Del("Proxy-Connection")
		req.Header.Del("Proxy-Authorization")
		req.Close = true
		err = req.Write(st)
	}
	if err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}
