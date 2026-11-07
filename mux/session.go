package mux

import (
	"bufio"
	"encoding/binary"
	"io"
	mrand "math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	initialWindow = 256 << 10 // per-stream receive window at open
	maxWindow     = 16 << 20  // ceiling for window auto-tuning
	queueLimit    = 32 << 10  // bulk bytes queued before writers wait
	acceptBacklog = 256
	dgramBacklog  = 128
	pingMin       = 10 * time.Second // pings fall at random in [min, 2*min)
	idleTimeout   = 6 * pingMin      // silence after which the peer is gone
)

// Session multiplexes streams over one connection. Only the client opens
// streams; client stream ids are odd, even ids are reserved for streams the
// server may open in a later version.
type Session struct {
	conn   io.ReadWriteCloser
	client bool

	mu      sync.Mutex
	streams map[uint32]*Stream
	nextID  uint32
	err     error
	done    chan struct{}
	accepts chan *Stream

	wmu      sync.Mutex
	wcond    sync.Cond
	wbuf     []byte // frames waiting to be written
	spare    []byte // the other half of the double buffer
	flushing bool

	rtt      atomic.Int64 // smoothed round-trip time, ns
	lastRecv atomic.Int64 // unix ns of the last frame received
}

func Client(conn io.ReadWriteCloser) *Session { return newSession(conn, true) }
func Server(conn io.ReadWriteCloser) *Session { return newSession(conn, false) }

func newSession(conn io.ReadWriteCloser, client bool) *Session {
	s := &Session{
		conn:    conn,
		client:  client,
		streams: make(map[uint32]*Stream),
		nextID:  1,
		done:    make(chan struct{}),
	}
	if !client {
		s.accepts = make(chan *Stream, acceptBacklog)
	}
	s.wcond.L = &s.wmu
	s.lastRecv.Store(time.Now().UnixNano())
	go s.readLoop()
	go s.keepalive()
	return s
}

// Open opens a stream of the given kind to addr. It does not wait for the
// peer: data written right away travels with the open frame.
func (s *Session) Open(kind byte, addr []byte) (*Stream, error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return nil, s.err
	}
	id := s.nextID
	s.nextID += 2
	st := newStream(s, id, kind, nil)
	s.streams[id] = st
	s.mu.Unlock()
	payload := append([]byte{kind}, addr...)
	if err := s.send(frameOpen, id, payload); err != nil {
		return nil, err
	}
	return st, nil
}

// Accept returns the next stream the client opened.
func (s *Session) Accept() (*Stream, error) {
	select {
	case st := <-s.accepts:
		return st, nil
	case <-s.done:
		return nil, s.err
	}
}

// NumStreams reports how many streams are open.
func (s *Session) NumStreams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams)
}

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Close() error {
	s.fail(ErrClosed)
	return nil
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return
	}
	s.err = err
	close(s.done)
	s.mu.Unlock()
	s.conn.Close()
	s.wmu.Lock()
	s.wcond.Broadcast()
	s.wmu.Unlock()
}

func (s *Session) remove(id uint32) {
	s.mu.Lock()
	delete(s.streams, id)
	s.mu.Unlock()
}

// send queues one frame and writes the queue unless a write is already
// in progress. Data frames wait while the queue is over its limit; control
// frames never wait, so flow control cannot deadlock, and datagrams are
// dropped instead of delayed.
func (s *Session) send(typ byte, id uint32, payload []byte) error {
	s.wmu.Lock()
	for typ == frameData && len(s.wbuf) >= queueLimit && s.loadErr() == nil {
		s.wcond.Wait()
	}
	if typ == frameDgram && len(s.wbuf) >= queueLimit {
		s.wmu.Unlock()
		return nil
	}
	return s.enqueue(typ, id, payload, false)
}

// enqueue appends a frame with wmu held and releases wmu. Unless another
// goroutine is already writing, it then writes everything queued, its own
// frame and any that arrive meanwhile, so one write carries many frames.
// The read loop passes async: it must never block on a write itself, or two
// peers that both fill their send buffers would stop reading each other.
func (s *Session) enqueue(typ byte, id uint32, payload []byte, async bool) error {
	if err := s.loadErr(); err != nil {
		s.wmu.Unlock()
		return err
	}
	n := len(s.wbuf)
	s.wbuf = append(s.wbuf, make([]byte, headerSize)...)
	putHeader(s.wbuf[n:], typ, id, len(payload))
	s.wbuf = append(s.wbuf, payload...)
	if s.flushing {
		s.wmu.Unlock()
		return nil
	}
	s.flushing = true
	if async {
		s.wmu.Unlock()
		go func() {
			s.wmu.Lock()
			s.flush()
		}()
		return nil
	}
	return s.flush()
}

// flush writes the queue until it is empty; called and returns with wmu
// held and released respectively.
func (s *Session) flush() error {
	var err error
	for len(s.wbuf) > 0 && err == nil {
		buf := s.wbuf
		s.wbuf = s.spare[:0]
		s.wcond.Broadcast()
		s.wmu.Unlock()
		_, err = s.conn.Write(buf)
		s.wmu.Lock()
		s.spare = buf[:0]
	}
	s.flushing = false
	s.wmu.Unlock()
	if err != nil {
		s.fail(err)
	}
	return err
}

// control queues a frame from the read loop.
func (s *Session) control(typ byte, id uint32, payload []byte) {
	s.wmu.Lock()
	s.enqueue(typ, id, payload, true)
}

func (s *Session) loadErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Session) readLoop() {
	r := bufio.NewReaderSize(s.conn, 2*maxPayload)
	for {
		h, err := r.Peek(headerSize)
		if err != nil {
			s.fail(err)
			return
		}
		typ, id, n := h[0], binary.BigEndian.Uint32(h[1:]), int(binary.BigEndian.Uint16(h[5:]))
		if n > maxPayload {
			s.fail(errProtocol)
			return
		}
		r.Discard(headerSize)
		p, err := r.Peek(n)
		if err != nil {
			s.fail(err)
			return
		}
		s.lastRecv.Store(time.Now().UnixNano())
		if err := s.handle(typ, id, p); err != nil {
			s.fail(err)
			return
		}
		r.Discard(n)
	}
}

// handle processes one frame; p is only valid during the call.
func (s *Session) handle(typ byte, id uint32, p []byte) error {
	switch typ {
	case framePing:
		s.control(framePong, 0, p)
		return nil
	case framePong:
		if len(p) == 8 {
			s.sampleRTT(time.Duration(time.Now().UnixNano() - int64(binary.BigEndian.Uint64(p))))
		}
		return nil
	case frameOpen:
		if s.client || id&1 == 0 || len(p) == 0 {
			return errProtocol
		}
		s.mu.Lock()
		if s.streams[id] != nil {
			s.mu.Unlock()
			return errProtocol
		}
		st := newStream(s, id, p[0], append([]byte(nil), p[1:]...))
		s.streams[id] = st
		s.mu.Unlock()
		select {
		case s.accepts <- st:
		default:
			st.refuse() // backlog full: refuse rather than stall the session
		}
		return nil
	}
	if typ >= 0x80 {
		return nil // unknown extension
	}
	if typ > framePong {
		return errProtocol
	}
	s.mu.Lock()
	st := s.streams[id]
	s.mu.Unlock()
	if st == nil {
		return nil // frames racing a close or reset
	}
	switch typ {
	case frameData:
		return st.receive(p)
	case frameFin:
		st.receiveFin()
	case frameReset:
		st.abort()
	case frameWindow:
		if len(p) != 4 {
			return errProtocol
		}
		st.addCredit(int(binary.BigEndian.Uint32(p)))
	case frameDgram:
		st.receiveDgram(p)
	}
	return nil
}

func (s *Session) sampleRTT(d time.Duration) {
	if old := s.rtt.Load(); old != 0 {
		d = (7*time.Duration(old) + d) / 8
	}
	s.rtt.Store(int64(d))
}

// keepalive pings at random intervals; pongs measure the round-trip time
// that window tuning needs. A silent peer ends the session.
func (s *Session) keepalive() {
	for wait := time.Duration(0); ; wait = pingMin + mrand.N(pingMin) {
		select {
		case <-time.After(wait):
		case <-s.done:
			return
		}
		if time.Since(time.Unix(0, s.lastRecv.Load())) > idleTimeout {
			s.fail(ErrClosed)
			return
		}
		ts := binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixNano()))
		if s.send(framePing, 0, ts) != nil {
			return
		}
	}
}

// addr returns an address of the underlying connection, if it has one.
func (s *Session) addr(remote bool) net.Addr {
	c, ok := s.conn.(net.Conn)
	switch {
	case !ok:
		return nil
	case remote:
		return c.RemoteAddr()
	}
	return c.LocalAddr()
}

var _ net.Conn = (*Stream)(nil)
