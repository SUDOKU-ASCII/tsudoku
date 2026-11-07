package proxy

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// A connection that fails the handshake is handed to the fallback with
// every byte it sent, so that a probe only ever talks to the fallback. The
// handshake fails at the first byte outside the ASCII alphabet, which
// takes TLS at its first byte and HTTP at the end of its request line;
// otherwise once the hello fails to verify, the sender pauses for
// probeIdle, probeMax passes or maxProbe bytes arrive.
const (
	probeIdle = 3 * time.Second
	probeMax  = 30 * time.Second
	maxProbe  = 16 << 10
)

var errProbe = errors.New("proxy: handshake too long")

// Fallback is a TCP address, relayed raw, or an http:// or https:// URL.
type Fallback struct {
	addr string      // host:port to dial
	tls  *tls.Config // https: wraps probes that do not speak TLS
	url  *url.URL    // target of HTTP requests that arrive as httpht's
}

// ParseFallback parses a fallback; the empty string means none: failed
// connections are closed.
func ParseFallback(s string) (*Fallback, error) {
	if s == "" {
		return nil, nil
	}
	if !strings.Contains(s, "://") {
		if _, _, err := net.SplitHostPort(s); err != nil {
			return nil, err
		}
		return &Fallback{addr: s, url: &url.URL{Scheme: "http", Host: s}}, nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	f := &Fallback{addr: u.Host, url: u}
	switch u.Scheme {
	case "http":
		if u.Port() == "" {
			f.addr = net.JoinHostPort(u.Hostname(), "80")
		}
	case "https":
		if u.Port() == "" {
			f.addr = net.JoinHostPort(u.Hostname(), "443")
		}
		f.tls = &tls.Config{ServerName: u.Hostname(), NextProtos: []string{"http/1.1"}}
	default:
		return nil, errors.New("proxy: fallback must be host:port or an http(s) URL")
	}
	return f, nil
}

// Handler returns a reverse proxy to the fallback, for HTTP requests that
// are not httpht's; nil if f is.
func (f *Fallback) Handler() http.Handler {
	if f == nil {
		return nil
	}
	return &httputil.ReverseProxy{
		Rewrite:  func(r *httputil.ProxyRequest) { r.SetURL(f.url) },
		ErrorLog: quiet,
	}
}

// serve replays what c sent to the fallback and relays the rest.
func (f *Fallback) serve(c net.Conn, sent []byte, d *net.Dialer) {
	if f == nil {
		c.Close()
		return
	}
	t, err := d.Dial("tcp", f.addr)
	if err != nil {
		c.Close()
		return
	}
	if f.tls != nil && len(sent) > 0 && sent[0] != 0x16 { // not a TLS record
		t = tls.Client(t, f.tls)
	}
	c.SetReadDeadline(time.Time{})
	if _, err := t.Write(sent); err != nil {
		c.Close()
		t.Close()
		return
	}
	relay(c, t)
}

var quiet = log.New(io.Discard, "", 0)

// probe records what a connection sends until the handshake is decided.
type probe struct {
	net.Conn
	sent    []byte
	start   time.Time
	decided bool
}

func (p *probe) Read(b []byte) (int, error) {
	if p.decided {
		return p.Conn.Read(b)
	}
	if len(p.sent) >= maxProbe {
		return 0, errProbe
	}
	t := time.Now().Add(probeIdle)
	if end := p.start.Add(probeMax); end.Before(t) {
		t = end
	}
	p.SetReadDeadline(t)
	n, err := p.Conn.Read(b[:min(len(b), maxProbe-len(p.sent))])
	p.sent = append(p.sent, b[:n]...)
	return n, err
}

// pass ends recording once the handshake has succeeded.
func (p *probe) pass() {
	p.decided, p.sent = true, nil
	p.SetReadDeadline(time.Time{})
}

var methods = [][]byte{[]byte("GET "), []byte("POST "), []byte("HEAD "), []byte("PUT "),
	[]byte("DELETE "), []byte("OPTIONS "), []byte("PATCH ")}

func isHTTP(b []byte) bool {
	for _, m := range methods {
		if bytes.HasPrefix(b, m) {
			return true
		}
	}
	return false
}

// replayed is a connection whose first bytes were already read.
type replayed struct {
	net.Conn
	r io.Reader
}

func (c *replayed) Read(b []byte) (int, error) { return c.r.Read(b) }

// conns is a net.Listener of the connections sent to it.
type conns chan net.Conn

func (l conns) Accept() (net.Conn, error) { return <-l, nil }
func (l conns) Close() error              { return nil }
func (l conns) Addr() net.Addr            { return &net.TCPAddr{} }
