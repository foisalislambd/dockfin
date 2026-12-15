package ws

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestHubDoubleUnsubscribeNoPanic(t *testing.T) {
	h := NewHub()
	id := uuid.New()
	ch1 := h.Subscribe(id)
	ch2 := h.Subscribe(id)
	h.Unsubscribe(id, ch1)
	h.Unsubscribe(id, ch1) // used to panic: close of closed channel
	h.Publish(id, map[string]string{"line": "x"})
	select {
	case <-ch2:
	case <-time.After(time.Second):
		t.Fatal("remaining subscriber got nothing")
	}
	h.Unsubscribe(id, ch2)
	h.Unsubscribe(id, ch2)
}

type flushWriter struct {
	h    http.Header
	body strings.Builder
}

func (f *flushWriter) Header() http.Header         { return f.h }
func (f *flushWriter) Write(b []byte) (int, error) { return f.body.Write(b) }
func (f *flushWriter) WriteHeader(int)             {}
func (f *flushWriter) Flush()                      {}

func TestSSEHandlerStreamsAndStopsOnCancel(t *testing.T) {
	h := NewHub()
	id := uuid.New()
	w := &flushWriter{h: make(http.Header)}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	done := make(chan struct{})
	go func() {
		h.SSEHandler(id)(w, req)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	h.Publish(id, map[string]string{"line": "hello"})
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not stop on cancel")
	}
	if !strings.Contains(w.body.String(), "hello") {
		t.Fatalf("body %q", w.body.String())
	}
}
