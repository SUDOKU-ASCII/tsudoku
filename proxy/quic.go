package proxy

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	bbr "github.com/sagernet/sing-quic/congestion_meta2"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/mux"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

// Over native UDP, as in juicity, each UDP association, and each TCP
// connection of DialTCP, is a QUIC stream on the one QUIC connection of a
// client, so a lost datagram is resent within a round trip rather than when
// the application times out. A stream starts with its kind, as a mux open
// does: mux.KindStream and the target address, then the TCP bytes; or
// mux.KindDatagram, then messages uint16be(len) | message, each a proxy
// datagram.
const (
	quicIdle   = 30 * time.Second // silence that ends a QUIC connection
	quicPacket = 1452             // the most quic-go sends: two datagrams either way
	peerIdle   = 2 * quicIdle     // after which a server forgets an address
	dgramQueue = 64 << 10         // queued bytes beyond which an association drops
	keepMin    = 10 * time.Second // keepalives fall at random in [min, 2*min)
	alpn       = "tsudoku"
)

var quicConfig = &quic.Config{
	MaxIdleTimeout:          quicIdle,
	InitialPacketSize:       quicPacket,
	DisablePathMTUDiscovery: true, // a larger packet only takes more datagrams
	MaxIncomingStreams:      1 << 10,
	MaxIncomingUniStreams:   -1,
	EnableDatagrams:         true, // for keepalives
}

// useBBR replaces quic-go's Reno with BBR on qc: on a long path with
// random loss, Reno keeps a small fraction of the bandwidth.
func useBBR(qc *quic.Conn) {
	qc.SetCongestionControl(bbr.NewBbrSenderWithProfile(qc.InitialPacketSize(), bbr.ProfileStandard))
}

var (
	errCert    = errors.New("proxy: QUIC certificate does not match the session")
	errMessage = errors.New("proxy: datagram message too long")
)

// The QUIC server of a session presents a self-signed certificate for the
// Ed25519 key seeded by the session secret, which the client checks. So
// TLS authenticates the same ends as the session, with no CA or names.
func certificate(secret []byte) (*tls.Certificate, error) {
	k := ed25519.NewKeyFromSeed(secret)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1)},
		&x509.Certificate{SerialNumber: big.NewInt(1)}, k.Public(), k)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, nil
}

// TLS uses X25519 alone, without the post-quantum share that would spread
// the client's first flight over two packets: the session's own handshake
// is classical anyway.
var curves = []tls.CurveID{tls.X25519}

func (s *udpServer) tlsConfig() *tls.Config {
	return &tls.Config{
		NextProtos:             []string{alpn},
		CurvePreferences:       curves,
		SessionTicketsDisabled: true,
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			u := s.peer(h.Conn.RemoteAddr())
			if u == nil {
				return nil, errCert
			}
			return certificate(u.p.Secret())
		},
	}
}

func (l *udpLink) tlsConfig() *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // verified against the session instead
		NextProtos:         []string{alpn},
		CurvePreferences:   curves,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) != 1 {
				return errCert
			}
			c, err := x509.ParseCertificate(raw[0])
			if err != nil || !ed25519.NewKeyFromSeed(l.p.Secret()).Public().(ed25519.PublicKey).Equal(c.PublicKey) {
				return errCert
			}
			return nil
		},
	}
}

// ServeUDP serves native UDP on pc until pc fails. Datagrams that are
// neither from a known address nor a valid hello get no reply.
func (s *Server) ServeUDP(pc *net.UDPConn) error {
	u := newUDPServer(pc, s.hs, s.Users)
	ln, err := (&quic.Transport{Conn: u}).Listen(u.tlsConfig(), quicConfig)
	if err != nil {
		return err
	}
	for {
		qc, err := ln.Accept(context.Background())
		if err != nil {
			return err
		}
		p := u.peer(qc.RemoteAddr())
		if p == nil {
			qc.CloseWithError(0, "")
			continue
		}
		useBBR(qc)
		go func() {
			defer p.user.Session()()
			var who string // for the log; "" costs nothing to log
			if logs.Debug.On() {
				who = p.user.String() + " › " + qc.RemoteAddr().String()
				logs.Debug.Printf("%s · session over udp", who)
			}
			for {
				st, err := qc.AcceptStream(context.Background())
				if err != nil {
					logs.Debug.Printf("%s · session ends: %v", who, err)
					return
				}
				go s.serveQUIC(qc, st, p.user, who)
			}
		}()
	}
}

// serveQUIC serves a stream of a native UDP session as serveStream does a
// mux stream; u is the user, whose bandwidth it counts against.
func (s *Server) serveQUIC(qc *quic.Conn, st *quic.Stream, u *users.User, who string) {
	var h [2 + 255 + 2]byte // kind, then the longest address after it
	if _, err := io.ReadFull(st, h[:1]); err != nil {
		abort(st)
		return
	}
	switch h[0] {
	case mux.KindStream:
		a, err := readAddr(st, h[:])
		if err != nil {
			abort(st)
			return
		}
		s.connect(&streamConn{Stream: st, conn: qc, user: u}, a, who)
	case mux.KindDatagram:
		logs.Debug.Printf("%s · udp", who)
		d := newStreamDatagrams(st, nil)
		d.user = u
		ServeDatagrams(d)
	default: // a kind from a later version
		abort(st)
	}
}

// readAddr reads an encoded address from r into b, which it must fit.
func readAddr(r io.Reader, b []byte) ([]byte, error) {
	if _, err := io.ReadFull(r, b[:2]); err != nil {
		return nil, err
	}
	n := addrSize(b)
	if n == 0 {
		return nil, errAddr
	}
	_, err := io.ReadFull(r, b[2:n])
	return b[:n], err
}

func abort(st *quic.Stream) {
	st.CancelRead(0)
	st.CancelWrite(0)
}

// quicConn is the client's QUIC connection and how many streams it
// carries.
type quicConn struct {
	*quic.Conn
	open atomic.Int32
}

// DialUDP opens a UDP association over native UDP.
func (c *Client) DialUDP() (Datagrams, error) {
	st, qc, err := c.openQUIC([]byte{mux.KindDatagram})
	if err != nil {
		return nil, err
	}
	return newStreamDatagrams(st, func() { qc.open.Add(-1) }), nil
}

// DialTCP connects to address through the server over native UDP (TCP over
// UDP).
func (c *Client) DialTCP(address string) (net.Conn, error) {
	a, err := parseHostPort(address)
	if err != nil {
		return nil, err
	}
	st, qc, err := c.openQUIC(appendAddr([]byte{mux.KindStream}, a))
	if err != nil {
		return nil, err
	}
	return &streamConn{Stream: st, conn: qc.Conn, closed: func() { qc.open.Add(-1) }}, nil
}

// openQUIC opens a stream that starts with h, on the QUIC connection it
// dials when there is none (live). Like a mux open, it does not wait for
// the server. It waits for the server to allow another stream, though.
func (c *Client) openQUIC(h []byte) (*quic.Stream, *quicConn, error) {
	qc, err := c.quicConn()
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	st, err := qc.OpenStreamSync(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := st.Write(h); err != nil {
		abort(st)
		return nil, nil, err
	}
	qc.open.Add(1)
	return st, qc, nil
}

func (c *Client) quicConn() (*quicConn, error) {
	c.quicMu.Lock()
	defer c.quicMu.Unlock()
	if qc := c.quic; qc != nil && qc.Context().Err() == nil {
		return qc, nil
	}
	qc, err := c.dialQUIC()
	c.reached(wayUDP, err)
	if err == nil {
		c.quic = qc
		logs.Debug.Printf("server %s › native UDP session", c.server)
	}
	return qc, err
}

func (c *Client) dialQUIC() (*quicConn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	a, err := parseHostPort(c.server)
	if err != nil {
		return nil, err
	}
	if !a.ip.IsValid() {
		ips, err := c.DNS.Lookup(ctx, a.host)
		if err != nil {
			return nil, err
		}
		a.ip = ips[0]
	}
	l, err := dialLink(c.hs, netip.AddrPortFrom(a.ip, a.port))
	if err != nil {
		return nil, err
	}
	tr := &quic.Transport{Conn: l}
	conn, err := tr.Dial(ctx, l.server, l.tlsConfig(), quicConfig)
	if err != nil {
		tr.Close()
		l.Close()
		return nil, err
	}
	useBBR(conn)
	qc := &quicConn{Conn: conn}
	go qc.keepalive(tr, l)
	return qc, nil
}

// keepalive keeps the connection and the NATs on its path alive while it
// carries streams, at random intervals, and closes the link when the
// connection ends. Without streams, the connection idles out.
func (qc *quicConn) keepalive(tr *quic.Transport, l *udpLink) {
	defer l.Close()
	defer tr.Close()
	for {
		select {
		case <-time.After(keepMin + mrand.N(keepMin)):
		case <-qc.Context().Done():
			return
		}
		if qc.open.Load() > 0 {
			qc.SendDatagram(nil)
		}
	}
}

// streamDatagrams is an association on a QUIC stream.
type streamDatagrams struct {
	st     *quic.Stream
	r      *bufio.Reader
	buf    []byte // the message last read
	wmu    sync.Mutex
	queue  []byte // messages awaiting the writer
	out    []byte // the writer's, swapped with queue
	write  bool   // the writer is running
	werr   error
	user   *users.User // whose bandwidth the payload counts against, on the server
	closed func()
	once   sync.Once
}

func newStreamDatagrams(st *quic.Stream, closed func()) *streamDatagrams {
	return &streamDatagrams{st: st, r: bufio.NewReaderSize(st, 4<<10), closed: closed}
}

// ReadDatagram returns the next message; it is valid until the next call.
func (d *streamDatagrams) ReadDatagram() ([]byte, error) {
	h, err := d.r.Peek(2)
	if err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(h))
	d.r.Discard(2)
	if n > mux.MaxDatagram {
		return nil, errMessage
	}
	if cap(d.buf) < n {
		d.buf = make([]byte, n)
	}
	_, err = io.ReadFull(d.r, d.buf[:n])
	d.user.Up(n)
	return d.buf[:n], err
}

// WriteDatagram queues msg for the stream, or drops it, as UDP would, if
// it is larger than mux.MaxDatagram or the stream is congested. A writer
// goroutine sends what has queued in one stream write: quic-go buffers
// little more than a packet per stream, so writing message by message
// would wait on its send loop for each.
func (d *streamDatagrams) WriteDatagram(msg []byte) error {
	if len(msg) > mux.MaxDatagram {
		return nil
	}
	d.user.Down(len(msg))
	d.wmu.Lock()
	defer d.wmu.Unlock()
	if d.werr != nil {
		return d.werr
	}
	if len(d.queue) < dgramQueue {
		d.queue = append(binary.BigEndian.AppendUint16(d.queue, uint16(len(msg))), msg...)
	}
	if !d.write {
		d.write = true
		go d.writer()
	}
	return nil
}

func (d *streamDatagrams) writer() {
	d.wmu.Lock()
	defer d.wmu.Unlock()
	for len(d.queue) > 0 && d.werr == nil {
		d.out, d.queue = d.queue, d.out[:0]
		d.wmu.Unlock()
		_, err := d.st.Write(d.out)
		d.wmu.Lock()
		d.werr = err
	}
	d.write = false
}

// Close aborts both directions: a UDP association owes its peer nothing.
func (d *streamDatagrams) Close() error {
	d.once.Do(func() {
		d.st.CancelRead(0)
		d.st.CancelWrite(0)
		if d.closed != nil {
			d.closed()
		}
	})
	return nil
}

// streamConn is a TCP connection on a QUIC stream.
type streamConn struct {
	*quic.Stream
	conn   *quic.Conn
	user   *users.User // whose bandwidth the payload counts against, on the server
	closed func()
	fin    atomic.Bool
	once   sync.Once
}

func (c *streamConn) Read(b []byte) (int, error) {
	n, err := c.Stream.Read(b)
	c.user.Up(n)
	return n, err
}

func (c *streamConn) Write(b []byte) (int, error) {
	c.user.Down(len(b))
	return c.Stream.Write(b)
}

// CloseWrite sends end-of-stream; the stream stays readable.
func (c *streamConn) CloseWrite() error {
	c.fin.Store(true)
	return c.Stream.Close()
}

// Close stops reading, and unless CloseWrite came first, resets the stream.
// After end-of-stream, it must not: data not yet acknowledged would be lost.
func (c *streamConn) Close() error {
	c.once.Do(func() {
		c.CancelRead(0) // nothing to do after end-of-stream was read
		if !c.fin.Load() {
			c.CancelWrite(0)
		}
		if c.closed != nil {
			c.closed()
		}
	})
	return nil
}

func (c *streamConn) LocalAddr() net.Addr  { return c.conn.LocalAddr() }
func (c *streamConn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }
