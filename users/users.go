// Package users holds a server's users: their bandwidth limits, and their
// monthly data quotas, with the usage kept in a file.
package users

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/session"
)

// Config is a user as configured.
type Config struct {
	Alias     string    `json:"alias,omitempty"`     // for logs; default: the UID in hex
	Key       string    `json:"key"`                 // the user's credential
	Bandwidth []float64 `json:"bandwidth,omitempty"` // [down, up] Mbit/s of payload; 0: unlimited
	Data      float64   `json:"data,omitempty"`      // GB (1e9 bytes) on the wire a month; 0: unlimited
	Blocked   bool      `json:"blocked,omitempty"`
	Expose    []string  `json:"expose,omitempty"` // names the user may expose on the reverse proxy; "*": any
}

// ErrDenied is the error of a user who is blocked or has used up the quota.
var ErrDenied = errors.New("users: blocked or out of data")

// Users is a server's users. A nil *Users admits every user unlimited.
type Users struct {
	byUID map[session.UID]*User
	all   []*User
	creds []string

	mu    sync.Mutex // over saving
	path  string
	month string
	saved uint64 // the total last saved
}

// User is one user. A nil *User is unlimited.
type User struct {
	alias    string
	uid      string // hex
	blocked  bool
	expose   []string
	mbps     [2]float64 // [down, up] as configured
	down, up *bucket
	limit    uint64        // bytes a month; 0: unlimited
	rx, tx   atomic.Uint64 // wire bytes from and to the user since start
	base     atomic.Uint64 // plus rx and tx, modulo 2⁶⁴: wire bytes this month
	told     atomic.Bool   // that the quota is used up, this month
	sessions atomic.Int32
}

func New(cfgs []Config) (*Users, error) {
	us := &Users{byUID: make(map[session.UID]*User)}
	for i, c := range cfgs {
		uid, err := session.CredentialUID(c.Key)
		if err != nil {
			return nil, fmt.Errorf("users[%d]: key: not a credential", i)
		}
		if us.byUID[uid] != nil {
			return nil, fmt.Errorf("users[%d]: key: listed twice", i)
		}
		if len(c.Bandwidth) != 0 && len(c.Bandwidth) != 2 {
			return nil, fmt.Errorf("users[%d]: bandwidth: not [down, up]", i)
		}
		u := &User{alias: c.Alias, uid: hex.EncodeToString(uid[:]), blocked: c.Blocked, expose: c.Expose, limit: uint64(c.Data * 1e9)}
		if u.alias == "" {
			u.alias = u.uid
		}
		if len(c.Bandwidth) == 2 {
			u.mbps = [2]float64(c.Bandwidth)
			u.down, u.up = newBucket(c.Bandwidth[0]), newBucket(c.Bandwidth[1])
		}
		us.byUID[uid] = u
		us.all = append(us.all, u)
		us.creds = append(us.creds, c.Key)
	}
	return us, nil
}

// Credentials returns the users' credentials, for session.NewServer.
func (us *Users) Credentials() []string { return us.creds }

// Admit returns the user of uid, and ErrDenied if the user is unknown,
// blocked or out of data.
func (us *Users) Admit(uid session.UID) (*User, error) {
	if us == nil {
		return nil, nil
	}
	u := us.byUID[uid]
	if u == nil || u.blocked || u.limit > 0 && u.used() >= u.limit {
		return u, ErrDenied
	}
	return u, nil
}

// String returns the user's alias, "-" for no user.
func (u *User) String() string {
	if u == nil {
		return "-"
	}
	return u.alias
}

// MayExpose reports whether the user may expose name on the reverse proxy.
// A nil *User may expose any.
func (u *User) MayExpose(name string) bool {
	if u == nil {
		return true
	}
	for _, e := range u.expose {
		if e == "*" || strings.EqualFold(e, name) {
			return true
		}
	}
	return false
}

// Count charges n wire bytes, to the user if down, else from the user, and
// reports whether the quota is used up, at which point the caller ends what
// carried them.
func (u *User) Count(n int, down bool) (over bool) {
	if u == nil || n <= 0 {
		return false
	}
	c := &u.rx
	if down {
		c = &u.tx
	}
	c.Add(uint64(n))
	if u.limit == 0 || u.used() < u.limit {
		return false
	}
	if !u.told.Swap(true) {
		logs.Info.Printf("%s › data used up, sessions end", u.alias)
	}
	return true
}

// used returns the wire bytes this month. Counting adds only to rx or tx,
// so that it costs one atomic add.
func (u *User) used() uint64 { return u.base.Load() + u.rx.Load() + u.tx.Load() }

func (u *User) setUsed(n uint64) {
	u.base.Store(n - u.rx.Load() - u.tx.Load())
	u.told.Store(false)
}

// Wire counts the bytes on c, once sent of them already read, and closes
// c on the first byte past the quota.
func (u *User) Wire(c net.Conn, sent int) net.Conn {
	if u == nil {
		return c
	}
	if u.Count(sent, false) {
		c.Close()
	}
	return &wire{c, u}
}

type wire struct {
	net.Conn
	u *User
}

func (w *wire) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if w.u.Count(n, false) {
		w.Conn.Close()
	}
	return n, err
}

func (w *wire) Write(b []byte) (int, error) {
	n, err := w.Conn.Write(b)
	if w.u.Count(n, true) {
		w.Conn.Close()
	}
	return n, err
}

// Session counts a session of the user until end is called.
func (u *User) Session() (end func()) {
	if u == nil {
		return func() {}
	}
	u.sessions.Add(1)
	return func() { u.sessions.Add(-1) }
}

// Up waits until n bytes of payload may pass from the user; Down, to the
// user. All of a user's sessions share the two buckets.
func (u *User) Up(n int) {
	if u != nil {
		u.up.wait(n)
	}
}

func (u *User) Down(n int) {
	if u != nil {
		u.down.wait(n)
	}
}

// Throttle limits the payload of a session to the user's bandwidth.
func (u *User) Throttle(rw io.ReadWriteCloser) io.ReadWriteCloser {
	if u == nil || u.down == nil && u.up == nil {
		return rw
	}
	return throttled{rw, u}
}

type throttled struct {
	io.ReadWriteCloser
	u *User
}

func (t throttled) Read(b []byte) (int, error) {
	n, err := t.ReadWriteCloser.Read(b)
	t.u.Up(n)
	return n, err
}

func (t throttled) Write(b []byte) (int, error) {
	t.u.Down(len(b))
	return t.ReadWriteCloser.Write(b)
}

// Stat is a user's state, for the API.
type Stat struct {
	User      *User      `json:"-"`
	Alias     string     `json:"alias"`
	UID       string     `json:"uid"`
	Blocked   bool       `json:"blocked"`
	Bandwidth [2]float64 `json:"bandwidth"` // [down, up] Mbit/s; 0: unlimited
	Quota     uint64     `json:"quota"`     // bytes a month; 0: unlimited
	Month     string     `json:"month"`
	Used      uint64     `json:"used"`     // wire bytes this month
	Down      uint64     `json:"down"`     // wire bytes to the user since start
	Up        uint64     `json:"up"`       // wire bytes from the user since start
	Sessions  int        `json:"sessions"` // open now
	Expose    []string   `json:"expose"`   // names the user may expose
}

// Stats returns the users' state, in the order configured.
func (us *Users) Stats() []Stat {
	us.mu.Lock()
	m := us.month
	us.mu.Unlock()
	if m == "" {
		m = month(time.Now())
	}
	st := make([]Stat, len(us.all))
	for i, u := range us.all {
		st[i] = Stat{User: u, Alias: u.alias, UID: u.uid, Blocked: u.blocked, Bandwidth: u.mbps, Quota: u.limit,
			Month: m, Used: u.used(), Down: u.tx.Load(), Up: u.rx.Load(),
			Sessions: int(u.sessions.Load()), Expose: u.expose}
		if st[i].Expose == nil {
			st[i].Expose = []string{}
		}
	}
	return st
}

// bucket is a token bucket that goes into debt, so that a burst need not
// fit it: what comes after the burst waits instead.
type bucket struct {
	mu     sync.Mutex
	rate   float64 // bytes per second
	tokens float64
	burst  float64
	last   time.Time
}

// newBucket returns a bucket for mbps, or nil for unlimited.
func newBucket(mbps float64) *bucket {
	if mbps <= 0 {
		return nil
	}
	rate := mbps * 1e6 / 8
	burst := min(max(rate/20, 2<<10), 64<<10) // 50 ms
	return &bucket{rate: rate, tokens: burst, burst: burst, last: time.Now()}
}

func (b *bucket) wait(n int) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	now := time.Now()
	b.tokens = min(b.tokens+now.Sub(b.last).Seconds()*b.rate, b.burst) - float64(n)
	b.last = now
	d := time.Duration(-b.tokens / b.rate * float64(time.Second))
	b.mu.Unlock()
	if d > 0 {
		time.Sleep(d)
	}
}

// usage is the usage file: wire bytes used in month, by UID in hex, so
// that a new alias keeps the usage and a new key starts afresh.
type usage struct {
	Month string            `json:"month"`
	Used  map[string]uint64 `json:"used"`
}

// Quotas are by calendar month, in the server's local time.
func month(t time.Time) string { return t.Format("2006-01") }

// Track restores this month's usage from path, then saves it there every
// minute if it changed, starting over when a month begins. Call save on
// shutdown.
func (us *Users) Track(path string) (save func(), err error) {
	us.path, us.month = path, month(time.Now())
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		var f usage
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if f.Month == us.month {
			for _, u := range us.all {
				u.setUsed(f.Used[u.uid])
			}
		}
	}
	us.saved = us.total()
	go func() {
		for range time.Tick(time.Minute) {
			us.save()
		}
	}()
	return us.save, nil
}

func (us *Users) total() (t uint64) {
	for _, u := range us.all {
		t += u.used()
	}
	return t
}

// save writes the usage, if it changed, atomically.
func (us *Users) save() {
	us.mu.Lock()
	defer us.mu.Unlock()
	if m := month(time.Now()); m != us.month {
		us.month, us.saved = m, ^uint64(0)
		for _, u := range us.all {
			u.setUsed(0)
		}
		logs.Info.Printf("users › %s · data usage starts over", m)
	}
	t := us.total()
	if t == us.saved {
		return
	}
	f := usage{Month: us.month, Used: make(map[string]uint64)}
	for _, u := range us.all {
		if n := u.used(); n > 0 {
			f.Used[u.uid] = n
		}
	}
	b, _ := json.MarshalIndent(f, "", "  ")
	tmp := us.path + ".tmp"
	err := os.WriteFile(tmp, append(b, '\n'), 0o600)
	if err == nil {
		err = os.Rename(tmp, us.path)
	}
	if err != nil {
		logs.Error.Printf("users › %v", err)
		return
	}
	us.saved = t
}
