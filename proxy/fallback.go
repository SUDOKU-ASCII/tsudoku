package proxy

import (
	"bytes"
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
// probeIdle, probeMax passes or maxProbe bytes arrive. A client sends its
// hello at once, so one that sends nothing for probeFirst is a probe
// waiting for the server to speak first, as for SMTP: the fallback speaks.
const (
	probeFirst = time.Second
	probeIdle  = 3 * time.Second
	probeMax   = 30 * time.Second
	maxProbe   = 16 << 10
)

var (
	errProbe    = errors.New("proxy: handshake too long")
	errFallback = errors.New("proxy: fallback must be host:port or an http(s) URL")
)

// Fallback is a TCP service that failed connections are relayed to, raw,
// so that a probe meets nothing but the service: a web site, or a port
// forward or another proxy.
type Fallback struct {
	addr string   // host:port to dial
	url  *url.URL // target of HTTP requests that arrive as httpht's
}

// ParseFallback parses host:port or an http(s) URL, which only adds the
// default port. Requests that reach httpht's web server go to the URL,
// https if the port is 443.
func ParseFallback(s string) (*Fallback, error) {
	if !strings.Contains(s, "://") {
		host, port, err := net.SplitHostPort(s)
		if err != nil || host == "" {
			return nil, errFallback
		}
		u := &url.URL{Scheme: "http", Host: s}
		switch port {
		case "443":
			u.Scheme = "https"
			fallthrough
		case "80":
			u.Host = strings.TrimSuffix(s, ":"+port) // as browsers send Host
		}
		return &Fallback{addr: s, url: u}, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return nil, errFallback
	}
	port := map[string]string{"http": "80", "https": "443"}[u.Scheme]
	if port == "" {
		return nil, errFallback
	}
	if u.Port() != "" {
		port = u.Port()
	}
	return &Fallback{addr: net.JoinHostPort(u.Hostname(), port), url: u}, nil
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
	if len(p.sent) == 0 {
		t = p.start.Add(probeFirst)
	}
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
