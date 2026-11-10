// Package logs writes the log to standard error, a line an event, the
// subject first and set off by " › ", the parts of a line by " · ":
//
//	2026-11-07 15:04:05  INFO   server listening on [::]:443 · tcp+udp · 2 users · fallback https://www.example.com
//	2026-11-07 15:04:09  DEBUG  alice › 203.0.113.9:40112 · tcp example.com:443
//	2026-11-07 15:04:09  DEBUG  127.0.0.1:53122 › tcp github.com:443 → proxy
//
// On a terminal, unless NO_COLOR is set, the time is dimmed, the level
// colored, the subject bold and a route (→ direct, proxy or reject)
// colored by where it goes.
//
// A line below the level set costs a comparison, plus whatever its
// arguments cost to make: calls whose arguments allocate, as on every
// connection, are guarded with On.
//
// Subscribers, such as the API's log stream, receive the lines of their
// own level, which may be below the level written.
package logs

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Level int32

const (
	Error Level = iota // something is broken that the operator has to mend
	Warn               // something failed, and is retried or done without
	Info               // what happens rarely: start, users, lists, the server lost and found
	Debug              // every session, connection and probe
)

var names = [...]string{"error", "warn", "info", "debug"}

var (
	level atomic.Int32 // written to out
	want  atomic.Int32 // made: the level written, or a subscriber's below it
	color = terminal()

	subMu sync.Mutex
	subs  = map[chan<- Entry]Level{}
	nsubs atomic.Int32

	mu  sync.Mutex // serializes writes to out
	out io.Writer  = os.Stderr

	bufs = sync.Pool{New: func() any { return new([]byte) }}
)

// ANSI escapes.
const (
	reset = "\x1b[0m"
	bold  = "\x1b[1m"
	dim   = "\x1b[2m"
)

var (
	labels = [...]string{"ERROR", "WARN", "INFO", "DEBUG"}
	hues   = [...]string{"\x1b[1;31m", "\x1b[1;33m", "\x1b[1;36m", "\x1b[2;37m"}
	routes = map[string]string{"direct": "\x1b[32m", "proxy": "\x1b[34m", "reject": "\x1b[31m"}
	sub    = []byte(" › ")
	arrow  = []byte(" → ")
)

// terminal reports whether standard error takes color: a terminal, unless
// NO_COLOR is set, the terminal is dumb, or a Windows console other than
// Windows Terminal, which may not take escapes.
func terminal() bool {
	fi, err := os.Stderr.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0 &&
		os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" &&
		(runtime.GOOS != "windows" || os.Getenv("WT_SESSION") != "")
}

func init() { level.Store(int32(Info)); want.Store(int32(Info)) }

func (l Level) String() string { return names[l] }

// Set sets the level written by name, "" leaving it as it is.
func Set(name string) error {
	if name == "" {
		return nil
	}
	i := slices.Index(names[:], name)
	if i < 0 {
		return fmt.Errorf("log: %q is not error, warn, info or debug", name)
	}
	subMu.Lock()
	level.Store(int32(i))
	update()
	subMu.Unlock()
	return nil
}

// Get returns the level written.
func Get() Level { return Level(level.Load()) }

// An Entry is a line of the log as a subscriber receives it, uncolored.
type Entry struct {
	Time    time.Time
	Level   Level
	Message string
}

// Subscribe returns the lines of level l and above from now on, until
// cancel is called. Lines a slow subscriber has no room for are dropped.
func Subscribe(l Level) (lines <-chan Entry, cancel func()) {
	c := make(chan Entry, 256)
	subMu.Lock()
	subs[c] = l
	update()
	subMu.Unlock()
	return c, func() {
		subMu.Lock()
		delete(subs, c)
		update()
		subMu.Unlock()
	}
}

// update sets want; subMu is held.
func update() {
	nsubs.Store(int32(len(subs)))
	w := Level(level.Load())
	for _, l := range subs {
		w = max(w, l)
	}
	want.Store(int32(w))
}

// On reports whether lines of level l are made: written or subscribed to.
func (l Level) On() bool { return int32(l) <= want.Load() }

func (l Level) Printf(format string, a ...any) {
	if l.On() {
		l.printf(format, a...)
	}
}

func (l Level) printf(format string, a ...any) {
	now := time.Now()
	if int32(l) > level.Load() || nsubs.Load() > 0 {
		l.publish(now, fmt.Sprintf(format, a...))
		if int32(l) > level.Load() {
			return
		}
	}
	p := bufs.Get().(*[]byte)
	b := stamp((*p)[:0], now)
	pad := "       "[len(labels[l]):]
	if color {
		b = append(append(append(append(b, reset...), hues[l]...), labels[l]...), reset...)
		b = append(b, pad...)
		q := bufs.Get().(*[]byte)
		m := fmt.Appendf((*q)[:0], format, a...)
		b = paint(b, m)
		*q = m
		bufs.Put(q)
	} else {
		b = fmt.Appendf(append(append(b, labels[l]...), pad...), format, a...)
	}
	if b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	mu.Lock()
	out.Write(b)
	mu.Unlock()
	if cap(b) <= 64<<10 { // as the log package, not to keep a huge one
		*p = b
		bufs.Put(p)
	}
}

func (l Level) publish(t time.Time, m string) {
	e := Entry{t, l, strings.TrimSuffix(m, "\n")}
	subMu.Lock()
	for c, sl := range subs {
		if l <= sl {
			select {
			case c <- e:
			default:
			}
		}
	}
	subMu.Unlock()
}

// stamp appends "2006-01-02 15:04:05  ", dimmed on a terminal.
func stamp(b []byte, t time.Time) []byte {
	if color {
		b = append(b, dim...)
	}
	y, mo, d := t.Date()
	h, mi, s := t.Clock()
	b = digits(b, y, 4)
	b = digits(append(b, '-'), int(mo), 2)
	b = digits(append(b, '-'), d, 2)
	b = digits(append(b, ' '), h, 2)
	b = digits(append(b, ':'), mi, 2)
	b = digits(append(b, ':'), s, 2)
	return append(b, "  "...)
}

var pow10 = [...]int{1, 10, 100, 1000}

// digits appends n in w digits, zero-padded.
func digits(b []byte, n, w int) []byte {
	for i := range w {
		b = append(b, byte('0'+n/pow10[w-1-i]%10))
	}
	return b
}

// paint appends message m with its subject bold and its route colored.
func paint(b, m []byte) []byte {
	if i := bytes.Index(m, sub); i >= 0 {
		b = append(append(b, bold...), m[:i]...)
		b = append(append(append(b, reset+dim...), sub...), reset...)
		m = m[i+len(sub):]
	}
	i := bytes.Index(m, arrow)
	if i < 0 {
		return append(b, m...)
	}
	b = append(b, m[:i+len(arrow)]...)
	m = m[i+len(arrow):]
	n := bytes.IndexByte(m, ':')
	if n < 0 {
		n = len(m)
	}
	if hue, ok := routes[string(m[:n])]; ok {
		b = append(append(append(b, hue...), m[:n]...), reset...)
		m = m[n:]
	}
	return append(b, m...)
}
