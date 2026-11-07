package logs

import (
	"errors"
	"net"
	"testing"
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
		Debug.Printf("%v: fallback: %v", from, err)
		Debug.Printf("%s: session ends: %v", who, err)
	}); n != 0 {
		t.Fatalf("%v allocations", n)
	}
}
