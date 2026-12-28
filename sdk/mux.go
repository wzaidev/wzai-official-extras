package sdk

import (
	"encoding/json"
	"strings"
	"sync"
)

// Handler handles one JSON-RPC method and returns the raw JSON response
// string (use JSON / ResultJSON / ResultHostJSON / HostJSON / ErrorJSON / OK).
// The payload is nil when the host sent an empty payload.
type Handler func(payload json.RawMessage) string

// Mux is a small, concurrency-safe method dispatcher with panic containment.
//
// A panic must never cross the cgo boundary of a Go c-shared plugin: it would
// terminate the whole wzai process. Mux.Dispatch converts handler panics into
// an {"error": ...} response. Unknown methods return
// {"error":"unknown method: <method>"}; note the host treats that as a
// terminal error for adapter.poll and stops polling.
type Mux struct {
	mu       sync.RWMutex
	handlers map[string]Handler
}

// NewMux returns an empty Mux.
func NewMux() *Mux {
	return &Mux{handlers: map[string]Handler{}}
}

// Handle registers h for method and returns the Mux for chaining.
func (m *Mux) Handle(method string, h Handler) *Mux {
	m.mu.Lock()
	if m.handlers == nil {
		m.handlers = map[string]Handler{}
	}
	m.handlers[method] = h
	m.mu.Unlock()
	return m
}

// Dispatch calls the handler registered for method and returns its response.
func (m *Mux) Dispatch(method, payload string) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = ErrorfJSON("plugin panic in %s: %v", method, r)
		}
	}()
	m.mu.RLock()
	h := m.handlers[method]
	m.mu.RUnlock()
	if h == nil {
		return ErrorfJSON("unknown method: %s", method)
	}
	var raw json.RawMessage
	if strings.TrimSpace(payload) != "" {
		raw = json.RawMessage(payload)
	}
	return h(raw)
}
