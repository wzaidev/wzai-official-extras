package sdk

import (
	"fmt"
	"sync"
)

// DefaultQueueCapacity bounds the number of queued host calls retained for
// adapter.poll. A stuck host (or an adapter that emits faster than the host
// polls) drops the oldest calls instead of growing without bound.
const DefaultQueueCapacity = 8192

// HostCallQueue is a concurrency-safe FIFO of plugin -> host calls.
//
// Background goroutines of an adapter must never call into the host directly.
// They push adapter.emit calls here, and the host drains them by calling
// adapter.poll (every ~50ms by default). The queue can also be used to stage
// calls for a synchronous response (for example adapter.stop's host array).
type HostCallQueue struct {
	mu       sync.Mutex
	calls    []HostCall
	capacity int
	nextID   uint64
	dropped  uint64
}

// NewHostCallQueue returns an empty queue with DefaultQueueCapacity.
func NewHostCallQueue() *HostCallQueue {
	return NewHostCallQueueWithCapacity(DefaultQueueCapacity)
}

// NewHostCallQueueWithCapacity returns an empty queue. A capacity <= 0 means
// unbounded (not recommended when the host may stop polling).
func NewHostCallQueueWithCapacity(capacity int) *HostCallQueue {
	return &HostCallQueue{capacity: capacity}
}

// Push appends a host call. Calls without an ID get an auto-generated one
// ("emit-<n>") so host logs and response envelopes stay correlatable.
func (q *HostCallQueue) Push(call HostCall) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if call.ID == "" {
		q.nextID++
		call.ID = fmt.Sprintf("emit-%d", q.nextID)
	}
	if q.capacity > 0 && len(q.calls) >= q.capacity {
		// Drop the oldest queued call to make room for the newest one.
		copy(q.calls, q.calls[1:])
		q.calls = q.calls[:len(q.calls)-1]
		q.dropped++
	}
	q.calls = append(q.calls, call)
}

// EmitCall pushes an adapter.emit host call carrying payload.
func (q *HostCallQueue) EmitCall(payload EmitPayload) {
	q.Push(HostCall{Method: MethodAdapterEmit, Payload: payload})
}

// EmitLog pushes an adapter.emit log call.
func (q *HostCallQueue) EmitLog(msg string) {
	q.EmitCall(EmitPayload{Action: EmitActionLog, Msg: msg})
}

// EmitBotConnected pushes an adapter.emit bot_connected call.
func (q *HostCallQueue) EmitBotConnected(botID, nickname string, uin any) {
	q.EmitCall(EmitPayload{
		Action:   EmitActionBotConnected,
		BotID:    botID,
		Nickname: nickname,
		Uin:      uin,
	})
}

// EmitBotDisconnected pushes an adapter.emit bot_disconnected call.
func (q *HostCallQueue) EmitBotDisconnected(botID, reason string) {
	q.EmitCall(EmitPayload{
		Action: EmitActionBotDisconnected,
		BotID:  botID,
		Reason: reason,
	})
}

// EmitEvent pushes an adapter.emit event call. event is normally an
// EventPayload or *EventPayload.
func (q *HostCallQueue) EmitEvent(event any) {
	q.EmitCall(EmitPayload{Action: EmitActionEvent, Event: event})
}

// Drain returns all queued calls in FIFO order and clears the queue. It always
// returns a non-nil slice so it can be placed directly into HostJSON.
func (q *HostCallQueue) Drain() []HostCall {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.calls
	if out == nil {
		out = []HostCall{}
	}
	q.calls = nil
	return out
}

// Clear discards all queued calls (for example before adapter.stop so stale
// events are not replayed after a restart). It does not reset Dropped.
func (q *HostCallQueue) Clear() {
	q.mu.Lock()
	q.calls = nil
	q.mu.Unlock()
}

// Len returns the number of queued calls.
func (q *HostCallQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.calls)
}

// Dropped returns how many calls were dropped because the queue was full.
func (q *HostCallQueue) Dropped() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dropped
}
