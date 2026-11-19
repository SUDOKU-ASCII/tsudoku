package proxy

import (
	"bytes"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/session"
)

// hungUp expects the connection to a, through proxy, to end with nothing
// echoed: the client answers before the server dials.
func hungUp(t *testing.T, proxy string, a addr) {
	c, _ := socksRequest(t, proxy, 1, a)
	c.Write([]byte("x"))
	if b, err := io.ReadAll(c); err != nil || len(b) > 0 {
		t.Fatalf("%v %q", err, b)
	}
}

// outboundClient returns a client's SOCKS5 address, its server reaching
// targets through outbound.
func outboundClient(t *testing.T, outbound string, native bool) string {
	out, err := ParseOutbound(outbound)
	if err != nil {
		t.Fatal(err)
	}
	spriv, spub := session.GenerateKey()
	cpriv, _ := session.GenerateKey()
	cred, _ := session.Credential(cpriv)
	hs, _ := session.NewServer(spriv, []string{cred}, 0)
	hc, _ := session.NewClient(spub, cpriv, 0)
	fb, _ := ParseFallback("127.0.0.1:1")
	sln := listen(t)
	srv := NewServer(hs, fb, nil)
	srv.Outbound = out
	go srv.Serve(sln)
	c := NewClient(sln.Addr().String(), hc, 1)
	if native {
		spc, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(sln.Addr().(*net.TCPAddr).AddrPort()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { spc.Close() })
		go srv.ServeUDP(spc)
		c.OpenTCP, c.OpenUDP = c.DialTCP, c.DialUDP
	}
	ln := listen(t)
	go c.Serve(ln)
	return ln.Addr().String()
}

// The outbound, here a tsudoku client in direct mode as the SOCKS5 server,
// carries TCP and UDP, names unresolved.
func TestOutbound(t *testing.T) {
	e := setup(t)
	msg := bytes.Repeat([]byte("tsudoku "), 10<<10)
	for name, native := range map[string]bool{"tcp": false, "udp": true} {
		t.Run(name, func(t *testing.T) {
			proxy := outboundClient(t, "socks5://"+e.direct, native)
			c, _ := socksRequest(t, proxy, 1, addr{host: "localhost", port: e.tcpEcho.Port()})
			echoed(t, c, c, msg)
			hungUp(t, proxy, addr{host: "blocked.example", port: 80}) // by the outbound's rules

			_, bound := socksRequest(t, proxy, 3, addr{ip: netip.IPv4Unspecified()})
			uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
			if err != nil {
				t.Fatal(err)
			}
			defer uc.Close()
			uc.SetDeadline(time.Now().Add(5 * time.Second))
			p := appendAddr([]byte{0, 0, 0}, addr{ip: e.udpEcho.Addr(), port: e.udpEcho.Port()})
			p = append(p, "datagram"...)
			uc.Write(p)
			b := make([]byte, 2048)
			n, err := uc.Read(b)
			if err == nil && !bytes.Equal(b[:n], p) {
				err = io.ErrUnexpectedEOF
			}
			if err != nil {
				t.Fatalf("datagram: %v", err)
			}
		})
	}
}

// With the outbound down, nothing goes out directly.
func TestOutboundDown(t *testing.T) {
	e := setup(t)
	hungUp(t, outboundClient(t, "socks5://127.0.0.1:1", false), addr{ip: e.tcpEcho.Addr(), port: e.tcpEcho.Port()})
}

// Username and password go to the outbound with the request.
func TestOutboundAuth(t *testing.T) {
	s := listen(t)
	want := append([]byte{5, 1, 2, 1, 5}, "alice\x06secret\x05\x01\x00\x03\x0bexample.com\x00\x50"...)
	go func() {
		c, err := s.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		got := make([]byte, len(want))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, want) {
			t.Errorf("request %q", got)
			return
		}
		c.Write([]byte{5, 2, 1, 0, 5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		io.Copy(c, c)
	}()
	o, err := ParseOutbound("socks5://alice:secret@" + s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c, err := o.dial(appendAddr(nil, addr{host: "example.com", port: 80}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("hi"))
	b := make([]byte, 2)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "hi" {
		t.Fatalf("%v %q", err, b)
	}
	for _, bad := range []string{"socks5://127.0.0.1", "http://127.0.0.1:1080", "socks5://:p@127.0.0.1:1080"} {
		if _, err := ParseOutbound(bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
