package ws

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Hub struct {
	mu      sync.RWMutex
	clients map[uuid.UUID]map[chan []byte]struct{}
}

func NewHub() *Hub {
	return &Hub{clients: make(map[uuid.UUID]map[chan []byte]struct{})}
}

func (h *Hub) Subscribe(deploymentID uuid.UUID) chan []byte {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[deploymentID] == nil {
		h.clients[deploymentID] = make(map[chan []byte]struct{})
	}
	h.clients[deploymentID][ch] = struct{}{}
	return ch
}

func (h *Hub) Unsubscribe(deploymentID uuid.UUID, ch chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m, ok := h.clients[deploymentID]; ok {
		if _, member := m[ch]; !member {
			return // double unsubscribe must not close the channel twice
		}
		delete(m, ch)
		close(ch)
		if len(m) == 0 {
			delete(h.clients, deploymentID)
		}
	}
}

func (h *Hub) Publish(deploymentID uuid.UUID, event any) {
	b, err := json.Marshal(event)
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.clients[deploymentID] {
		select {
		case ch <- b:
		default:
		}
	}
}

// SSEHandler streams deployment log events via Server-Sent Events.
func (h *Hub) SSEHandler(deploymentID uuid.UUID) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		ch := h.Subscribe(deploymentID)
		defer h.Unsubscribe(deploymentID, ch)
		flusher.Flush() // send headers now, not on first log line

		// Heartbeat keeps proxies from killing an idle log stream and lets a
		// dead client surface as a write error.
		heartbeat := time.NewTicker(25 * time.Second)
		defer heartbeat.Stop()
		notify := r.Context().Done()
		for {
			select {
			case <-notify:
				return
			case <-heartbeat.C:
				if _, err := w.Write([]byte(": ping\n\n")); err != nil {
					return
				}
				flusher.Flush()
			case msg, ok := <-ch:
				if !ok {
					return
				}
				if _, err := w.Write([]byte("data: ")); err != nil {
					return
				}
				if _, err := w.Write(msg); err != nil {
					return
				}
				if _, err := w.Write([]byte("\n\n")); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}
