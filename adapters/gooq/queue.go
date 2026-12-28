package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
)

const maxQueuedHostCalls = 4096

// HostCall is one entry of the response envelope's "host" array. The host
// serves these synchronously for any response, which is how background gooq
// goroutines deliver adapter.emit events without callbacks.
type HostCall struct {
	ID      string          `json:"id"`
	Method  string          `json:"method"`
	Payload json.RawMessage `json:"payload"`
}

type emitQueue struct {
	mu      sync.Mutex
	calls   []HostCall
	next    atomic.Int64
	dropped int64
}

func newEmitQueue() *emitQueue { return &emitQueue{} }

// push enqueues one host call. The queue is bounded: when full, the oldest
// entry is discarded so a stalled poller cannot grow memory without limit.
func (q *emitQueue) push(method string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	id := fmt.Sprintf("gooq-%d", q.next.Add(1))
	q.mu.Lock()
	if len(q.calls) >= maxQueuedHostCalls {
		copy(q.calls, q.calls[1:])
		q.calls = q.calls[:len(q.calls)-1]
		q.dropped++
	}
	q.calls = append(q.calls, HostCall{ID: id, Method: method, Payload: json.RawMessage(raw)})
	q.mu.Unlock()
}

// drain returns all pending calls and empties the queue. The lock is held only
// for the slice swap, so frequent adapter.poll calls are cheap.
func (q *emitQueue) drain() []HostCall {
	q.mu.Lock()
	if len(q.calls) == 0 {
		q.mu.Unlock()
		return []HostCall{}
	}
	out := make([]HostCall, len(q.calls))
	copy(out, q.calls)
	q.calls = nil
	q.mu.Unlock()
	return out
}

func (q *emitQueue) clear() {
	q.mu.Lock()
	q.calls = nil
	q.mu.Unlock()
}

func (q *emitQueue) size() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.calls)
}
