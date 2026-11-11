package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/mux"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

// The reverse proxy: a client exposes names, each a service on its side,
// and the server's reverse port takes connections for those names in the
// services' own protocols, carrying each over a stream the server opens on
// the client's session.
//
// A name is a host, a host and a path prefix (example.com/music), a path
// prefix alone (/music, or / for all HTTP), ssh or minecraft. A connection
// asks for a name by its protocol: HTTP by Host and path, request by
// request; SSH by its banner, for ssh; Minecraft by its handshake, for
// minecraft. Others are closed.
//
// The client opens a mux.KindExpose stream whose address lists the names,
// each len(1) | name. The server answers with a byte per name: 0 if it
// takes it, 1 if not, because the user may not expose it or the server has
// no reverse port. Until the stream ends, the server opens streams of
// mux.KindStream whose address is len(1) | name | the visitor's address,
// and the client connects them to the name's service.
//
// A service is host:port, its connections relayed as they are, or an HTTP
// URL, a mount, whose requests the client proxies to it with the name's
// path replaced by the URL's (see mount). Its pages still ask for paths
// outside the name, so the server takes a request that no name but a
// root one (a host, or /) would, to the name of the page it comes from:
// by Referer, or but for a navigation, which may be typed, by the cookie
// mountCookie, set by the last navigation to a name. A navigation so
// taken is redirected under the name.

const sniffTimeout = 30 * time.Second

var errName = errors.New("proxy: a name is a host, a host and path, a path, or ssh, of 1 to 255 bytes")

// exposeName returns name as the server looks it up: the host in lower
// case, without a trailing slash on the path, except for / itself.
func exposeName(name string) (string, error) {
	if name == "" {
		return "", errName
	}
	host, path, _ := strings.Cut(name, "/")
	if path = strings.TrimRight(path, "/"); path != "" || host == "" {
		path = "/" + path
	}
	name = strings.ToLower(host) + path
	if len(name) > 255 || strings.ContainsAny(host, " :") {
		return "", errName
	}
	return name, nil
}

func appendNames(b []byte, names []string) []byte {
	for _, n := range names {
		b = append(append(b, byte(len(n))), n...)
	}
	return b
}

func parseNames(b []byte) (names []string) {
	for len(b) > 0 {
		n := int(b[0])
		if n == 0 || len(b) < 1+n {
			return nil
		}
		names, b = append(names, string(b[1:1+n])), b[1+n:]
	}
	return names
}

// exposed maps the names exposed to the sessions that serve them, the
// latest session of a name winning. It takes no names until it has a map,
// made when the reverse port opens.
type exposed struct {
	mu sync.Mutex
	m  map[string]exposer
}

type exposer struct {
	sess *mux.Session
	user *users.User
}

func (e *exposed) add(name string, sess *mux.Session, u *users.User) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.m != nil {
		e.m[name] = exposer{sess, u}
	}
	return e.m != nil
}

func (e *exposed) remove(names []string, sess *mux.Session) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range names {
		if e.m[n].sess == sess {
			delete(e.m, n)
		}
	}
}

func (e *exposed) get(name string) *mux.Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.m[name].sess
}

// Exposed returns the names exposed now, by user, sorted.
func (s *Server) Exposed() map[*users.User][]string {
	s.exposed.mu.Lock()
	defer s.exposed.mu.Unlock()
	m := make(map[*users.User][]string)
	for n, e := range s.exposed.m {
		m[e.user] = append(m[e.user], n)
	}
	for _, names := range m {
		slices.Sort(names)
	}
	return m
}

// route returns the name an HTTP request for host and path asks for: the
// longest exposed host and path prefix, else path prefix alone.
func (e *exposed) route(host, path string) (string, *mux.Session) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, h := range [2]string{host, ""} {
		for p := path; ; p = p[:strings.LastIndexByte(p, '/')] {
			n := h + p
			if n == "" {
				n = "/"
			}
			if e := e.m[n]; e.sess != nil {
				return n, e.sess
			}
			if p == "" {
				break
			}
		}
	}
	return "", nil
}

// isRoot reports whether name, as route returns it, takes all the paths of
// its host, or is none: a request for it may be claimed by another name.
func isRoot(name string) bool {
	_, p := namePath(name)
	return p == "" || p == "/"
}

// mountCookie names the cookie of the last name below the root that a page
// was opened under.
const mountCookie = "tsudoku-mount"

// claim returns the name below the root that a request routed to the root
// belongs to: that of the page it was made from, by its Referer, or with
// none, as for a WebSocket, but for a page itself, that of the last page
// opened, by the cookie. A service that knows nothing of its name's path
// makes such requests with paths of its own, such as /static/app.js.
func (e *exposed) claim(r *http.Request, navigate bool) (string, *mux.Session) {
	var path string
	if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host != r.Host {
			return "", nil
		}
		path = u.Path
	} else if c, err := r.Cookie(mountCookie); err == nil && !navigate {
		_, path = namePath(c.Value)
	}
	if path == "" {
		return "", nil
	}
	if n, sess := e.route(r.Host, path); !isRoot(n) {
		return n, sess
	}
	return "", nil
}

func setMountCookie(w http.ResponseWriter, r *http.Request, name string) {
	if c, err := r.Cookie(mountCookie); err != nil || c.Value != name {
		http.SetCookie(w, &http.Cookie{Name: mountCookie, Value: name, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
}

// expose takes the names a client exposes on st for as long as st stays
// open.
func (s *Server) expose(st *mux.Stream, sess *mux.Session, u *users.User) {
	defer st.Close()
	names := parseNames(st.Addr())
	if names == nil {
		return
	}
	reply := make([]byte, len(names))
	var taken []string
	for i, n := range names {
		if c, err := exposeName(n); err != nil || c != n || !u.MayExpose(n) || !s.exposed.add(n, sess, u) {
			reply[i] = 1
			continue
		}
		taken = append(taken, n)
	}
	defer s.exposed.remove(taken, sess)
	if len(taken) > 0 {
		logs.Info.Printf("%v › exposes %s", u, strings.Join(taken, ", "))
	}
	if len(taken) < len(names) {
		logs.Warn.Printf("%v › refused: %s: not a name, not in the user's expose, or no reverse port", u, refused(names, reply))
	}
	if _, err := st.Write(reply); err == nil {
		io.Copy(io.Discard, st) // until the client withdraws, or the session ends
	}
	logs.Debug.Printf("%v › exposes no more %s", u, strings.Join(taken, ", "))
}

func refused(names []string, reply []byte) string {
	var r []string
	for i, n := range names {
		if reply[i] != 0 {
			r = append(r, n)
		}
	}
	return strings.Join(r, ", ")
}

// ServeReverse serves the reverse port on ln until ln fails.
func (s *Server) ServeReverse(ln net.Listener) error {
	s.exposed.mu.Lock()
	if s.exposed.m == nil {
		s.exposed.m = make(map[string]exposer)
	}
	s.exposed.mu.Unlock()
	web := make(conns)
	go (&http.Server{Handler: s.reverseHTTP(), ReadHeaderTimeout: sniffTimeout,
		IdleTimeout: 2 * time.Minute, ErrorLog: quiet}).Serve(web)
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.reverse(c, web)
	}
}

// reverse takes a connection to the reverse port to the service it asks
// for, by its protocol.
func (s *Server) reverse(c net.Conn, web conns) {
	c.SetReadDeadline(time.Now().Add(sniffTimeout))
	r := bufio.NewReader(c)
	b, err := r.Peek(8)
	var name string
	switch {
	case err != nil:
	case isHTTP(b):
		c.SetReadDeadline(time.Time{})
		web <- &replayed{c, r}
		return
	case bytes.HasPrefix(b, []byte("SSH-")):
		name = "ssh"
	case isMinecraft(r):
		name = "minecraft"
	}
	var st *mux.Stream
	if sess := s.exposed.get(name); sess != nil {
		st, err = sess.Open(mux.KindStream, exposedAddr(name, c.RemoteAddr()))
	} else if name != "" {
		err = errors.New("not exposed")
	}
	if logs.Debug.On() && name != "" {
		logs.Debug.Printf("%v › reverse %s%s", c.RemoteAddr(), name, failure(err))
	}
	if st == nil {
		c.Close()
		return
	}
	c.SetReadDeadline(time.Time{})
	b, _ = r.Peek(r.Buffered())
	if _, err := st.Write(b); err != nil {
		c.Close()
		st.Close()
		return
	}
	relay(c, st)
}

func exposedAddr(name string, from net.Addr) []byte {
	b := appendNames(nil, []string{name})
	var ap netip.AddrPort
	if a, ok := from.(*net.TCPAddr); ok {
		ap = a.AddrPort()
	} else {
		ap, _ = netip.ParseAddrPort(from.String())
	}
	return appendAddr(b, addr{ip: ap.Addr().Unmap(), port: ap.Port()})
}

// exposedTo is the session and name a request goes to.
type exposedTo struct {
	sess *mux.Session
	name string
	from net.Addr
}

// reverseHTTP proxies each request to the name it asks for, over a stream
// of its own.
func (s *Server) reverseHTTP() http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetXForwarded()
			r.Out.URL.Scheme, r.Out.URL.Host = "http", r.In.Host
			if r.In.Host == "" { // HTTP/1.0: the address asked
				r.Out.URL.Host = r.In.Context().Value(http.LocalAddrContextKey).(net.Addr).String()
			}
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				to := ctx.Value(exposedTo{}).(exposedTo)
				return to.sess.Open(mux.KindStream, exposedAddr(to.name, to.from))
			},
			DisableKeepAlives: true, // a stream costs no round trip
		},
		ErrorLog: quiet,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, sess := s.exposed.route(r.Host, r.URL.Path)
		navigate := r.Header.Get("Sec-Fetch-Mode") == "navigate"
		if isRoot(name) {
			if n, ss := s.exposed.claim(r, navigate); ss != nil {
				if navigate { // keep the page under the name, for the Referer of what it asks for next
					_, p := namePath(n)
					to := &url.URL{Path: strings.TrimSuffix(p, "/") + r.URL.Path, RawPath: strings.TrimSuffix(p, "/") + r.URL.EscapedPath(), RawQuery: r.URL.RawQuery}
					setMountCookie(w, r, n)
					http.Redirect(w, r, to.String(), http.StatusTemporaryRedirect)
					return
				}
				name, sess = n, ss
			}
		} else if navigate && sess != nil {
			setMountCookie(w, r, name)
		}
		from, _ := net.ResolveTCPAddr("tcp", r.RemoteAddr)
		if logs.Debug.On() {
			logs.Debug.Printf("%v › reverse http %s%s → %s", from, r.Host, r.URL.Path, name)
		}
		if sess == nil {
			http.NotFound(w, r)
			return
		}
		rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), exposedTo{}, exposedTo{sess, name, from})))
	})
}

// isMinecraft reports whether r starts with a Minecraft handshake. Its
// server address is not a name: players mostly give the server's IP.
func isMinecraft(r *bufio.Reader) bool {
	b, _ := r.Peek(r.Buffered())
	l, n := varint(b)
	if n == 0 || l < 7 || l > 1100 || b[n] != 0 { // id 0, version, address, port, state
		return false
	}
	p, err := r.Peek(n + l)
	if err != nil {
		return false
	}
	p = p[n+1:]
	if _, n = varint(p); n == 0 { // protocol version
		return false
	}
	p = p[n:]
	l, n = varint(p)
	if n == 0 || l > len(p)-n-3 {
		return false
	}
	state, n := varint(p[n+l+2:])
	return n != 0 && state >= 1 && state <= 3
}

// varint decodes a Minecraft VarInt, returning its length too, 0 if b
// holds none.
func varint(b []byte) (v, n int) {
	for i := 0; i < 5 && i < len(b); i++ {
		v |= int(b[i]&0x7f) << (7 * i)
		if b[i] < 0x80 {
			return v, i + 1
		}
	}
	return 0, 0
}

// service is what a name exposes: a host:port connected to, or a mount.
type service struct {
	addr  string
	mount *mount
	web   conns // where a mount's streams go
}

// Expose serves names, each mapped to a local host:port, or to a URL to
// mount, to the server's reverse port. It returns at once, serving them on a session of their own
// that is dialed again whenever it ends.
func (c *Client) Expose(services map[string]string) error {
	byName := make(map[string]service, len(services))
	var web conns
	for n, t := range services {
		name, err := exposeName(n)
		if err != nil {
			return fmt.Errorf("expose: %q: %w", n, err)
		}
		var svc service
		if strings.Contains(t, "://") {
			if svc.mount, err = newMount(name, t); err != nil {
				return fmt.Errorf("expose: %q: %w", n, err)
			}
			if web == nil {
				web = make(conns)
				go serveMounts(web)
			}
			svc.web = web
		} else if _, _, err := net.SplitHostPort(t); err != nil {
			return fmt.Errorf("expose: %q: %q is neither host:port nor a URL", n, t)
		}
		svc.addr = t
		byName[name] = svc
	}
	names := slices.Sorted(maps.Keys(byName))
	go func() {
		for wait := time.Second; ; wait = min(2*wait, time.Minute) {
			start := time.Now()
			err := c.expose(names, byName)
			c.reached(wayExpose, err)
			if time.Since(start) > time.Minute { // it worked for a while
				wait = time.Second
			}
			time.Sleep(wait)
		}
	}()
	return nil
}

// expose serves the names on one session until it ends.
func (c *Client) expose(names []string, byName map[string]service) error {
	sc, err := c.dial()
	if err != nil {
		return err
	}
	sess := mux.ClientAccepting(sc)
	defer sess.Close()
	st, err := sess.Open(mux.KindExpose, appendNames(nil, names))
	if err != nil {
		return err
	}
	reply := make([]byte, len(names))
	if _, err := io.ReadFull(st, reply); err != nil {
		if err == mux.ErrReset {
			return errors.New("the server takes no exposes: is it older than this client?")
		}
		return fmt.Errorf("no server hello: %w; are the keys right, and the user neither blocked nor out of data?", err)
	}
	var taken []string
	for i, n := range names {
		if reply[i] == 0 {
			taken = append(taken, n)
		}
	}
	if len(taken) == 0 {
		return fmt.Errorf("refused: %s: not in the user's expose, or no reverse port", refused(names, reply))
	}
	c.reached(wayExpose, nil)
	if len(taken) < len(names) {
		logs.Warn.Printf("server %s › refused: %s: not in the user's expose, or no reverse port", c.server, refused(names, reply))
	}
	logs.Info.Printf("server %s › exposing %s", c.server, strings.Join(taken, ", "))
	go func() {
		io.Copy(io.Discard, st) // the server ends the exposes only with the session
		sess.Close()
	}()
	for {
		st, err := sess.Accept()
		if err != nil {
			return fmt.Errorf("exposes end: %w", err)
		}
		go serveExposed(st, byName)
	}
}

// serveExposed connects a stream the server opened to the service of the
// name in its address, len(1) | name | the visitor's address.
func serveExposed(st *mux.Stream, byName map[string]service) {
	b := st.Addr()
	var name string
	var from addr
	err := errAddr
	if len(b) > 0 && len(b) > int(b[0]) {
		name = string(b[1 : 1+b[0]])
		from, _, err = parseAddr(b[1+b[0]:])
	}
	svc, ok := byName[name]
	if err != nil || !ok {
		st.Close()
		return
	}
	if svc.mount != nil {
		svc.web <- &mounted{st, svc.mount}
		return
	}
	t, err := net.DialTimeout("tcp", svc.addr, dialTimeout)
	if logs.Debug.On() {
		logs.Debug.Printf("%v › %s → %s%s", from, name, svc.addr, failure(err))
	}
	if err != nil {
		st.Close()
		return
	}
	relay(st, t)
}
