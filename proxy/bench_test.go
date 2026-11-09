package proxy

import (
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// BenchmarkProxy measures each way to a target end to end, over loopback:
// TCP as the throughput of an echo, UDP as the round trip of one datagram,
// which is latency, not throughput: one datagram is in flight at a time.
func BenchmarkProxy(b *testing.B) {
	e := setup(b)
	for _, w := range []struct{ name, proxy string }{{"tot", e.proxy}, {"tou", e.forced}, {"httpht", e.web}} {
		b.Run(w.name, func(b *testing.B) {
			c, _ := socksRequest(b, w.proxy, 1, addr{ip: e.tcpEcho.Addr(), port: e.tcpEcho.Port()})
			c.SetDeadline(time.Now().Add(time.Minute))
			buf := make([]byte, 32<<10)
			b.SetBytes(int64(len(buf)))
			go func() {
				for range b.N {
					if _, err := c.Write(buf); err != nil {
						return
					}
				}
			}()
			if _, err := io.CopyN(io.Discard, c, int64(b.N*len(buf))); err != nil {
				b.Fatal(err)
			}
		})
	}
	for _, w := range []struct{ name, proxy string }{{"uot", e.proxy}, {"uou", e.native}} {
		b.Run(w.name, func(b *testing.B) {
			_, bound := socksRequest(b, w.proxy, 3, addr{ip: netip.IPv4Unspecified()})
			uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
			if err != nil {
				b.Fatal(err)
			}
			defer uc.Close()
			uc.SetDeadline(time.Now().Add(time.Minute))
			p := appendAddr([]byte{0, 0, 0}, addr{ip: e.udpEcho.Addr(), port: e.udpEcho.Port()})
			p = append(p, make([]byte, 1200)...)
			r := make([]byte, 2048)
			for b.Loop() {
				uc.Write(p)
				if _, err := uc.Read(r); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
