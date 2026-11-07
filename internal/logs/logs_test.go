package logs

import (
	"bytes"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSet(t *testing.T) {
	defer func() { level = Info }()
	if Set("") != nil || level != Info {
		t.Fatal(`"" did not leave info`)
	}
	if Set("debug") != nil || !Debug.On() {
		t.Fatal("debug not on")
	}
	if Set("verbose") == nil {
		t.Fatal("verbose taken")
	}
}

// Lines below the level, with arguments already interfaces or an empty
// string, as on every connection, allocate nothing.
func TestOff(t *testing.T) {
	var from net.Addr = &net.TCPAddr{}
	err := errors.New("x")
	who := ""
	if n := testing.AllocsPerRun(100, func() {
		Debug.Printf("%v › fallback: %v", from, err)
		Debug.Printf("%s · session ends: %v", who, err)
	}); n != 0 {
		t.Fatalf("%v allocations", n)
	}
}

func TestLine(t *testing.T) {
	var w bytes.Buffer
	defer func(c bool) { out, color = os.Stderr, c }(color)
	out = &w
	for _, c := range []struct {
		color bool
		want  string
	}{
		{false, "  WARN   127.0.0.1:1 › tcp a:1 → proxy: x\n"},
		{true, "  \x1b[0m\x1b[1;33mWARN\x1b[0m   \x1b[1m127.0.0.1:1\x1b[0m\x1b[2m › \x1b[0mtcp a:1 → \x1b[34mproxy\x1b[0m: x\n"},
	} {
		w.Reset()
		color = c.color
		Warn.Printf("%s › tcp %s → %s: x", "127.0.0.1:1", "a:1", "proxy")
		got, ok := strings.CutSuffix(w.String(), c.want)
		if _, err := time.Parse(time.DateTime, strings.TrimPrefix(got, dim)); !ok || err != nil {
			t.Errorf("color %v: %q", c.color, w.String())
		}
	}
}
