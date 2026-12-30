package ycommon

import (
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

const LifecycleService = "yenai.lifecycle"

// Lifecycle collects shutdown callbacks (timer cleanup, scheduler stop, ...).
// It is registered on the runtime so plugin.handleShutdown can stop every
// feature module without importing package globals.
type Lifecycle struct {
	mu     sync.Mutex
	closed bool
	fns    []func()
}

// LifecycleFor returns (creating if needed) the runtime lifecycle service.
func LifecycleFor(rt *ykit.Runtime) *Lifecycle {
	if rt == nil {
		return &Lifecycle{}
	}
	if v, ok := rt.Service(LifecycleService).(*Lifecycle); ok && v != nil {
		return v
	}
	l := &Lifecycle{}
	rt.SetService(LifecycleService, l)
	return l
}

// OnShutdown registers fn; if the lifecycle is already closed fn runs now.
func (l *Lifecycle) OnShutdown(fn func()) {
	if l == nil || fn == nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		fn()
		return
	}
	l.fns = append(l.fns, fn)
	l.mu.Unlock()
}

// Close runs all registered callbacks (idempotent, in reverse registration
// order so modules stop references before dependencies).
func (l *Lifecycle) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	fns := l.fns
	l.fns = nil
	l.mu.Unlock()
	for i := len(fns) - 1; i >= 0; i-- {
		func() {
			defer func() { _ = recover() }()
			fns[i]()
		}()
	}
}

// Closed reports whether Close was called.
func (l *Lifecycle) Closed() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// TimerManager tracks timers so a module shutdown can stop them.
type TimerManager struct {
	mu     sync.Mutex
	timers map[*TimerEntry]struct{}
	dead   bool
}

// TimerEntry wraps a *time.Timer with stop bookkeeping.
type TimerEntry struct {
	timer *time.Timer
	mu    sync.Mutex
	dead  bool
}

// NewTimerManager creates a manager.
func NewTimerManager() *TimerManager {
	return &TimerManager{timers: map[*TimerEntry]struct{}{}}
}

// After schedules fn after delay. The callback is skipped after the entry is
// stopped or the manager is closed.
func (m *TimerManager) After(d time.Duration, fn func()) *TimerEntry {
	e := &TimerEntry{}
	m.mu.Lock()
	if m.dead {
		m.mu.Unlock()
		e.dead = true
		return e
	}
	m.timers[e] = struct{}{}
	m.mu.Unlock()
	t := time.AfterFunc(d, func() {
		e.mu.Lock()
		if e.dead {
			e.mu.Unlock()
			return
		}
		e.dead = true
		e.mu.Unlock()
		m.mu.Lock()
		delete(m.timers, e)
		m.mu.Unlock()
		defer func() { _ = recover() }()
		fn()
	})
	e.mu.Lock()
	if e.dead {
		e.mu.Unlock()
		t.Stop()
		m.mu.Lock()
		delete(m.timers, e)
		m.mu.Unlock()
		return e
	}
	e.timer = t
	e.mu.Unlock()
	return e
}

// Stop cancels an entry returned by After.
func (m *TimerManager) Stop(e *TimerEntry) {
	if e == nil {
		return
	}
	e.Stop()
	m.mu.Lock()
	delete(m.timers, e)
	m.mu.Unlock()
}

// StopAll cancels every tracked timer and refuses new ones.
func (m *TimerManager) StopAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.dead = true
	entries := make([]*TimerEntry, 0, len(m.timers))
	for e := range m.timers {
		entries = append(entries, e)
	}
	m.timers = map[*TimerEntry]struct{}{}
	m.mu.Unlock()
	for _, e := range entries {
		e.Stop()
	}
}

// Stop stops the timer.
func (e *TimerEntry) Stop() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.dead = true
	t := e.timer
	e.mu.Unlock()
	if t != nil {
		t.Stop()
	}
}

// Stopped reports whether the entry was stopped/fired.
func (e *TimerEntry) Stopped() bool {
	if e == nil {
		return true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dead
}
