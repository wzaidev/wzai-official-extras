package ykit

import (
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// Runtime is the shared plugin runtime handed to every feature module.
// Feature modules receive *Runtime in their Register function and use it to
// access the host bridge, config, stats, dispatcher and shared services.
type Runtime struct {
	Host       *HostClient
	Stats      *Stats
	Dispatcher *Dispatcher

	mu       sync.RWMutex
	config   *Config
	services map[string]any
}

// NewRuntime creates a Runtime with the given host client.
func NewRuntime(host *HostClient) *Runtime {
	if host == nil {
		host = NewHostClient()
	}
	return &Runtime{
		Host:       host,
		Stats:      NewStats(),
		Dispatcher: NewDispatcher(),
		config:     EmptyConfig(),
		services:   map[string]any{},
	}
}

// SetConfig replaces the plugin config snapshot (safe for concurrent use).
func (r *Runtime) SetConfig(c *Config) {
	if c == nil {
		c = EmptyConfig()
	}
	r.mu.Lock()
	r.config = c
	r.mu.Unlock()
}

// Config returns the current plugin config snapshot.
func (r *Runtime) Config() *Config {
	r.mu.RLock()
	c := r.config
	r.mu.RUnlock()
	if c == nil {
		return EmptyConfig()
	}
	return c
}

// SetService registers a shared module service (for example a database or
// admin store) so other modules can reach it from a Context.
func (r *Runtime) SetService(name string, v any) {
	r.mu.Lock()
	if r.services == nil {
		r.services = map[string]any{}
	}
	r.services[name] = v
	r.mu.Unlock()
}

// Service returns a previously registered service or nil.
func (r *Runtime) Service(name string) any {
	r.mu.RLock()
	v := r.services[name]
	r.mu.RUnlock()
	return v
}

// NewContext builds the per-event Context passed to handlers.
func (r *Runtime) NewContext(e *Event) *Context {
	return &Context{Event: e, Host: r.Host, Stats: r.Stats, Runtime: r}
}

// Context is the argument handed to every route handler.
type Context struct {
	Event   *Event
	Host    *HostClient
	Stats   *Stats
	Runtime *Runtime
}

// Config returns the current plugin config.
func (c *Context) Config() *Config {
	if c == nil || c.Runtime == nil {
		return EmptyConfig()
	}
	return c.Runtime.Config()
}

// Service returns a shared service registered on the Runtime.
func (c *Context) Service(name string) any {
	if c == nil || c.Runtime == nil {
		return nil
	}
	return c.Runtime.Service(name)
}

// Log sends a host.log notification with the given level.
func (c *Context) Log(level, format string, args ...any) {
	if c == nil || c.Host == nil {
		return
	}
	c.Host.Log(level, fmt.Sprintf(format, args...))
}

// ReplyMessage sends a structured message to the event chat via host.reply
// and updates the sent counter on success. It returns the sent message id.
func (c *Context) ReplyMessage(msg *OutMessage) (string, error) {
	if c == nil || c.Host == nil || c.Event == nil {
		return "", fmt.Errorf("ykit: incomplete context")
	}
	id, err := c.Host.Reply(c.Event, msg)
	if err == nil && c.Stats != nil {
		c.Stats.IncSent(c.Event.BotID)
	}
	return id, err
}

// ReplyText sends a plain text reply via host.reply.
func (c *Context) ReplyText(text string) (string, error) {
	return c.ReplyMessage(TextMessage(text))
}

// ReplyImage sends an image reply via host.reply.
func (c *Context) ReplyImage(data []byte, mime, name string) (string, error) {
	return c.ReplyMessage(ImageMessage(data, mime, name))
}

// Route describes one matcher + handler pair in the dispatch table.
//
//   - Match is called synchronously in event.dispatch and must be fast and
//     side-effect free.
//   - Handle runs asynchronously in its own goroutine when Async is true
//     (recommended: it may call host APIs that take seconds) or inline when
//     Async is false.
//   - Handled controls whether a match stops further event propagation by
//     making event.dispatch return {"handled":true}.
type Route struct {
	Name        string
	Description string
	Match       func(*Event) bool
	Handle      func(*Context)
	Handled     bool
	Async       bool
}

// Dispatcher holds registered routes in priority/registration order.
type Dispatcher struct {
	mu     sync.RWMutex
	routes []*Route
}

// NewDispatcher creates an empty dispatcher.
func NewDispatcher() *Dispatcher { return &Dispatcher{} }

// RegisterRoute appends a route and returns it.
func (d *Dispatcher) RegisterRoute(r Route) *Route {
	rc := r
	d.mu.Lock()
	d.routes = append(d.routes, &rc)
	d.mu.Unlock()
	return &rc
}

// RegisterCommand registers an active command route: a match claims the event
// (handled=true) and Handle runs in a background goroutine.
func (d *Dispatcher) RegisterCommand(name string, match func(*Event) bool, handle func(*Context)) *Route {
	return d.RegisterRoute(Route{Name: name, Match: match, Handle: handle, Handled: true, Async: true})
}

// RegisterPassive registers a passive listener (notice/request/meta events and
// similar). claim controls whether a match returns handled=true.
func (d *Dispatcher) RegisterPassive(name string, match func(*Event) bool, handle func(*Context), claim bool) *Route {
	return d.RegisterRoute(Route{Name: name, Match: match, Handle: handle, Handled: claim, Async: true})
}

// Routes returns a snapshot of registered route names (for diagnostics).
func (d *Dispatcher) Routes() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]string, 0, len(d.routes))
	for _, r := range d.routes {
		if r != nil {
			out = append(out, r.Name)
		}
	}
	return out
}

// Dispatch runs the route table against e. It recovers panics from matchers
// and (async) handlers so a failing module can never crash the plugin.
func (d *Dispatcher) Dispatch(e *Event, ctx *Context) (handled bool) {
	if d == nil || e == nil || ctx == nil {
		return false
	}
	d.mu.RLock()
	routes := make([]*Route, len(d.routes))
	copy(routes, d.routes)
	d.mu.RUnlock()

	for _, r := range routes {
		if r == nil || r.Match == nil {
			continue
		}
		matched := false
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					ctx.Log("error", "yenai route %s match panic: %v\n%s", r.Name, rec, debug.Stack())
				}
			}()
			matched = r.Match(e)
		}()
		if !matched {
			continue
		}
		if r.Handled && ctx.Stats != nil {
			ctx.Stats.IncHit(e)
		}
		if r.Handle != nil {
			if r.Async {
				go runRoute(r, ctx)
			} else {
				runRoute(r, ctx)
			}
		}
		if r.Handled {
			return true
		}
	}
	return false
}

func runRoute(r *Route, ctx *Context) {
	defer func() {
		if rec := recover(); rec != nil {
			ctx.Log("error", "yenai route %s panic: %v\n%s", r.Name, rec, debug.Stack())
		}
	}()
	r.Handle(ctx)
}

// Helper used by tests and modules that decode host JSON results into a struct.
// It is a thin wrapper around json.Unmarshal for readability.
func UnmarshalResult(raw json.RawMessage, v any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return fmt.Errorf("ykit: empty result")
	}
	return json.Unmarshal([]byte(trimmed), v)
}

// Since is a tiny convenience wrapper used by stats / cache modules.
func Since(t time.Time) time.Duration { return time.Since(t) }
