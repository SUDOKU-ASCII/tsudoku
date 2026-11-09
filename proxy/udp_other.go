//go:build !linux

package proxy

import (
	"net"
	"net/netip"

	"github.com/SUDOKU-ASCII/tsudoku/session"
)

// batch reads and writes the datagrams of a UDP socket, one per system call
// (udp_linux.go batches them). Reads are for one goroutine.
type batch struct {
	c   *net.UDPConn
	buf [session.MaxPacket + 1]byte
}

func newBatch(c *net.UDPConn) *batch { return &batch{c: c} }

// read returns the next datagram, valid until the next call, and its
// source.
func (b *batch) read() ([]byte, netip.AddrPort, error) {
	n, from, err := b.c.ReadFromUDPAddrPort(b.buf[:])
	return b.buf[:n], from, err
}

// writer returns a function that sends datagrams to to, or on a connected
// socket, if to is not valid, to its peer.
func (b *batch) writer(to netip.AddrPort) func([][]byte) error {
	return func(bufs [][]byte) error {
		for _, p := range bufs {
			var err error
			if to.IsValid() {
				_, err = b.c.WriteToUDPAddrPort(p, to)
			} else {
				_, err = b.c.Write(p)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
}
