// Package logs writes the log to standard error, a line an event, the
// subject first:
//
//	2026/11/07 15:04:05 INFO  server on [::]:443, tcp+udp, 2 users, fallback https://www.example.com
//	2026/11/07 15:04:09 DEBUG 203.0.113.9:40112 alice: tcp example.com:443
//
// A line below the level set costs a comparison, plus whatever its
// arguments cost to make: calls whose arguments allocate, as on every
// connection, are guarded with On.
package logs

import (
	"fmt"
	"log"
	"os"
	"slices"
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
	level = Info
	out   = [...]*log.Logger{logger("ERROR "), logger("WARN  "), logger("INFO  "), logger("DEBUG ")}
)

func logger(prefix string) *log.Logger {
	return log.New(os.Stderr, prefix, log.LstdFlags|log.Lmsgprefix)
}

// Set sets the level by name, "" leaving it at info, before anything logs.
func Set(name string) error {
	if name == "" {
		return nil
	}
	i := slices.Index(names[:], name)
	if i < 0 {
		return fmt.Errorf("log: %q is not error, warn, info or debug", name)
	}
	level = Level(i)
	return nil
}

// On reports whether lines of level l are written.
func (l Level) On() bool { return l <= level }

func (l Level) Printf(format string, a ...any) {
	if l <= level {
		out[l].Printf(format, a...)
	}
}
