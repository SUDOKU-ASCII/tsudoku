package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/users"
)

// Server is what the server's API reports on. It changes nothing.
type Server struct {
	Users   *users.Users
	Exposed func() map[*users.User][]string // names exposed now, by user

	mu    sync.Mutex
	last  map[*users.User][2]uint64 // down, up at the last sample
	speed map[*users.User][2]uint64 // bytes a second, down and up, over the last second
}

type userJSON struct {
	users.Stat
	DownSpeed uint64   `json:"downSpeed"` // wire bytes a second to the user
	UpSpeed   uint64   `json:"upSpeed"`   // and from the user
	Exposed   []string `json:"exposed"`   // names the user exposes now
}

// Handler returns the API, and samples the users' speeds every second.
func (s *Server) Handler() http.Handler {
	s.last, s.speed = map[*users.User][2]uint64{}, map[*users.User][2]uint64{}
	go func() {
		for range time.Tick(time.Second) {
			s.sample()
		}
	}()
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", hello)
	m.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]string{"version": "tsudoku " + Version()})
	})
	m.HandleFunc("GET /users", func(w http.ResponseWriter, r *http.Request) {
		list := func() any { return map[string]any{"users": s.list()} }
		if !isWebSocket(r) {
			send(w, list())
			return
		}
		stream(w, r, func(ctx context.Context, send func(any) error) { every(ctx, interval(r), send, list) })
	})
	m.HandleFunc("GET /users/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		for _, u := range s.list() {
			if u.Alias == name || strings.EqualFold(u.UID, name) {
				send(w, u)
				return
			}
		}
		fail(w, http.StatusNotFound, "Resource not found")
	})
	m.HandleFunc("GET /traffic", func(w http.ResponseWriter, r *http.Request) {
		traffic(w, r, s.totals)
	})
	return m
}

func (s *Server) sample() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.Users.Stats() {
		now := [2]uint64{st.Down, st.Up}
		if last, ok := s.last[st.User]; ok {
			s.speed[st.User] = [2]uint64{now[0] - last[0], now[1] - last[1]}
		}
		s.last[st.User] = now
	}
}

func (s *Server) list() []userJSON {
	exposed := s.Exposed()
	stats := s.Users.Stats()
	us := make([]userJSON, len(stats))
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, st := range stats {
		sp := s.speed[st.User]
		us[i] = userJSON{Stat: st, DownSpeed: sp[0], UpSpeed: sp[1], Exposed: exposed[st.User]}
		if us[i].Exposed == nil {
			us[i].Exposed = []string{}
		}
	}
	return us
}

// totals returns the wire bytes from and to all users, up and down.
func (s *Server) totals() (up, down uint64) {
	for _, st := range s.Users.Stats() {
		up += st.Up
		down += st.Down
	}
	return up, down
}
