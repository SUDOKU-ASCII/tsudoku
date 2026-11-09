package proxy

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

// BenchmarkProxy measures each way to a target end to end, over loopback:
// the throughput of an echo, and for UDP also the round trip of one
// datagram.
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
		for _, rtt := range []bool{false, true} {
			name := w.name
			if rtt {
				name += "-rtt"
			}
			b.Run(name, func(b *testing.B) { benchUDP(b, e, w.proxy, rtt) })
		}
	}
}

// benchUDP sends 1200-byte datagrams to the UDP echo through proxy: as a
// throughput, up to 64 in flight, or as round trips, one at a time.
func benchUDP(b *testing.B, e env, proxy string, rtt bool) {
	_, bound := socksRequest(b, proxy, 3, addr{ip: netip.IPv4Unspecified()})
	uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		b.Fatal(err)
	}
	defer uc.Close()
	uc.SetReadBuffer(1 << 20)
	p := appendAddr([]byte{0, 0, 0}, addr{ip: e.udpEcho.Addr(), port: e.udpEcho.Port()})
	p = append(p, make([]byte, 1200)...)
	r := make([]byte, 2048)
	window := 64
	if rtt {
		window = 1
	} else {
		b.SetBytes(int64(len(p)))
	}
	out, lost := 0, 0 // in flight; given up as lost after a silence
	for range b.N {
		for out >= window {
			uc.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			if _, err := uc.Read(r); err == nil {
				out--
			} else if errors.Is(err, os.ErrDeadlineExceeded) {
				lost, out = lost+out, 0
			} else {
				b.Fatal(err)
			}
		}
		uc.Write(p)
		out++
	}
	if lost > 0 {
		b.ReportMetric(float64(lost)/float64(b.N), "lost/op")
	}
}
