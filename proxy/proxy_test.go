package proxy

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/session"
)

func listen(t *testing.T) net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// setup starts echo targets, a server on TCP and UDP, and two clients, one
// carrying UDP over TCP and one natively; it returns the clients' proxy
// addresses and the TCP and UDP echo addresses.
func setup(t *testing.T) (proxy, native string, tcpEcho, udpEcho netip.AddrPort) {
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
	spc, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(sln.Addr().(*net.TCPAddr).AddrPort()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { spc.Close() })
	srv := NewServer(hs)
	go srv.Serve(sln)
	go srv.ServeUDP(spc)
	go NewClient(sln.Addr().String(), hc, 2).Serve(cln)
	nc := NewClient(sln.Addr().String(), hc, 2)
	nc.OpenUDP = nc.DialUDP
	go nc.Serve(nln)
	return cln.Addr().String(), nln.Addr().String(),
		echo.Addr().(*net.TCPAddr).AddrPort(), uc.LocalAddr().(*net.UDPAddr).AddrPort()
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
	proxy, native, tcpEcho, udpEcho := setup(t)
	msg := bytes.Repeat([]byte("tsudoku "), 100<<10)

	t.Run("socks", func(t *testing.T) {
		c, _ := socksRequest(t, proxy, 1, addr{ip: tcpEcho.Addr(), port: tcpEcho.Port()})
		echoed(t, c, c, msg)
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

	for name, proxy := range map[string]string{"uot": proxy, "uou": native} {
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
