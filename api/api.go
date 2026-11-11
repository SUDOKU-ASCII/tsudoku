// Package api serves the HTTP APIs: on a client, the API of mihomo
// (Clash.Meta) that dashboards such as zashboard, metacubexd and yacd use;
// on a server, a read-only API of its users. See docs/getting-started.md.
//
// Given a secret, every request but a CORS preflight and the dashboard's
// files carries it, as "Authorization: Bearer SECRET", or for a WebSocket
// as ?token=SECRET. Streams are WebSockets when asked for, else JSON lines of
// a chunked response.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// Serve serves h on ln, behind the secret if not "", until ln fails.
func Serve(ln net.Listener, secret string, h http.Handler) error {
	srv := &http.Server{Handler: guard(secret, h), ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)}
	return srv.Serve(ln)
}

// guard answers CORS preflights, lets any origin in, as the secret guards
// the API, and refuses requests without the secret, but for /ui/. With no
// secret, it refuses nothing.
func guard(secret string, h http.Handler) http.Handler {
	want := []byte("Bearer " + secret)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions {
			hd.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
			hd.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			hd.Set("Access-Control-Allow-Private-Network", "true")
			hd.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		got := r.Header.Get("Authorization")
		if t := r.URL.Query().Get("token"); t != "" && isWebSocket(r) {
			got = "Bearer " + t
		}
		if secret != "" && subtle.ConstantTimeCompare([]byte(got), want) != 1 && !strings.HasPrefix(r.URL.Path, "/ui") {
			fail(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func send(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

// decode reads the JSON body of r into v, answering 400 if it cannot.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "Body invalid")
		return false
	}
	return true
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// stream runs run, which sends values until ctx ends or a send fails, as
// WebSocket text messages if r asks for a WebSocket, else as JSON lines.
// ctx ends when the client goes.
func stream(w http.ResponseWriter, r *http.Request, run func(ctx context.Context, send func(any) error)) {
	if isWebSocket(r) {
		websocket.Server{Handler: func(ws *websocket.Conn) {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			go func() { // until the client closes
				io.Copy(io.Discard, ws)
				cancel()
			}()
			run(ctx, func(v any) error { return websocket.JSON.Send(ws, v) })
		}}.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	rc := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	run(r.Context(), func(v any) error {
		if err := enc.Encode(v); err != nil {
			return err
		}
		return rc.Flush()
	})
}

// every sends next() now, then every d, until ctx ends or a send fails.
func every(ctx context.Context, d time.Duration, send func(any) error, next func() any) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		if send(next()) != nil {
			return
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}

// interval is the ?interval= of r in milliseconds, by default 1 s, at
// least 100 ms.
func interval(r *http.Request) time.Duration {
	var ms int
	if s := r.URL.Query().Get("interval"); s != "" {
		json.Unmarshal([]byte(s), &ms)
	}
	if ms == 0 {
		return time.Second
	}
	return max(time.Duration(ms)*time.Millisecond, 100*time.Millisecond)
}

// Version is the module version of the binary, "dev" if it has none.
func Version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// memory returns the bytes the process has from the system and has not
// returned, about its resident size.
func memory() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64() - s[1].Value.Uint64()
}

// traffic streams the rate of totals each second, as mihomo's /traffic:
// {"up", "down"} in bytes per second, and the totals.
func traffic(w http.ResponseWriter, r *http.Request, totals func() (up, down uint64)) {
	stream(w, r, func(ctx context.Context, send func(any) error) {
		up, down := totals()
		every(ctx, time.Second, send, func() any {
			u, d := totals()
			m := map[string]uint64{"up": u - up, "down": d - down, "upTotal": u, "downTotal": d}
			up, down = u, d
			return m
		})
	})
}

func hello(w http.ResponseWriter, _ *http.Request) { send(w, map[string]string{"hello": "tsudoku"}) }
