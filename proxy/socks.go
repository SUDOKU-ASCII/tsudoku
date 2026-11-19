package proxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/mux"
)

// Socks is a SOCKS5 server that a server reaches every target through,
// such as a sing-box socks inbound that routes them on. Names are passed
// on unresolved, so the SOCKS5 server routes by name; UDP goes through it
// too, by UDP ASSOCIATE.
type Socks struct {
	addr string
	auth []byte // the username/password request (RFC 1929), or nil
}

// ParseOutbound returns the outbound named by s: nil for "direct" or "",
// or a Socks for socks5://[user:pass@]host:port.
func ParseOutbound(s string) (*Socks, error) {
	if s == "" || s == "direct" {
		return nil, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "socks5" || u.Port() == "" || u.Path != "" || u.RawQuery != "" {
		return nil, errors.New(`outbound: "direct" or socks5://[user:pass@]host:port`)
	}
	o := &Socks{addr: u.Host}
	if u.User != nil {
		name := u.User.Username()
		pass, _ := u.User.Password()
		if len(name) == 0 || len(name) > 255 || len(pass) > 255 {
			return nil, errors.New("outbound: a username of 1 to 255 bytes, a password of up to 255")
		}
		o.auth = append(append(append([]byte{1, byte(len(name))}, name...), byte(len(pass))), pass...)
	}
	return o, nil
}

func (o *Socks) String() string { return "socks5://" + o.addr }

var socksErrors = [...]string{1: "general failure", 2: "not allowed", 3: "network unreachable", 4: "host unreachable",
	5: "connection refused", 6: "TTL expired", 7: "command not supported", 8: "address type not supported"}

// open connects to the SOCKS5 server and sends the request cmd for the
// encoded address a, all in one write. It returns the connection and the
// address the server bound.
func (o *Socks) open(cmd byte, a []byte) (net.Conn, addr, error) {
	c, err := net.DialTimeout("tcp", o.addr, dialTimeout)
	if err != nil {
		return nil, addr{}, err
	}
	c.SetDeadline(time.Now().Add(dialTimeout))
	b := make([]byte, 0, 3+len(o.auth)+3+len(a))
	if o.auth == nil {
		b = append(b, 5, 1, 0)
	} else {
		b = append(append(b, 5, 1, 2), o.auth...)
	}
	b = append(append(b, 5, cmd, 0), a...)
	bound, err := o.reply(c, b)
	if err != nil {
		c.Close()
		return nil, addr{}, fmt.Errorf("%v: %w", o, err)
	}
	c.SetDeadline(time.Time{})
	return c, bound, nil
}

// reply writes the requests b to c and reads the replies.
func (o *Socks) reply(c net.Conn, b []byte) (addr, error) {
	if _, err := c.Write(b); err != nil {
		return addr{}, err
	}
	var r [3 + 2 + 255 + 2]byte
	if _, err := io.ReadFull(c, r[:2]); err != nil {
		return addr{}, err
	}
	if r[0] != 5 || r[1] != b[2] {
		return addr{}, errors.New("authentication refused")
	}
	if o.auth != nil {
		if _, err := io.ReadFull(c, r[:2]); err != nil {
			return addr{}, err
		}
		if r[1] != 0 {
			return addr{}, errors.New("wrong username or password")
		}
	}
	if _, err := io.ReadFull(c, r[:3]); err != nil {
		return addr{}, err
	}
	if r[1] != 0 {
		if int(r[1]) < len(socksErrors) {
			return addr{}, errors.New(socksErrors[r[1]])
		}
		return addr{}, fmt.Errorf("error %d", r[1])
	}
	p, err := readAddr(c, r[3:])
	if err != nil {
		return addr{}, err
	}
	bound, _, err := parseAddr(p)
	return bound, err
}

// dial connects to the encoded address a.
func (o *Socks) dial(a []byte) (net.Conn, error) {
	c, _, err := o.open(1, a)
	return c, err
}

// associate opens a UDP association, which ends when the SOCKS5 server
// closes its TCP connection.
func (o *Socks) associate() (*socksDatagrams, error) {
	c, relay, err := o.open(3, []byte{atypIPv4, 0, 0, 0, 0, 0, 0})
	if err != nil {
		return nil, err
	}
	ip := relay.ip
	if !ip.IsValid() || ip.IsUnspecified() { // the server's own address
		ip = c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	}
	u, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, relay.port)))
	if err != nil {
		c.Close()
		return nil, err
	}
	d := &socksDatagrams{UDPConn: u, ctrl: c}
	go func() {
		io.Copy(io.Discard, c)
		d.Close()
	}()
	return d, nil
}

// socksDatagrams is a UDP association through a SOCKS5 server: its
// datagrams are tsudoku's after RSV(2) and FRAG(1).
type socksDatagrams struct {
	*net.UDPConn
	ctrl net.Conn
	rbuf [3 + 2 + 255 + 2 + mux.MaxDatagram]byte
	wbuf [3 + 2 + 255 + 2 + mux.MaxDatagram]byte
}

func (d *socksDatagrams) ReadDatagram() ([]byte, error) {
	for {
		n, err := d.Read(d.rbuf[:])
		if err != nil {
			return nil, err
		}
		if n > 3 && d.rbuf[0] == 0 && d.rbuf[1] == 0 && d.rbuf[2] == 0 { // not a fragment
			return d.rbuf[3:n], nil
		}
	}
}

// WriteDatagram drops what it cannot send, as UDP does.
func (d *socksDatagrams) WriteDatagram(p []byte) error {
	if 3+len(p) > len(d.wbuf) {
		return nil
	}
	n := copy(d.wbuf[3:], p)
	d.Write(d.wbuf[:3+n])
	return nil
}

func (d *socksDatagrams) Close() error {
	d.ctrl.Close()
	return d.UDPConn.Close()
}
