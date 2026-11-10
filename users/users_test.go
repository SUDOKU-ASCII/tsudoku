package users

import (
	"os"
	"path/filepath"
	"testing"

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
	if err != nil || u.Count(999, false) {
		t.Fatal("user out of data early", err)
	}
	if !u.Count(1, false) || !u.Count(1, false) {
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

func TestTrack(t *testing.T) {
	a, ua := user(t, Config{Alias: "a"})
	path := filepath.Join(t.TempDir(), "server.usage.json")
	us, _ := New([]Config{a})
	save, err := us.Track(path)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := us.Admit(ua)
	u.Count(1234, false)
	save()
	a.Alias = "renamed" // keeps the usage
	us, _ = New([]Config{a})
	if _, err := us.Track(path); err != nil {
		t.Fatal(err)
	}
	if u, _ := us.Admit(ua); u.used() != 1234 {
		t.Fatalf("restored %d", u.used())
	}
	// Usage of an earlier month is not.
	os.WriteFile(path, []byte(`{"month":"2000-01","used":{"`+us.all[0].uid+`":5}}`), 0o600)
	us, _ = New([]Config{a})
	us.Track(path)
	if us.all[0].used() != 0 {
		t.Fatal("restored an earlier month")
	}
}
