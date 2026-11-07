package proxy

import (
	"bufio"
	"bytes"
	"math/rand/v2"
	"net"
	"net/http"
	"time"
)

// SplitHTTP returns a listener of the connections from ln that do not open
// with an HTTP request; those that do are served by web, as by a web server
// on the same port. This is how httpht requests arrive.
func SplitHTTP(ln net.Listener, web http.Handler) net.Listener {
	l := &split{Listener: ln, conns: make(chan net.Conn), errc: make(chan error, 1)}
	hl := &split{Listener: ln, conns: make(chan net.Conn), errc: make(chan error, 1)}
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true) // CDNs may speak h2c to the origin
	go (&http.Server{Handler: web, Protocols: p, ReadHeaderTimeout: probeMax}).Serve(hl)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				l.errc <- err
				hl.errc <- err
				return
			}
			go func() {
				// A tsudoku hello is ASCII too, but opens with an HTTP
				// method only with negligible probability.
				c.SetReadDeadline(time.Now().Add(probeMin + rand.N(probeMax-probeMin)))
				r := bufio.NewReaderSize(c, 16)
				b, _ := r.Peek(8)
				c = peeked{c, r}
				if !isHTTP(b) {
					l.conns <- c
					return
				}
				c.SetReadDeadline(time.Time{})
				hl.conns <- c
			}()
		}
	}()
	return l
}

var methods = [][]byte{[]byte("GET "), []byte("POST "), []byte("HEAD "), []byte("PUT "),
	[]byte("DELETE "), []byte("OPTIONS "), []byte("PATCH "), []byte("PRI ")}

func isHTTP(b []byte) bool {
	for _, m := range methods {
		if bytes.HasPrefix(b, m) {
			return true
		}
	}
	return false
}

// split is one share of a listener's connections.
type split struct {
	net.Listener
	conns chan net.Conn
	errc  chan error
}

func (l *split) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case err := <-l.errc:
		l.errc <- err
		return nil, err
	}
}

// peeked is a connection whose first bytes were read ahead into r.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p peeked) Read(b []byte) (int, error) { return p.r.Read(b) }
