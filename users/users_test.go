package users

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/session"
)

func user(t *testing.T, c Config) (Config, session.UID) {
	priv, _ := session.GenerateKey()
	c.Key, _ = session.Credential(priv)
	uid, err := session.CredentialUID(c.Key)
	if err != nil {
		t.Fatal(err)
	}
	return c, uid
}

func TestAdmit(t *testing.T) {
	a, ua := user(t, Config{Alias: "a", Data: 1e-6}) // 1000 bytes
	b, ub := user(t, Config{Blocked: true})
	_, uc := user(t, Config{})
	us, err := New([]Config{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Admit(ub); err != ErrDenied {
		t.Fatal("blocked user admitted")
	}
	if _, err := us.Admit(uc); err != ErrDenied {
		t.Fatal("unknown user admitted")
	}
	u, err := us.Admit(ua)
	if err != nil || u.Count(999) {
		t.Fatal("user out of data early", err)
	}
	if !u.Count(1) || !u.Count(1) {
		t.Fatal("user not out of data")
	}
	if _, err := us.Admit(ua); err != ErrDenied {
		t.Fatal("user out of data admitted")
	}
	if _, err := New([]Config{a, a}); err == nil {
		t.Fatal("a key listed twice")
	}
	if _, err := New([]Config{{Key: a.Key, Bandwidth: []float64{1}}}); err == nil {
		t.Fatal("bandwidth [1]")
	}
}

type rw struct{ io.ReadWriter }

func (rw) Close() error { return nil }

func TestThrottle(t *testing.T) {
	c, uid := user(t, Config{Bandwidth: []float64{16, 8}}) // 2 and 1 MB/s
	us, _ := New([]Config{c})
	u, _ := us.Admit(uid)
	var buf bytes.Buffer
	th := u.Throttle(rw{&buf})
	start := time.Now()
	for range 64 {
		th.Write(make([]byte, 8<<10))
	}
	down := time.Since(start)
	start = time.Now()
	io.CopyBuffer(io.Discard, th, make([]byte, 8<<10))
	up := time.Since(start)
	// 512 KiB, less the 50 ms bursts
	if down < 200*time.Millisecond || down > 400*time.Millisecond ||
		up < 450*time.Millisecond || up > 700*time.Millisecond {
		t.Fatalf("512 KiB down in %v, up in %v", down, up)
	}
}

func TestTrack(t *testing.T) {
	a, ua := user(t, Config{Alias: "a"})
	path := filepath.Join(t.TempDir(), "server.usage.json")
	us, _ := New([]Config{a})
	save, err := us.Track(path)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := us.Admit(ua)
	u.Count(1234)
	save()
	a.Alias = "renamed" // keeps the usage
	us, _ = New([]Config{a})
	if _, err := us.Track(path); err != nil {
		t.Fatal(err)
	}
	if u, _ := us.Admit(ua); u.used.Load() != 1234 {
		t.Fatalf("restored %d", u.used.Load())
	}
	// Usage of an earlier month is not.
	os.WriteFile(path, []byte(`{"month":"2000-01","used":{"`+us.all[0].uid+`":5}}`), 0o600)
	us, _ = New([]Config{a})
	us.Track(path)
	if us.all[0].used.Load() != 0 {
		t.Fatal("restored an earlier month")
	}
}
