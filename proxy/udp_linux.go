package proxy

import (
	"net"
	"net/netip"

	"golang.org/x/net/ipv4"

	"github.com/SUDOKU-ASCII/tsudoku/session"
)

// batchSize is the datagrams a system call may read.
const batchSize = 32

// batch reads and writes the datagrams of a UDP socket, many per system
// call: recvmmsg and sendmmsg. Reads are for one goroutine; each writer is
// for one goroutine at a time.
type batch struct {
	pc   *ipv4.PacketConn // its family does not matter to the batch calls
	ms   []ipv4.Message
	i, n int // ms[i:n] are read and not yet returned
}

func newBatch(c *net.UDPConn) *batch {
	b := &batch{pc: ipv4.NewPacketConn(c), ms: make([]ipv4.Message, batchSize)}
	for i := range b.ms {
		b.ms[i].Buffers = [][]byte{make([]byte, session.MaxPacket+1)}
	}
	return b
}

// read returns the next datagram, valid until the next call, and its
// source.
func (b *batch) read() ([]byte, netip.AddrPort, error) {
	if b.i == b.n {
		n, err := b.pc.ReadBatch(b.ms, 0)
		if err != nil {
			return nil, netip.AddrPort{}, err
		}
		b.i, b.n = 0, n
	}
	m := &b.ms[b.i]
	b.i++
	var from netip.AddrPort
	if a, ok := m.Addr.(*net.UDPAddr); ok {
		from = a.AddrPort()
	}
	return m.Buffers[0][:m.N], from, nil
}

// writer returns a function that sends datagrams to to, or on a connected
// socket, if to is not valid, to its peer.
func (b *batch) writer(to netip.AddrPort) func([][]byte) error {
	var addr net.Addr
	if to.IsValid() {
		// An IPv4 address goes as AF_INET, which Linux also takes on a
		// dual-stack socket.
		addr = net.UDPAddrFromAddrPort(to)
	}
	var ms []ipv4.Message
	return func(bufs [][]byte) error {
		for len(ms) < len(bufs) {
			ms = append(ms, ipv4.Message{Buffers: make([][]byte, 1), Addr: addr})
		}
		for i, p := range bufs {
			ms[i].Buffers[0] = p
		}
		for sent := 0; sent < len(bufs); {
			n, err := b.pc.WriteBatch(ms[sent:len(bufs)], 0)
			if err != nil {
				return err
			}
			sent += n
		}
		return nil
	}
}
