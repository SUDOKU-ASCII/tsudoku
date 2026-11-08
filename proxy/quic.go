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

// Over native UDP, as in juicity, each UDP association is a QUIC stream on
// the one QUIC connection of a client, so a lost datagram is resent within
// a round trip rather than when the application times out. A stream
// carries messages uint16be(len) | message, each a proxy datagram.
const (
	quicIdle   = 30 * time.Second // silence that ends a QUIC connection
	quicPacket = 1452             // the most quic-go sends: two datagrams either way
	peerIdle   = 2 * quicIdle     // after which a server forgets an address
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
				logs.Debug.Printf("%s · udp", who)
				d := newStreamDatagrams(st, nil)
				d.user = p.user
				go ServeDatagrams(d)
			}
		}()
	}
}

// quicConn is the client's QUIC connection and how many associations it
// carries.
type quicConn struct {
	*quic.Conn
	open atomic.Int32
}

// DialUDP opens a UDP association over native UDP, on the QUIC connection
// it dials when there is none (live).
func (c *Client) DialUDP() (Datagrams, error) {
	qc, err := c.quicConn()
	if err != nil {
		return nil, err
	}
	st, err := qc.OpenStream()
	if err != nil {
		return nil, err
	}
	qc.open.Add(1)
	return newStreamDatagrams(st, func() { qc.open.Add(-1) }), nil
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
// carries associations, at random intervals, and closes the link when the
// connection ends. Without associations, the connection idles out.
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
	out    []byte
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

// WriteDatagram sends msg, or drops it, as UDP would, if it is larger than
// mux.MaxDatagram. It blocks while the peer is not reading.
func (d *streamDatagrams) WriteDatagram(msg []byte) error {
	if len(msg) > mux.MaxDatagram {
		return nil
	}
	d.user.Down(len(msg))
	d.wmu.Lock()
	defer d.wmu.Unlock()
	d.out = append(binary.BigEndian.AppendUint16(d.out[:0], uint16(len(msg))), msg...)
	_, err := d.st.Write(d.out)
	return err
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
