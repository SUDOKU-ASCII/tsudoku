package proxy

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/mux"
	"github.com/SUDOKU-ASCII/tsudoku/session"
)

const dialTimeout = 10 * time.Second

// Server accepts sessions and connects their streams to the targets.
type Server struct {
	hs       *session.Server
	dialer   net.Dialer
	fallback *Fallback
	web      conns // HTTP connections, when served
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
	sc, _, err := s.hs.Handshake(p)
	if err != nil {
		if s.web != nil && isHTTP(p.sent) {
			c.SetReadDeadline(time.Time{})
			s.web <- &replayed{c, io.MultiReader(bytes.NewReader(p.sent), c)}
			return
		}
		s.fallback.serve(c, p.sent, &s.dialer)
		return
	}
	p.pass()
	sess := mux.Server(sc)
	for {
		st, err := sess.Accept()
		if err != nil {
			return
		}
		go s.serveStream(st)
	}
}

func (s *Server) serveStream(st *mux.Stream) {
	switch st.Kind() {
	case mux.KindDatagram:
		ServeDatagrams(st)
		return
	case mux.KindStream:
	default: // a kind from a later version
		st.Close()
		return
	}
	a, rest, err := parseAddr(st.Addr())
	if err != nil || len(rest) > 0 {
		st.Close()
		return
	}
	c, err := s.dialer.Dial("tcp", a.String())
	if err != nil {
		st.Close()
		return
	}
	relay(st, c)
}

// Datagrams is one UDP association, carried by a mux datagram stream or a
// native UDP session. Each datagram is an address followed by the payload.
type Datagrams interface {
	ReadDatagram() ([]byte, error)
	WriteDatagram([]byte) error
	Close() error
}

// ServeDatagrams relays an association through one unconnected UDP socket,
// so any host may answer (full cone). Replies carry their source address.
func ServeDatagrams(d Datagrams) {
	defer d.Close()
	pc, err := net.ListenUDP("udp", nil)
	if err != nil {
		return
	}
	defer pc.Close()
	go func() {
		defer d.Close()
		// A read that fills the buffer may be truncated, but it also makes
		// the datagram too large for WriteDatagram, which drops it.
		var buf [maxAddr + mux.MaxDatagram]byte
		for {
			n, from, err := pc.ReadFromUDPAddrPort(buf[maxAddr:])
			if err != nil {
				return
			}
			h := appendAddr(buf[:0], addr{ip: from.Addr().Unmap(), port: from.Port()})
			msg := buf[maxAddr-len(h) : maxAddr+n]
			copy(msg, h)
			d.WriteDatagram(msg)
		}
	}()
	names := make(map[string]netip.Addr) // resolved once per association
	for {
		p, err := d.ReadDatagram()
		if err != nil {
			return
		}
		a, data, err := parseAddr(p)
		if err != nil {
			continue
		}
		ip, ok := a.ip, a.ip.IsValid()
		if !ok {
			if ip, ok = names[a.host]; !ok {
				if ip, err = resolve(a.host); err != nil {
					continue
				}
				names[a.host] = ip
			}
		}
		pc.WriteToUDPAddrPort(data, netip.AddrPortFrom(ip, a.port))
	}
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
