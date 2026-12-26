package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// event tells the browsers that something happened. They fetch the page again
// to get the content.
type event struct {
	Kind   string `json:"kind"` // "post" or "answer" for new ones, else "change"
	ID     int64  `json:"id,omitempty"`
	Post   int64  `json:"post,omitempty"` // the post of a new answer
	Author string `json:"author,omitempty"`
}

// hub passes events on to all connected browsers. The zero value is ready to use.
type hub struct {
	mu      sync.Mutex
	clients map[chan event]bool
}

func (h *hub) join() chan event {
	c := make(chan event, 16)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients == nil {
		h.clients = map[chan event]bool{}
	}
	h.clients[c] = true
	return c
}

func (h *hub) leave(c chan event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
}

func (h *hub) send(e event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- e:
		default: // too slow, never wait for a single browser
		}
	}
}

// events keeps the connection open and writes a line for every event (Server-Sent Events).
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	c := s.hub.join()
	defer s.hub.leave(c)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	out := http.NewResponseController(w)
	alive := time.NewTicker(25 * time.Second) // finds connections that are gone
	defer alive.Stop()

	line := ": hello\n\n"
	for {
		if _, err := fmt.Fprint(w, line); err != nil {
			return
		}
		if err := out.Flush(); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-alive.C:
			line = ": alive\n\n"
		case e := <-c:
			data, err := json.Marshal(e)
			if err != nil {
				return
			}
			line = "data: " + string(data) + "\n\n"
		}
	}
}
