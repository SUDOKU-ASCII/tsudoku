package proxy

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/httpht"
	"github.com/SUDOKU-ASCII/tsudoku/route"
	"github.com/SUDOKU-ASCII/tsudoku/session"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

func listen(t *testing.T) net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// env is a server on TCP, UDP and httpht, with echo targets and clients.
type env struct {
	proxy  string // client with UDP over TCP
	native string // client with native UDP
	forced string // client with TCP over native UDP too
	web    string // client over httpht
	direct string // client in direct mode, rejecting blocked.example
	server string

	tcpEcho, udpEcho netip.AddrPort
}

func setup(t *testing.T) env {
	echo := listen(t)
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	uc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { uc.Close() })
	go func() {
		b := make([]byte, 8192)
		for {
			n, from, err := uc.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			uc.WriteToUDPAddrPort(b[:n], from)
		}
	}()

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "fallback "+r.URL.Path)
	}))
	t.Cleanup(web.Close)

	spriv, spub := session.GenerateKey()
	cpriv, _ := session.GenerateKey()
	cred, _ := session.Credential(cpriv)
	hs, err := session.NewServer(spriv, []string{cred}, 0.1)
	if err != nil {
		t.Fatal(err)
	}
	hc, err := session.NewClient(spub, cpriv, 0.1)
	if err != nil {
		t.Fatal(err)
	}
	sln, cln, nln := listen(t), listen(t), listen(t)
	// On every address, as a server listening on ":port" does: one
	// dual-stack socket, whose IPv4 peers have mapped addresses.
	spc, err := net.ListenUDP("udp", &net.UDPAddr{Port: sln.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { spc.Close() })
	fb, err := ParseFallback(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	ht := httpht.NewServer(spub, fb.Handler())
	srv := NewServer(hs, fb, ht)
	go srv.Serve(sln)
	go srv.Serve(ht)
	go srv.ServeUDP(spc)
	server := sln.Addr().String()
	go NewClient(server, hc, 2).Serve(cln)
	nc := NewClient(server, hc, 2)
	nc.OpenUDP = nc.DialUDP
	go nc.Serve(nln)
	fln := listen(t)
	fc := NewClient(server, hc, 2)
	fc.OpenTCP, fc.OpenUDP = fc.DialTCP, fc.DialUDP
	go fc.Serve(fln)
	wln := listen(t)
	wc := NewClient(server, hc, 2)
	wc.Dial = httpht.NewDialer("http://"+server+"/any/prefix", spub, nil).Dial
	go wc.Serve(wln)
	dln := listen(t)
	dc := NewClient("127.0.0.1:1", hc, 1) // never used
	if dc.Router, err = route.New("direct", []string{"!DOMAIN,blocked.example", "_DOMAIN,ignored.example"}); err != nil {
		t.Fatal(err)
	}
	go dc.Serve(dln)
	return env{cln.Addr().String(), nln.Addr().String(), fln.Addr().String(), wln.Addr().String(), dln.Addr().String(), server,
		echo.Addr().(*net.TCPAddr).AddrPort(), uc.LocalAddr().(*net.UDPAddr).AddrPort()}
}

func socksRequest(t *testing.T, proxy string, cmd byte, a addr) (net.Conn, netip.AddrPort) {
	c, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write(appendAddr([]byte{5, 1, 0, 5, cmd, 0}, a))
	b := make([]byte, 2+3+7)
	if _, err := io.ReadFull(c, b); err != nil || b[1] != 0 || b[3] != 0 {
		t.Fatalf("socks: %v %x", err, b)
	}
	bound, _, err := parseAddr(b[5:])
	if err != nil {
		t.Fatal(err)
	}
	return c, netip.AddrPortFrom(bound.ip, bound.port)
}

// echoed writes msg, half-closes and expects msg back followed by EOF.
func echoed(t *testing.T, c net.Conn, r io.Reader, msg []byte) {
	go func() {
		c.Write(msg)
		c.(*net.TCPConn).CloseWrite()
	}()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("echo: %v, %d of %d bytes", err, len(got), len(msg))
	}
}

func TestProxy(t *testing.T) {
	e := setup(t)
	proxy, tcpEcho, udpEcho := e.proxy, e.tcpEcho, e.udpEcho
	msg := bytes.Repeat([]byte("tsudoku "), 100<<10)

	t.Run("socks", func(t *testing.T) {
		c, _ := socksRequest(t, proxy, 1, addr{ip: tcpEcho.Addr(), port: tcpEcho.Port()})
		echoed(t, c, c, msg)
	})

	t.Run("tou", func(t *testing.T) {
		c, _ := socksRequest(t, e.forced, 1, addr{ip: tcpEcho.Addr(), port: tcpEcho.Port()})
		echoed(t, c, c, msg)
	})

	t.Run("httpht", func(t *testing.T) {
		c, _ := socksRequest(t, e.web, 1, addr{ip: tcpEcho.Addr(), port: tcpEcho.Port()})
		echoed(t, c, c, msg)
	})

	t.Run("route", func(t *testing.T) {
		c, _ := socksRequest(t, e.direct, 1, addr{ip: tcpEcho.Addr(), port: tcpEcho.Port()})
		echoed(t, c, c, msg)
		c, err := net.Dial("tcp", e.direct)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		c.Write(appendAddr([]byte{5, 1, 0, 5, 1, 0}, addr{host: "blocked.example", port: 80}))
		b := make([]byte, 2+3+7)
		if _, err := io.ReadFull(c, b); err != nil || b[3] != 2 {
			t.Fatalf("reject: %v %x", err, b)
		}
	})

	t.Run("fallback", func(t *testing.T) {
		// Other HTTP requests are served by the fallback, per request.
		resp, err := http.Post("http://"+e.server+"/any/prefix/x", "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "fallback /any/prefix/x" {
			t.Fatalf("%q", b)
		}
		// Anything else is replayed to it raw: here, at once, a request
		// line the handshake rejects unless it ends in "\r\n".
		for _, probe := range []string{"\x16\x03\x01", "BREW /x HTTP/1.1"} {
			c, err := net.Dial("tcp", e.server)
			if err != nil {
				t.Fatal(err)
			}
			c.SetDeadline(time.Now().Add(5 * time.Second))
			io.WriteString(c, probe+"\r\n\r\n")
			b, _ := io.ReadAll(c)
			c.Close()
			if !bytes.HasPrefix(b, []byte("HTTP/1.1 400 Bad Request")) {
				t.Fatalf("%q: %q", probe, b)
			}
		}
	})

	t.Run("http", func(t *testing.T) {
		c, err := net.Dial("tcp", proxy)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(c, "CONNECT "+tcpEcho.String()+" HTTP/1.1\r\nHost: "+tcpEcho.String()+"\r\n\r\n")
		r := bufio.NewReader(c)
		resp, err := http.ReadResponse(r, nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(err, resp)
		}
		echoed(t, c, r, msg)
	})

	for name, proxy := range map[string]string{"uot": proxy, "uou": e.native, "force": e.forced, "direct": e.direct} {
		t.Run(name, func(t *testing.T) {
			_, bound := socksRequest(t, proxy, 3, addr{ip: netip.IPv4Unspecified()})
			uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
			if err != nil {
				t.Fatal(err)
			}
			defer uc.Close()
			uc.SetDeadline(time.Now().Add(5 * time.Second))
			head := appendAddr([]byte{0, 0, 0}, addr{ip: udpEcho.Addr(), port: udpEcho.Port()})
			for i, n := range []int{0, 1000, 5000} { // 5000 takes fragments
				p := append(head, bytes.Repeat([]byte{byte(i)}, n)...)
				uc.Write(p)
				b := make([]byte, 8192)
				n, err := uc.Read(b)
				if err != nil || !bytes.Equal(b[:n], p) {
					t.Fatalf("datagram %d: %v", i, err)
				}
			}
		})
	}
}

// A probe that waits for the server to speak first, as an SMTP client
// does, soon hears the fallback's greeting.
func TestFallbackFirst(t *testing.T) {
	banner := listen(t)
	go func() {
		for {
			c, err := banner.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, "220 mail.example ESMTP\r\n")
			c.Close()
		}
	}()
	spriv, _ := session.GenerateKey()
	hs, err := session.NewServer(spriv, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := ParseFallback(banner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	go NewServer(hs, fb, nil).Serve(ln)
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	c.SetDeadline(start.Add(5 * time.Second))
	b, err := io.ReadAll(c)
	if string(b) != "220 mail.example ESMTP\r\n" || time.Since(start) > probeFirst+time.Second {
		t.Fatalf("%q %v after %v", b, err, time.Since(start))
	}
}

// A blocked user, or one out of data, is a probe to the fallback; a
// throttled one gets its bandwidth.
func TestUsers(t *testing.T) {
	echo := listen(t)
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	to := echo.Addr().(*net.TCPAddr).AddrPort()
	spriv, spub := session.GenerateKey()
	var cfgs []users.Config
	var privs []string
	for _, c := range []users.Config{{Blocked: true}, {Data: 1e-3}, {Bandwidth: []float64{16, 16}}} {
		priv, _ := session.GenerateKey()
		c.Key, _ = session.Credential(priv)
		cfgs, privs = append(cfgs, c), append(privs, priv)
	}
	us, err := users.New(cfgs)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := session.NewServer(spriv, us.Credentials(), 0)
	if err != nil {
		t.Fatal(err)
	}
	closer := listen(t) // the fallback, which hangs up
	go func() {
		for {
			c, err := closer.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	fb, err := ParseFallback(closer.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	sln := listen(t)
	srv := NewServer(hs, fb, nil)
	srv.Users = us
	go srv.Serve(sln)
	proxies := make([]string, len(privs))
	for i, priv := range privs {
		hc, err := session.NewClient(spub, priv, 0)
		if err != nil {
			t.Fatal(err)
		}
		ln := listen(t)
		go NewClient(sln.Addr().String(), hc, 1).Serve(ln)
		proxies[i] = ln.Addr().String()
	}
	// echo returns how many of n bytes came back.
	echoes := func(proxy string, n int) int {
		c, _ := socksRequest(t, proxy, 1, addr{ip: to.Addr(), port: to.Port()})
		go func() {
			c.Write(make([]byte, n))
			c.(*net.TCPConn).CloseWrite()
		}()
		got, _ := io.Copy(io.Discard, c)
		return int(got)
	}
	if n := echoes(proxies[0], 1000); n != 0 {
		t.Fatalf("blocked user: %d bytes", n)
	}
	// 1 MB on the wire is some 370 kB each way.
	if n := echoes(proxies[1], 300e3); n != 300e3 {
		t.Fatalf("user with data: %d bytes", n)
	}
	if n := echoes(proxies[1], 300e3); n >= 300e3 {
		t.Fatal("user out of data: all of it")
	}
	if n := echoes(proxies[1], 1000); n != 0 {
		t.Fatalf("user out of data: %d bytes", n)
	}
	start := time.Now()
	if n := echoes(proxies[2], 1e6); n != 1e6 { // 2 MB/s each way
		t.Fatalf("throttled user: %d bytes", n)
	}
	if d := time.Since(start); d < 400*time.Millisecond || d > 900*time.Millisecond {
		t.Fatalf("throttled user: 1 MB in %v", d)
	}
}
