package session

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/sudoku"
)

// Handshake (docs/protocol.md, "Handshake"). Both messages travel ASCII
// encoded; the tables are derived from the server public key S.
//
//	client hello: E | head | body | tag
//	  head = uid(8) | len(body)(2)        masked with k_es
//	  body = time(8) | extensions          masked with k_es,ss
//	server hello: F | head | body | tag
//	  head = len(body)(2), body = extensions, both masked with k_ee,se
//
// Extensions are type(1) | len(1) | value records; type 0 is padding and
// unknown types are ignored. The client sends its hello together with its
// first data and never waits for the server hello (0-RTT).

const (
	maxBody  = 1024
	maxSkew  = 2 * time.Minute
	readSize = 4096
)

var errAuth = errors.New("session: handshake failed")

func asciiTables(serverKey []byte) (up, down *sudoku.ASCII) {
	return sudoku.NewASCII(serverKey, "tsudoku ascii up"), sudoku.NewASCII(serverKey, "tsudoku ascii down")
}

// extensions returns an extension block holding only random padding.
func extensions(prefix int) []byte {
	var n [1]byte
	rand.Read(n[:])
	b := make([]byte, prefix+2+int(n[0]))
	b[prefix] = 0 // padding
	b[prefix+1] = n[0]
	return b
}

// asciiReader decodes the plaintext of one ASCII message and keeps the raw
// bytes read past it, which already belong to the packed stream.
type asciiReader struct {
	r   io.Reader
	d   *sudoku.ASCIIDecoder
	raw []byte
	buf []byte
}

func (a *asciiReader) full(dst []byte) error {
	for got := 0; got < len(dst); {
		if len(a.raw) == 0 {
			if a.buf == nil {
				a.buf = make([]byte, readSize)
			}
			n, err := a.r.Read(a.buf)
			if n == 0 {
				if err == nil || err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return err
			}
			a.raw = a.buf[:n]
		}
		n, used, err := a.d.Decode(dst[got:], a.raw)
		if err != nil {
			return err
		}
		got += n
		a.raw = a.raw[used:]
	}
	return nil
}

func (a *asciiReader) rest() []byte {
	if len(a.raw) == 0 {
		return nil
	}
	return append([]byte(nil), a.raw...)
}

// Client opens sessions to one server as one user. It is safe for
// concurrent use.
type Client struct {
	server   *ecdh.PublicKey
	priv     *ecdh.PrivateKey
	uid      UID
	ss       []byte
	up, down *sudoku.ASCII
	rate     float64
}

// NewClient takes the encoded server public key and user private key.
func NewClient(serverKey, privateKey string, paddingRate float64) (*Client, error) {
	s, err := parsePublic(serverKey)
	if err != nil {
		return nil, err
	}
	p, err := parsePrivate(privateKey)
	if err != nil {
		return nil, err
	}
	ss, err := p.ECDH(s)
	if err != nil {
		return nil, err
	}
	up, down := asciiTables(s.Bytes())
	return &Client{server: s, priv: p, uid: uidOf(p), ss: ss, up: up, down: down, rate: paddingRate}, nil
}

// Handshake starts a session on conn without blocking. The hello travels
// with the first Write, so the client speaks first: the server stays silent
// until then. The server hello is verified by the first Read.
func (c *Client) Handshake(conn net.Conn) (*Conn, error) {
	e, _ := ecdh.X25519().GenerateKey(rand.Reader)
	t := newTranscript(c.server.Bytes())
	es, err := e.ECDH(c.server)
	if err != nil {
		return nil, err
	}
	msg := e.PublicKey().Bytes()
	t.absorb(msg)
	k := t.mix(es)

	body := extensions(8)
	binary.BigEndian.PutUint64(body, uint64(time.Now().UnixMilli()))
	head := binary.BigEndian.AppendUint16(c.uid[:], uint16(len(body)))
	xor(k, "head", head)
	t.absorb(head)
	k = t.mix(c.ss)
	xor(k, "body", body)
	tag := t.tag(k, body)
	t.absorb(append(body, tag...))
	msg = append(append(append(msg, head...), body...), tag...)

	sc := newConn(conn, sudoku.NewPackedEncoder(t.key("c2s"), c.rate))
	sc.out = c.up.NewEncoder(c.rate).Append(sc.out, msg)
	sc.hello = func() error {
		r := asciiReader{r: conn, d: c.down.NewDecoder()}
		m := make([]byte, 34)
		if err := r.full(m); err != nil {
			return err
		}
		f, err := ecdh.X25519().NewPublicKey(m[:32])
		if err != nil {
			return errAuth
		}
		t.absorb(m[:32])
		ee, err1 := e.ECDH(f)
		se, err2 := c.priv.ECDH(f)
		if err1 != nil || err2 != nil {
			return errAuth
		}
		t.mix(ee)
		k := t.mix(se)
		t.absorb(m[32:])
		xor(k, "head", m[32:])
		n := int(binary.BigEndian.Uint16(m[32:]))
		if n > maxBody {
			return errAuth
		}
		body := make([]byte, n+tagSize)
		if err := r.full(body); err != nil {
			return err
		}
		if !hmac.Equal(t.tag(k, body[:n]), body[n:]) {
			return errAuth
		}
		t.absorb(body)
		sc.dec = sudoku.NewPackedDecoder(t.key("s2c"))
		sc.in = r.rest()
		return nil
	}
	return sc, nil
}

type user struct {
	uid UID
	pub *ecdh.PublicKey
	ss  []byte // static-static secret, fixed per user
}

// Server accepts sessions for a set of users. It is safe for concurrent
// use.
type Server struct {
	priv     *ecdh.PrivateKey
	users    map[UID]*user
	up, down *sudoku.ASCII
	rate     float64
	seen     replayCache
}

// NewServer takes the encoded server private key and user credentials.
func NewServer(privateKey string, credentials []string, paddingRate float64) (*Server, error) {
	p, err := parsePrivate(privateKey)
	if err != nil {
		return nil, err
	}
	s := &Server{priv: p, users: make(map[UID]*user), rate: paddingRate}
	s.up, s.down = asciiTables(p.PublicKey().Bytes())
	for _, cred := range credentials {
		uid, pub, err := parseCredential(cred)
		if err != nil {
			return nil, err
		}
		ss, err := p.ECDH(pub)
		if err != nil {
			return nil, err
		}
		s.users[uid] = &user{uid: uid, pub: pub, ss: ss}
	}
	return s, nil
}

// Handshake reads and verifies a client hello, answers it, and returns the
// session and the user's UID. On error nothing has been written to conn;
// callers should then treat conn as a probe and never answer it.
func (s *Server) Handshake(conn net.Conn) (*Conn, UID, error) {
	r := asciiReader{r: conn, d: s.up.NewDecoder()}
	m := make([]byte, 42)
	if err := r.full(m); err != nil {
		return nil, UID{}, err
	}
	e, err := ecdh.X25519().NewPublicKey(m[:32])
	if err != nil {
		return nil, UID{}, errAuth
	}
	es, err := s.priv.ECDH(e)
	if err != nil {
		return nil, UID{}, errAuth
	}
	t := newTranscript(s.priv.PublicKey().Bytes())
	t.absorb(m[:32])
	k := t.mix(es)
	head := m[32:]
	t.absorb(head)
	xor(k, "head", head)
	u := s.users[UID(head[:8])]
	n := int(binary.BigEndian.Uint16(head[8:]))
	if u == nil || n < 8 || n > maxBody {
		return nil, UID{}, errAuth
	}
	k = t.mix(u.ss)
	body := make([]byte, n+tagSize)
	if err := r.full(body); err != nil {
		return nil, UID{}, err
	}
	if !hmac.Equal(t.tag(k, body[:n]), body[n:]) {
		return nil, UID{}, errAuth
	}
	t.absorb(body)
	xor(k, "body", body[:n])
	sent := time.UnixMilli(int64(binary.BigEndian.Uint64(body)))
	if d := time.Since(sent); d > maxSkew || d < -maxSkew || s.seen.replayed(m[:16]) {
		return nil, UID{}, errAuth
	}
	sc := newConn(conn, nil)
	sc.dec = sudoku.NewPackedDecoder(t.key("c2s"))
	sc.in = r.rest()

	f, _ := ecdh.X25519().GenerateKey(rand.Reader)
	ee, _ := f.ECDH(e) // e passed es, so it is not low order
	se, err := f.ECDH(u.pub)
	if err != nil {
		return nil, UID{}, errAuth
	}
	msg := f.PublicKey().Bytes()
	t.absorb(msg)
	t.mix(ee)
	k = t.mix(se)
	reply := extensions(0)
	head = binary.BigEndian.AppendUint16(nil, uint16(len(reply)))
	xor(k, "head", head)
	t.absorb(head)
	xor(k, "body", reply)
	tag := t.tag(k, reply)
	t.absorb(append(reply, tag...))
	msg = append(append(append(msg, head...), reply...), tag...)
	if _, err := conn.Write(s.down.NewEncoder(s.rate).Append(nil, msg)); err != nil {
		return nil, UID{}, err
	}
	sc.enc = sudoku.NewPackedEncoder(t.key("s2c"), s.rate)
	return sc, u.uid, nil
}

// replayCache remembers client ephemeral keys for as long as their hello
// could still pass the time check, in two generations of 2*maxSkew each.
type replayCache struct {
	mu        sync.Mutex
	cur, prev map[[16]byte]struct{}
	rotated   time.Time
}

func (c *replayCache) replayed(key []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); now.Sub(c.rotated) > 2*maxSkew {
		c.prev, c.cur, c.rotated = c.cur, make(map[[16]byte]struct{}), now
	}
	k := [16]byte(key)
	if _, ok := c.prev[k]; ok {
		return true
	}
	if _, ok := c.cur[k]; ok {
		return true
	}
	c.cur[k] = struct{}{}
	return false
}
