// Package proxy carries TCP connections and UDP associations over tsudoku
// sessions: the client side takes SOCKS5 and HTTP CONNECT, the server side
// dials the targets. See docs/protocol.md, "Proxy".
package proxy

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strconv"
)

// Addresses use the SOCKS5 encoding: atyp(1) | host | port(2, big endian),
// where atyp 1 is IPv4 (4 bytes), 3 a domain name (length byte, name) and
// 4 IPv6 (16 bytes). A stream's open frame carries one; every datagram
// starts with one, so a SOCKS5 UDP packet minus its first 3 bytes is
// already a tsudoku datagram.
const (
	atypIPv4   = 1
	atypDomain = 3
	atypIPv6   = 4

	maxAddr = 1 + 16 + 2 // longest IP address
)

var errAddr = errors.New("proxy: bad address")

// addr is a target: ip is set unless it is named by host.
type addr struct {
	ip   netip.Addr
	host string
	port uint16
}

func parseHostPort(s string) (addr, error) {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return addr{}, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || len(host) > 255 {
		return addr{}, errAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return addr{host: host, port: uint16(p)}, nil
	}
	return addr{ip: ip.Unmap(), port: uint16(p)}, nil
}

func (a addr) String() string {
	if a.ip.IsValid() {
		return netip.AddrPortFrom(a.ip, a.port).String()
	}
	return net.JoinHostPort(a.host, strconv.Itoa(int(a.port)))
}

func appendAddr(b []byte, a addr) []byte {
	switch {
	case a.ip.Is4():
		b = append(b, atypIPv4)
		b = append(b, a.ip.AsSlice()...)
	case a.ip.IsValid():
		b = append(b, atypIPv6)
		b = append(b, a.ip.AsSlice()...)
	default:
		b = append(b, atypDomain, byte(len(a.host)))
		b = append(b, a.host...)
	}
	return binary.BigEndian.AppendUint16(b, a.port)
}

// addrSize returns the encoded size of the address starting with b[:2],
// or 0 if the type is unknown.
func addrSize(b []byte) int {
	switch b[0] {
	case atypIPv4:
		return 1 + 4 + 2
	case atypIPv6:
		return 1 + 16 + 2
	case atypDomain:
		return 2 + int(b[1]) + 2
	}
	return 0
}

// parseAddr splits the address off the front of b.
func parseAddr(b []byte) (a addr, rest []byte, err error) {
	if len(b) < 2 {
		return a, nil, errAddr
	}
	n := addrSize(b)
	if n == 0 || len(b) < n || b[0] == atypDomain && b[1] == 0 {
		return a, nil, errAddr
	}
	if b[0] == atypDomain {
		a.host = string(b[2 : n-2])
	} else {
		a.ip, _ = netip.AddrFromSlice(b[1 : n-2])
		a.ip = a.ip.Unmap()
	}
	a.port = binary.BigEndian.Uint16(b[n-2:])
	return a, b[n:], nil
}
