package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/doh"
	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/mux"
	"github.com/SUDOKU-ASCII/tsudoku/route"
	"github.com/SUDOKU-ASCII/tsudoku/session"
)

const negotiateTimeout = 30 * time.Second

// Client serves SOCKS5 and HTTP proxy requests on one listener and carries
// them to the server over a small pool of sessions, or as routed, directly.
type Client struct {
	server string
	hs     *session.Client
	slots  []slot
	next   atomic.Uint32
	quicMu sync.Mutex
	quic   *quicConn      // native UDP
	down   [3]atomic.Bool // the last session, native UDP, or exposes failed to start

	// Router routes targets; nil sends all through the server.
	Router *route.Router
	// DNS resolves the server and the targets routed direct; nil leaves
	// them to the system. Targets sent through the server go by name, for
	// the server to resolve.
	DNS *doh.Resolver
	// Dial connects to the server for a new session; by default over TCP.
	Dial func() (net.Conn, error)
	// OpenTCP connects to address, host:port, through the server. By
	// default it is a stream on a session (TCP over TCP).
	OpenTCP func(address string) (net.Conn, error)
	// OpenUDP opens a UDP association through the server. By default it is
	// a datagram stream on a session (UDP over TCP).
	OpenUDP func() (Datagrams, error)
	// Track keeps the connections, for the API; nil keeps none.
	Track *Tracker
}

type slot struct {
	mu   sync.Mutex
	sess *mux.Session
}

// NewClient returns a client of the server at address server that spreads
// streams over up to conns sessions, each dialed when first needed.
func NewClient(server string, hs *session.Client, conns int) *Client {
	c := &Client{server: server, hs: hs, slots: make([]slot, max(conns, 1))}
	c.Dial = func() (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
		defer cancel()
		return c.DNS.Dial(ctx, "tcp", server)
	}
	c.OpenTCP = func(address string) (net.Conn, error) {
		a, err := parseHostPort(address)
		if err != nil {
			return nil, err
		}
		return c.open(mux.KindStream, appendAddr(nil, a))
	}
	c.OpenUDP = func() (Datagrams, error) { return c.open(mux.KindDatagram, nil) }
	return c
}

// open opens a stream on the next session of the pool. Open never waits for
// the server, so on a live session this costs no round trip.
func (c *Client) open(kind byte, a []byte) (*mux.Stream, error) {
	sl := &c.slots[c.next.Add(1)%uint32(len(c.slots))]
	sess, err := c.session(sl, nil)
	if err != nil {
		return nil, err
	}
	st, err := sess.Open(kind, a)
	if err != nil { // the session ended, or retired, since: replace it once
		if sess, err = c.session(sl, sess); err == nil {
			st, err = sess.Open(kind, a)
		}
	}
	return st, err
}

// session returns the slot's session, first dialing a new one if there is
// none, or it has ended, or it is old: a session Open failed on.
func (c *Client) session(sl *slot, old *mux.Session) (*mux.Session, error) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if sl.sess != nil && sl.sess != old {
		select {
		case <-sl.sess.Done():
		default:
			return sl.sess, nil
		}
	}
	sc, err := c.dial()
	if err != nil {
		c.reached(waySession, err)
		return nil, err
	}
	sc.OnHello = func(err error) {
		if err != nil {
			err = fmt.Errorf("no server hello: %w; are the keys right, and the user neither blocked nor out of data?", err)
		}
		c.reached(waySession, err)
	}
	sess := mux.Client(sc)
	if logs.Debug.On() {
		logs.Debug.Printf("server %s › session", c.server)
		go func() {
			<-sess.Done()
			logs.Debug.Printf("server %s › session ends: %v", c.server, sess.Err())
		}()
	}
	sl.sess = sess
	return sess, nil
}

func (c *Client) dial() (*session.Conn, error) {
	conn, err := c.Dial()
	if err != nil {
		return nil, err
	}
	sc, err := c.hs.Handshake(conn)
	if err != nil {
		conn.Close()
	}
	return sc, err
}

// Ways to the server, whose failures are logged apart.
const (
	waySession = iota
	wayUDP
	wayExpose
)

// reached logs when a way to the server starts to fail, and when it works
// again, rather than every attempt. A session works once the server hello
// verifies: a server that does not take the client's hello passes it to
// its fallback, whose answer fails to verify.
func (c *Client) reached(way int, err error) {
	name := [...]string{"session", "native UDP", "exposes"}[way]
	if err != nil {
		if !c.down[way].Swap(true) {
			logs.Warn.Printf("server %s › %s: %v", c.server, name, err)
		}
	} else if c.down[way].Load() && c.down[way].Swap(false) {
		logs.Info.Printf("server %s › %s up again", c.server, name)
	}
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
	var up net.Conn
	if err == nil {
		if b[0] == 5 {
			up, err = c.socks(conn, r)
		} else {
			up, err = c.http(conn, r)
		}
	}
	if err != nil || up == nil {
		conn.Close()
		return
	}
	conn.SetDeadline(time.Time{})
	if n := r.Buffered(); n > 0 { // read along with the request
		b, _ := r.Peek(n)
		if _, err := up.Write(b); err != nil {
			up.Close()
			conn.Close()
			return
		}
	}
	relay(conn, up)
}

var (
	errCommand = errors.New("proxy: unsupported command")
	errReject  = errors.New("proxy: rejected by rule")
)

// connect reaches a, for the application on app, which asked by proxy
// type typ, as routed: on a stream through the server, directly, or not at
// all.
func (c *Client) connect(app net.Conn, typ string, a addr) (conn net.Conn, err error) {
	act, rule := c.Router.Route(a.host, a.ip)
	switch act {
	case route.Reject:
		err = errReject
	case route.Direct:
		ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
		conn, err = c.DNS.Dial(ctx, "tcp", a.String())
		cancel()
	default:
		conn, err = c.OpenTCP(a.String())
	}
	if logs.Debug.On() {
		logs.Debug.Printf("%v › tcp %v → %v%s", app.RemoteAddr(), a, act, failure(err))
	}
	if err != nil {
		return nil, err
	}
	return c.Track.conn(conn, c.tracked("tcp", typ, app, a, act, rule)), nil
}

// tracked describes a connection for the tracker.
func (c *Client) tracked(network, typ string, app net.Conn, a addr, act route.Action, rule string) *Tracked {
	if c.Track == nil {
		return nil
	}
	return &Tracked{Network: network, Type: typ, Source: addrPort(app.RemoteAddr()), Inbound: addrPort(app.LocalAddr()),
		Host: a.host, IP: a.ip, Port: a.port, Action: act, Rule: rule}
}

func addrPort(a net.Addr) netip.AddrPort {
	if t, ok := a.(*net.TCPAddr); ok {
		ap := t.AddrPort()
		return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	return netip.AddrPort{}
}

// DialProxy connects to address through the server, as an http.Transport
// dials.
func (c *Client) DialProxy(_ context.Context, _, address string) (net.Conn, error) {
	return c.OpenTCP(address)
}

// socks negotiates SOCKS5 without authentication. CONNECT returns the
// connection upstream; UDP ASSOCIATE runs the association and returns none.
func (c *Client) socks(conn net.Conn, r *bufio.Reader) (net.Conn, error) {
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
	a, _, err := parseAddr(req[3:])
	if err != nil {
		return nil, err
	}
	switch req[1] {
	case 1: // CONNECT
		up, err := c.connect(conn, "Socks5", a)
		if err != nil {
			code := byte(1)
			if err == errReject {
				code = 2 // not allowed by ruleset
			}
			socksReply(conn, code, netip.AddrPort{})
			return nil, err
		}
		// Through the server, reply at once rather than after it dials:
		// the first request bytes then travel with the open frame.
		return up, socksReply(conn, 0, netip.AddrPort{})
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

// associate relays UDP between the application and, as each datagram is
// routed, the server or the targets, for as long as the SOCKS connection
// stays open. Either way is opened when first needed.
func (c *Client) associate(conn net.Conn, r io.Reader) error {
	local := conn.LocalAddr().(*net.TCPAddr)
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: local.IP, Zone: local.Zone})
	if err != nil {
		socksReply(conn, 1, netip.AddrPort{})
		return err
	}
	defer pc.Close()
	if err := socksReply(conn, 0, pc.LocalAddr().(*net.UDPAddr).AddrPort()); err != nil {
		return err
	}
	conn.SetDeadline(time.Time{})

	peer := conn.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	var app atomic.Pointer[netip.AddrPort] // where replies go
	back := func(d Datagrams) {
		defer conn.Close() // the way failed: so did the association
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
	}
	go func() {
		var ways [route.Direct + 1]Datagrams
		defer func() {
			for _, d := range ways {
				if d != nil {
					d.Close()
				}
			}
		}()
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
			a, _, err := parseAddr(buf[3:n])
			if err != nil {
				continue
			}
			if p := app.Load(); p == nil || *p != from {
				f := from
				app.Store(&f)
			}
			act, rule := c.Router.Route(a.host, a.ip)
			if act == route.Reject {
				continue
			}
			if ways[act] == nil {
				var d Datagrams
				if act == route.Direct {
					d, err = c.direct()
				} else {
					d, err = c.OpenUDP()
				}
				if logs.Debug.On() {
					logs.Debug.Printf("%v › udp %v → %v%s", from, a, act, failure(err))
				}
				if err != nil {
					continue
				}
				// Tracked as the target of its first datagram.
				ways[act] = c.Track.datagrams(d, c.tracked("udp", "Socks5", conn, a, act, rule))
				go back(ways[act])
			}
			ways[act].WriteDatagram(buf[3:n])
		}
	}()
	io.Copy(io.Discard, r)
	return nil
}

// direct opens an association of the client's own, resolving with DNS.
func (c *Client) direct() (Datagrams, error) {
	return listenDatagrams(func(host string) (netip.Addr, error) {
		ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
		defer cancel()
		ips, err := c.DNS.Lookup(ctx, host)
		if err != nil {
			return netip.Addr{}, err
		}
		return ips[0], nil
	})
}

// http serves HTTP CONNECT and plain proxy requests.
func (c *Client) http(conn net.Conn, r *bufio.Reader) (net.Conn, error) {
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
	typ := "HTTP"
	if req.Method == http.MethodConnect {
		typ = "HTTPS"
	}
	up, err := c.connect(conn, typ, a)
	if err == errReject {
		io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\n\r\n")
		return nil, err
	}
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
		err = req.Write(up)
	}
	if err != nil {
		up.Close()
		return nil, err
	}
	return up, nil
}
