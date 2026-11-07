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
	batchSize     = 64 << 10  // bytes the writer gathers per write
	dgramQueue    = 64 << 10  // urgent bytes beyond which datagrams drop
	maxUrgent     = 1 << 20   // urgent bytes beyond which the peer is abusive
	acceptBacklog = 256
	dgramBacklog  = 128
	pingMin       = 10 * time.Second // pings fall at random in [min, 2*min)
	idleTimeout   = 6 * pingMin      // silence after which the peer is gone
)

// Session multiplexes streams over one connection. Only the client opens
// streams; client stream ids are odd, even ids are reserved for streams the
// server may open in a later version.
//
// One writer goroutine owns the connection's write side. Each write takes
// the urgent frames (control frames and datagrams) first, then data frames
// from the streams that have data and credit, one frame per stream in
// turn. So a bulk stream delays others by at most one batch, and the read
// loop never blocks on a write.
type Session struct {
	conn   io.ReadWriteCloser
	client bool

	mu      sync.Mutex
	streams map[uint32]*Stream
	nextID  uint32
	err     error
	done    chan struct{}
	accepts chan *Stream

	wmu    sync.Mutex
	urgent []byte  // control frames and datagrams, sent first
	head   *Stream // streams with data and credit, served in turn,
	tail   *Stream // linked through Stream.next
	wake   chan struct{}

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
		wake:    make(chan struct{}, 1),
	}
	if !client {
		s.accepts = make(chan *Stream, acceptBacklog)
	}
	s.lastRecv.Store(time.Now().UnixNano())
	go s.readLoop()
	go s.writeLoop()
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
	s.control(frameOpen, id, []byte{kind}, addr)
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
}

// Err returns why the session ended, nil while it has not.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Session) remove(id uint32) {
	s.mu.Lock()
	delete(s.streams, id)
	s.mu.Unlock()
}

// control queues an urgent frame whose payload is a | b. It never blocks,
// so the read loop may call it.
func (s *Session) control(typ byte, id uint32, a, b []byte) {
	s.wmu.Lock()
	s.urgent = appendFrame(s.urgent, typ, id, a, b)
	abusive := len(s.urgent) > maxUrgent
	s.wmu.Unlock()
	if abusive { // the peer makes us answer faster than it reads
		s.fail(errProtocol)
	}
	notify(s.wake)
}

// datagram queues a datagram frame, or drops it, as UDP would, when the
// urgent queue is already long.
func (s *Session) datagram(id uint32, p []byte) {
	s.wmu.Lock()
	if len(s.urgent) < dgramQueue {
		s.urgent = appendFrame(s.urgent, frameDgram, id, p, nil)
	}
	s.wmu.Unlock()
	notify(s.wake)
}

// schedule puts st in line for the writer unless it is already there.
func (s *Session) schedule(st *Stream) {
	s.wmu.Lock()
	if !st.queued {
		st.queued = true
		s.push(st)
	}
	s.wmu.Unlock()
	notify(s.wake)
}

func (s *Session) push(st *Stream) {
	if s.tail == nil {
		s.head = st
	} else {
		s.tail.next = st
	}
	s.tail = st
}

func (s *Session) pop() *Stream {
	st := s.head
	if s.head = st.next; s.head == nil {
		s.tail = nil
	}
	st.next = nil
	return st
}

func appendFrame(b []byte, typ byte, id uint32, p, q []byte) []byte {
	b = append(b, typ)
	b = binary.BigEndian.AppendUint32(b, id)
	b = binary.BigEndian.AppendUint16(b, uint16(len(p)+len(q)))
	return append(append(b, p...), q...)
}

func (s *Session) writeLoop() {
	var buf []byte
	for {
		select {
		case <-s.wake:
		case <-s.done:
			return
		}
		for buf = s.batch(buf[:0]); len(buf) > 0; buf = s.batch(buf[:0]) {
			if _, err := s.conn.Write(buf); err != nil {
				s.fail(err)
				return
			}
		}
		if cap(buf) > 4*batchSize { // a burst of control frames: let it go
			buf = nil
		}
	}
}

// batch appends the next write to b: all urgent frames, then up to
// batchSize bytes of data frames from the ready streams in turn. Data
// always gets its share, however busy the urgent queue is.
func (s *Session) batch(b []byte) []byte {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	b = append(b, s.urgent...)
	s.urgent = s.urgent[:0]
	for end := len(b) + batchSize; len(b) < end && s.head != nil; {
		st := s.pop()
		var more bool
		b, more = st.take(b)
		if st.queued = more; more {
			s.push(st)
		}
	}
	return b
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
		s.control(framePong, 0, p, nil)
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

// keepalive pings at random intervals, the first one included, so that
// nothing on the wire is timed by the session start. Pongs measure the
// round-trip time that window tuning needs. A silent peer ends the session.
func (s *Session) keepalive() {
	for {
		select {
		case <-time.After(pingMin + mrand.N(pingMin)):
		case <-s.done:
			return
		}
		if time.Since(time.Unix(0, s.lastRecv.Load())) > idleTimeout {
			s.fail(ErrClosed)
			return
		}
		s.control(framePing, 0, binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixNano())), nil)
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
