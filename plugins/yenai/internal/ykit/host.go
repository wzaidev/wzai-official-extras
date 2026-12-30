package ykit

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Host method names used by the yenai plugin. Sensitive methods (exec / http
// / readFile / writeFile / fs) require the matching permission to be granted
// in the wzai WebUI.
const (
	MethodHostReply           = "host.reply"
	MethodHostSend            = "host.send"
	MethodHostLog             = "host.log"
	MethodHostGetConfig       = "host.getConfig"
	MethodHostGetPluginConfig = "host.getPluginConfig"
	MethodHostGetService      = "host.getService"
	MethodHostAPI             = "host.api"
	MethodHostScreenshot      = "host.screenshot"
	MethodHostRuntimeInfo     = "host.runtimeInfo"
	MethodHostHTTP            = "host.http"
	MethodHostExec            = "host.exec"
	MethodHostReadFile        = "host.readFile"
	MethodHostWriteFile       = "host.writeFile"
	MethodHostFS              = "host.fs"
)

// Plugin method names (host -> plugin).
const (
	MethodPluginRegister = "plugin.register"
	MethodPluginSetup    = "plugin.setup"
	MethodPluginShutdown = "plugin.shutdown"
	MethodPluginPoll     = "plugin.poll"
	MethodEventDispatch  = "event.dispatch"
)

// ErrHostClosed is returned by pending / new requests after Close.
var ErrHostClosed = errors.New("ykit: host client closed")

// HostCall is one plugin -> host request delivered in the "host" array of a
// poll response.
type HostCall struct {
	ID      string `json:"id,omitempty"`
	Method  string `json:"method"`
	Payload any    `json:"payload,omitempty"`
}

// HostResponse is one result returned by the host in a later plugin.poll
// payload ({"responses":[...]}).
type HostResponse struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type pendingCall struct {
	ch       chan HostResponse
	deadline time.Time
}

// HostClient turns the stateless plugin.poll bridge into synchronous-style
// Request calls and fire-and-forget Notify calls.
//
// Background goroutines call Request(method, payload); the call is queued with
// a unique id and the goroutine waits on a buffered channel until the host
// delivers the matching response through Poll. Poll never blocks: it first
// delivers responses to waiting callers and then drains the outbound queue
// into {"host":[...],"result":"ok"}.
//
// All methods are safe for concurrent use.
type HostClient struct {
	mu             sync.Mutex
	queue          []HostCall
	pending        map[string]*pendingCall
	closed         bool
	closedCh       chan struct{}
	seq            atomic.Uint64
	defaultTimeout time.Duration
	maxPending     int
	maxQueue       int
}

// HostClientOptions overrides HostClient defaults (useful in tests).
type HostClientOptions struct {
	DefaultTimeout time.Duration
	MaxPending     int
	MaxQueue       int
}

// NewHostClient creates a HostClient with sensible production defaults
// (30s per request, at most 256 pending requests and 4096 queued calls).
func NewHostClient(opts ...HostClientOptions) *HostClient {
	c := &HostClient{
		pending:        make(map[string]*pendingCall),
		closedCh:       make(chan struct{}),
		defaultTimeout: 30 * time.Second,
		maxPending:     256,
		maxQueue:       4096,
	}
	for _, o := range opts {
		if o.DefaultTimeout > 0 {
			c.defaultTimeout = o.DefaultTimeout
		}
		if o.MaxPending > 0 {
			c.maxPending = o.MaxPending
		}
		if o.MaxQueue > 0 {
			c.maxQueue = o.MaxQueue
		}
	}
	return c
}

// DefaultTimeout returns the timeout applied to Request calls that do not
// specify one.
func (c *HostClient) DefaultTimeout() time.Duration { return c.defaultTimeout }

// Request queues a host call with a unique id and waits for its response.
func (c *HostClient) Request(method string, payload any) (json.RawMessage, error) {
	return c.RequestTimeout(method, payload, 0)
}

// RequestTimeout behaves like Request with an explicit timeout (zero uses the
// client default). On timeout the pending entry is removed; a late response
// is discarded.
func (c *HostClient) RequestTimeout(method string, payload any, timeout time.Duration) (json.RawMessage, error) {
	if strings.TrimSpace(method) == "" {
		return nil, errors.New("ykit: empty host method")
	}
	if timeout <= 0 {
		timeout = c.defaultTimeout
	}
	ch := make(chan HostResponse, 1)
	now := time.Now()
	id := fmt.Sprintf("r%d", c.seq.Add(1))

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrHostClosed
	}
	if len(c.pending) >= c.maxPending {
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: too many pending host calls (%d)", method, c.maxPending)
	}
	if len(c.queue) >= c.maxQueue {
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: host call queue full (%d)", method, c.maxQueue)
	}
	pc := &pendingCall{ch: ch, deadline: now.Add(timeout)}
	c.pending[id] = pc
	c.queue = append(c.queue, HostCall{ID: id, Method: method, Payload: payload})
	c.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var resp HostResponse
	select {
	case resp = <-ch:
	case <-timer.C:
		c.mu.Lock()
		if cur, ok := c.pending[id]; ok && cur == pc {
			delete(c.pending, id)
		}
		c.mu.Unlock()
		// A response may have raced with the timer.
		select {
		case resp = <-ch:
		default:
			return nil, fmt.Errorf("%s: timeout after %s", method, timeout)
		}
	case <-c.closedCh:
		return nil, ErrHostClosed
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("%s: %s", method, resp.Error)
	}
	if len(resp.Result) == 0 {
		return json.RawMessage("null"), nil
	}
	return resp.Result, nil
}

// Notify queues a fire-and-forget host call. It carries an empty id so the
// host does not keep a result for it, and never blocks.
func (c *HostClient) Notify(method string, payload any) {
	if strings.TrimSpace(method) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if len(c.queue) >= c.maxQueue {
		// Drop new notifications instead of growing without bound. Pending
		// Request calls are accounted for separately.
		return
	}
	c.queue = append(c.queue, HostCall{Method: method, Payload: payload})
}

// Log sends a host.log notification. level is one of debug|info|warn|error.
func (c *HostClient) Log(level, msg string) {
	if level == "" {
		level = "info"
	}
	c.Notify(MethodHostLog, map[string]any{"level": level, "msg": msg})
}

// DispatchResponses delivers the "responses" section of a poll payload to
// waiting Request callers. It never blocks and ignores unknown / duplicate
// ids and malformed payloads.
func (c *HostClient) DispatchResponses(raw json.RawMessage) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return
	}
	var payload struct {
		Responses []HostResponse `json:"responses"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	for _, resp := range payload.Responses {
		if resp.ID == "" {
			continue
		}
		pc, ok := c.pending[resp.ID]
		if !ok {
			continue
		}
		delete(c.pending, resp.ID)
		select {
		case pc.ch <- resp:
		default:
		}
	}
	// Opportunistically drop entries whose waiter already timed out (the
	// waiter normally removes them itself; this bounds memory if it has not
	// been scheduled yet).
	for id, pc := range c.pending {
		if now.After(pc.deadline) {
			delete(c.pending, id)
			select {
			case pc.ch <- HostResponse{ID: id, Error: "timeout"}:
			default:
			}
		}
	}
	c.mu.Unlock()
}

// Drain removes and returns all queued outbound calls. The result is never
// nil so JSON encodes "host":[] rather than null.
func (c *HostClient) Drain() []HostCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := c.queue
	c.queue = nil
	if calls == nil {
		calls = []HostCall{}
	}
	return calls
}

// Poll implements the plugin.poll handler: it consumes {"responses":[...]}
// (an empty / missing payload is accepted), delivers responses to waiters and
// drains the outbound queue into the standard response envelope.
func (c *HostClient) Poll(raw json.RawMessage) string {
	c.DispatchResponses(raw)
	calls := c.Drain()
	out, err := json.Marshal(struct {
		Host   []HostCall `json:"host"`
		Result string     `json:"result"`
	}{Host: calls, Result: "ok"})
	if err != nil {
		return `{"error":"encode poll response failed","host":[]}`
	}
	return string(out)
}

// Close wakes all waiting requests with ErrHostClosed, drops queued calls and
// rejects future requests. It is safe to call multiple times.
func (c *HostClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.closedCh)
	for id, pc := range c.pending {
		select {
		case pc.ch <- HostResponse{ID: id, Error: "host client closed"}:
		default:
		}
	}
	c.pending = make(map[string]*pendingCall)
	c.queue = nil
	c.mu.Unlock()
}

// Closed reports whether Close has been called.
func (c *HostClient) Closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Pending returns the number of in-flight Request calls (for tests / metrics).
func (c *HostClient) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// Queued returns the number of queued outbound calls (for tests / metrics).
func (c *HostClient) Queued() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue)
}

// GetConfig fetches the wzai framework config (host.getConfig).
func (c *HostClient) GetConfig() (json.RawMessage, error) {
	return c.Request(MethodHostGetConfig, map[string]any{})
}

// GetPluginConfig fetches this plugin's config map (host.getPluginConfig).
func (c *HostClient) GetPluginConfig() (json.RawMessage, error) {
	return c.Request(MethodHostGetPluginConfig, map[string]any{})
}

// APIRequest is the host.api payload.
type APIRequest struct {
	Adapter string `json:"adapter"`
	BotID   string `json:"bot_id"`
	Action  string `json:"action"`
	Params  any    `json:"params,omitempty"`
}

// APICall invokes a raw adapter bot action and unwraps {"result": <data>}
// when the host wraps OneBot data that way.
func (c *HostClient) APICall(adapter, botID, action string, params any) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	raw, err := c.Request(MethodHostAPI, APIRequest{Adapter: adapter, BotID: botID, Action: action, Params: params})
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &wrap); err == nil && len(wrap.Result) > 0 && string(wrap.Result) != "null" {
		return wrap.Result, nil
	}
	return raw, nil
}

// APICallTimeout is APICall with an explicit timeout.
func (c *HostClient) APICallTimeout(adapter, botID, action string, params any, timeout time.Duration) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	raw, err := c.RequestTimeout(MethodHostAPI, APIRequest{Adapter: adapter, BotID: botID, Action: action, Params: params}, timeout)
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &wrap); err == nil && len(wrap.Result) > 0 && string(wrap.Result) != "null" {
		return wrap.Result, nil
	}
	return raw, nil
}

// ScreenshotRequest is the host.screenshot payload.
type ScreenshotRequest struct {
	HTML           string `json:"html"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	FullPage       bool   `json:"full_page,omitempty"`
	Type           string `json:"type,omitempty"`
	Quality        int    `json:"quality,omitempty"`
	WaitUntil      string `json:"wait_until,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// ScreenshotResult is the host.screenshot result. Data is base64 encoded.
type ScreenshotResult struct {
	Data string `json:"data"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
}

// Decode returns the raw image bytes. A data: URL prefix is accepted and
// stripped when present.
func (r *ScreenshotResult) Decode() ([]byte, error) {
	if r == nil {
		return nil, errors.New("ykit: nil screenshot result")
	}
	data := strings.TrimSpace(r.Data)
	if data == "" {
		return nil, errors.New("ykit: empty screenshot data")
	}
	if idx := strings.Index(data, ","); strings.HasPrefix(data, "data:") && idx > 0 {
		data = data[idx+1:]
	}
	// Accept both standard and raw (unpadded) base64.
	if b, err := base64.StdEncoding.DecodeString(data); err == nil {
		return b, nil
	}
	b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(data, "="))
	if err != nil {
		return nil, fmt.Errorf("ykit: decode screenshot base64: %w", err)
	}
	return b, nil
}

// Screenshot renders HTML through the host browser and returns the image.
func (c *HostClient) Screenshot(req ScreenshotRequest) (*ScreenshotResult, error) {
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	raw, err := c.RequestTimeout(MethodHostScreenshot, req, timeout+15*time.Second)
	if err != nil {
		return nil, err
	}
	var out ScreenshotResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("host.screenshot: bad result: %w", err)
	}
	if out.Data == "" {
		return nil, errors.New("host.screenshot: empty image data")
	}
	if out.Mime == "" {
		out.Mime = "image/jpeg"
	}
	return &out, nil
}

// RuntimeBot is one bot entry of host.runtimeInfo.
type RuntimeBot struct {
	BotID    string `json:"bot_id"`
	Adapter  string `json:"adapter"`
	Nickname string `json:"nickname"`
	Online   bool   `json:"online"`
}

// RuntimePlugin is one plugin entry of host.runtimeInfo.
type RuntimePlugin struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	External bool   `json:"external"`
	Priority int    `json:"priority"`
}

// RuntimeInfo mirrors the host.runtimeInfo result.
type RuntimeInfo struct {
	Version         string          `json:"version"`
	UptimeSeconds   float64         `json:"uptime_seconds"`
	StartedAt       string          `json:"started_at"`
	Bots            []RuntimeBot    `json:"bots"`
	Plugins         []RuntimePlugin `json:"plugins"`
	PluginCount     int             `json:"plugin_count"`
	ExternalPlugins json.RawMessage `json:"external_plugins"`
	Adapters        json.RawMessage `json:"adapters"`
	Owners          json.RawMessage `json:"owners"`
	Admins          json.RawMessage `json:"admins"`
}

// RuntimeInfo calls host.runtimeInfo.
func (c *HostClient) RuntimeInfo() (*RuntimeInfo, error) {
	return c.RuntimeInfoTimeout(5 * time.Second)
}

// RuntimeInfoTimeout calls host.runtimeInfo with an explicit timeout.
func (c *HostClient) RuntimeInfoTimeout(timeout time.Duration) (*RuntimeInfo, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	raw, err := c.RequestTimeout(MethodHostRuntimeInfo, map[string]any{}, timeout)
	if err != nil {
		return nil, err
	}
	var out RuntimeInfo
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("host.runtimeInfo: bad result: %w", err)
	}
	if out.PluginCount == 0 && len(out.Plugins) > 0 {
		out.PluginCount = len(out.Plugins)
	}
	return &out, nil
}

// PluginTotal returns plugin_count (falling back to len(plugins)).
func (r *RuntimeInfo) PluginTotal() int {
	if r == nil {
		return 0
	}
	if r.PluginCount > 0 {
		return r.PluginCount
	}
	return len(r.Plugins)
}

// AdapterTotal counts the adapters field whether it is a number, list or map.
func (r *RuntimeInfo) AdapterTotal() int {
	if r == nil {
		return 0
	}
	return countJSON(r.Adapters)
}

// ExternalPluginTotal counts external_plugins whether it is a number, list or
// map.
func (r *RuntimeInfo) ExternalPluginTotal() int {
	if r == nil {
		return 0
	}
	return countJSON(r.ExternalPlugins)
}

func countJSON(raw json.RawMessage) int {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	var f float64
	if err := json.Unmarshal([]byte(s), &f); err == nil {
		return int(f)
	}
	var list []json.RawMessage
	if err := json.Unmarshal([]byte(s), &list); err == nil {
		return len(list)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err == nil {
		return len(m)
	}
	return 0
}

// Reply sends msg to the event's chat via host.reply and returns the sent
// message id (empty when the host does not report one).
func (c *HostClient) Reply(e *Event, msg *OutMessage) (string, error) {
	if e == nil {
		return "", errors.New("ykit: nil event")
	}
	raw, err := c.RequestTimeout(MethodHostReply, e.ReplyPayload(msg), 15*time.Second)
	if err != nil {
		return "", err
	}
	return parseMessageID(raw), nil
}

// ReplyText sends a plain text reply via host.reply.
func (c *HostClient) ReplyText(e *Event, text string) (string, error) {
	return c.Reply(e, TextMessage(text))
}

// SendTo explicitly sends msg to target using host.send.
func (c *HostClient) SendTo(adapter, botID string, target map[string]any, msg *OutMessage) (string, error) {
	if msg == nil {
		msg = TextMessage("")
	}
	raw, err := c.RequestTimeout(MethodHostSend, map[string]any{
		"adapter": adapter,
		"bot_id":  botID,
		"target":  target,
		"message": msg,
	}, 15*time.Second)
	if err != nil {
		return "", err
	}
	return parseMessageID(raw), nil
}

func parseMessageID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return ""
	}
	if id, ok := m["message_id"]; ok {
		return anyToString(id)
	}
	if inner, ok := m["result"].(map[string]any); ok {
		if id, ok := inner["message_id"]; ok {
			return anyToString(id)
		}
	}
	return ""
}
