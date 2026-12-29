package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

type apiResp struct {
	status  string
	retcode int
	data    json.RawMessage
	msg     string
}

type onebotSession struct {
	runtime  *onebotRuntime
	botID    string
	nickname string

	role     string
	canEvent bool
	canAPI   bool

	ws         *websocket.Conn
	writeMu    sync.Mutex
	pendingMu  sync.Mutex
	pending    map[string]chan apiResp
	echoSeq    atomic.Uint64
	done       chan struct{}
	closeOnce  sync.Once
	httpClient *http.Client
}

func newOnebotSession(rt *onebotRuntime, ws *websocket.Conn) *onebotSession {
	return &onebotSession{
		runtime:    rt,
		ws:         ws,
		role:       "universal",
		canEvent:   true,
		canAPI:     true,
		pending:    map[string]chan apiResp{},
		done:       make(chan struct{}),
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func (s *onebotSession) close() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.writeMu.Lock()
		ws := s.ws
		s.writeMu.Unlock()
		if ws != nil {
			_ = ws.Close()
		}
		s.failPending()
	})
}

func (s *onebotSession) failPending() {
	s.pendingMu.Lock()
	pending := s.pending
	s.pending = map[string]chan apiResp{}
	s.pendingMu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- apiResp{status: "failed", retcode: -1, msg: "connection closed"}:
		default:
		}
	}
}

func (s *onebotSession) callAction(ctx context.Context, action string, params map[string]any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if params == nil {
		params = map[string]any{}
	}
	var resp apiResp
	var err error
	if s.ws != nil {
		resp, err = s.callWS(ctx, action, params)
	} else {
		resp, err = s.callHTTP(ctx, action, params)
	}
	if err != nil {
		return err
	}
	if resp.status == "failed" || (resp.retcode != 0 && resp.status != "ok") {
		msg := resp.msg
		if msg == "" {
			msg = fmt.Sprintf("status=%s retcode=%d", resp.status, resp.retcode)
		}
		return fmt.Errorf("aiocqhttp: action %s failed: %s", action, msg)
	}
	if out != nil && len(resp.data) > 0 && string(resp.data) != "null" {
		if err := json.Unmarshal(resp.data, out); err != nil {
			return fmt.Errorf("aiocqhttp: decode %s result: %w", action, err)
		}
	}
	return nil
}

func (s *onebotSession) callWS(ctx context.Context, action string, params map[string]any) (apiResp, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	echo := fmt.Sprintf("ob%d", s.echoSeq.Add(1))
	ch := make(chan apiResp, 1)
	s.pendingMu.Lock()
	s.pending[echo] = ch
	s.pendingMu.Unlock()
	defer func() {
		s.pendingMu.Lock()
		delete(s.pending, echo)
		s.pendingMu.Unlock()
	}()
	raw, err := json.Marshal(map[string]any{"action": action, "params": params, "echo": echo})
	if err != nil {
		return apiResp{}, err
	}
	s.writeMu.Lock()
	err = s.ws.WriteMessage(websocket.TextMessage, raw)
	s.writeMu.Unlock()
	if err != nil {
		return apiResp{}, err
	}
	select {
	case r := <-ch:
		return r, nil
	case <-ctx.Done():
		return apiResp{}, fmt.Errorf("aiocqhttp: action %s: %w", action, ctx.Err())
	case <-s.done:
		return apiResp{}, errors.New("aiocqhttp: connection closed")
	}
}

func (s *onebotSession) callHTTP(ctx context.Context, action string, params map[string]any) (apiResp, error) {
	apiBase := strings.TrimRight(s.runtime.cfg.APIBaseURL, "/")
	if apiBase == "" {
		return apiResp{}, errors.New("aiocqhttp: api_base_url is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := json.Marshal(params)
	if err != nil {
		return apiResp{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/"+action, bytes.NewReader(raw))
	if err != nil {
		return apiResp{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.runtime.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.runtime.cfg.Token)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return apiResp{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiResp{}, fmt.Errorf("aiocqhttp: HTTP %s HTTP %d: %s", action, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Status  string          `json:"status"`
		Retcode int             `json:"retcode"`
		Data    json.RawMessage `json:"data"`
		Msg     string          `json:"msg"`
		Wording string          `json:"wording"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return apiResp{}, fmt.Errorf("aiocqhttp: decode HTTP %s: %w", action, err)
	}
	msg := out.Msg
	if msg == "" {
		msg = out.Wording
	}
	return apiResp{status: out.Status, retcode: out.Retcode, data: out.Data, msg: msg}, nil
}

func (s *onebotSession) handleRaw(raw []byte) {
	if s.runtime.isStopping() {
		return
	}
	var probe struct {
		Echo string `json:"echo"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return
	}
	if probe.Echo != "" {
		var resp struct {
			Status  string          `json:"status"`
			Retcode int             `json:"retcode"`
			Data    json.RawMessage `json:"data"`
			Msg     string          `json:"msg"`
			Wording string          `json:"wording"`
			Echo    string          `json:"echo"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			return
		}
		s.pendingMu.Lock()
		ch := s.pending[resp.Echo]
		delete(s.pending, resp.Echo)
		s.pendingMu.Unlock()
		if ch != nil {
			msg := resp.Msg
			if msg == "" {
				msg = resp.Wording
			}
			select {
			case ch <- apiResp{status: resp.Status, retcode: resp.Retcode, data: resp.Data, msg: msg}:
			default:
			}
		}
		return
	}
	if !s.canEvent {
		return
	}
	payload := convertOnebotEvent(raw, s.botID, time.Now().Unix())
	if payload != nil {
		s.runtime.handleOnebotPayload(s, *payload)
	}
}

func (s *onebotSession) readLoop() error {
	for {
		_, raw, err := s.ws.ReadMessage()
		if err != nil {
			return err
		}
		s.handleRaw(raw)
	}
}

// ---------- runtime ----------

type onebotRuntime struct {
	cfg InstanceConfig
	a   *pluginAdapter

	mu       sync.Mutex
	sessions map[*onebotSession]struct{}
	primary  *onebotSession
	stopping bool

	memberMu    sync.Mutex
	memberCache map[string]onebotMemberCacheEntry

	sseMu      sync.Mutex
	sseClients map[chan []byte]struct{}

	ln       net.Listener
	srv      *http.Server
	done     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func newOnebotRuntime(cfg InstanceConfig, a *pluginAdapter) *onebotRuntime {
	return &onebotRuntime{
		cfg:         cfg,
		a:           a,
		sessions:    map[*onebotSession]struct{}{},
		memberCache: map[string]onebotMemberCacheEntry{},
		sseClients:  map[chan []byte]struct{}{},
		done:        make(chan struct{}),
	}
}

func (r *onebotRuntime) log(msg string) { r.a.emitLog(msg) }

func (r *onebotRuntime) isStopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopping
}

func (r *onebotRuntime) isOnline() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions) > 0
}

func (r *onebotRuntime) primaryInfo() (botID, nickname string, online bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.primary != nil {
		return r.primary.botID, r.primary.nickname, len(r.sessions) > 0
	}
	return "", "", len(r.sessions) > 0
}

func (r *onebotRuntime) anySession() *onebotSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.primary != nil {
		if _, ok := r.sessions[r.primary]; ok {
			return r.primary
		}
	}
	for s := range r.sessions {
		return s
	}
	return nil
}

func (r *onebotRuntime) registerSession(s *onebotSession, botID, nickname string) {
	s.botID = botID
	s.nickname = nickname
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		s.close()
		return
	}
	r.sessions[s] = struct{}{}
	r.primary = s
	r.mu.Unlock()
	r.a.registerSession(s)
	r.a.emitBotConnected(botID, nickname)
}

func (r *onebotRuntime) unregisterSession(s *onebotSession, reason string, emit bool) {
	r.mu.Lock()
	_, existed := r.sessions[s]
	delete(r.sessions, s)
	if r.primary == s {
		r.primary = nil
		for other := range r.sessions {
			r.primary = other
			break
		}
	}
	stopping := r.stopping
	r.mu.Unlock()
	r.a.unregisterSession(s)
	if existed && emit && !stopping {
		r.a.emitBotDisconnected(s.botID, reason)
	}
	s.close()
}

func (r *onebotRuntime) start() error {
	switch r.cfg.Protocol {
	case protocolWS:
		r.wg.Add(1)
		go r.runForward()
		return nil
	case protocolWSReverse:
		ln, err := net.Listen("tcp", net.JoinHostPort(r.cfg.Host, strconv.Itoa(r.cfg.Port)))
		if err != nil {
			return fmt.Errorf("aiocqhttp: listen %s: %w", net.JoinHostPort(r.cfg.Host, strconv.Itoa(r.cfg.Port)), err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc(r.cfg.Path, r.handleReverseWS)
		r.ln = ln
		r.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			if err := r.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !r.isStopping() {
				r.log("aiocqhttp: reverse ws server error: " + err.Error())
			}
		}()
		return nil
	case protocolHTTP:
		ln, err := net.Listen("tcp", net.JoinHostPort(r.cfg.Host, strconv.Itoa(r.cfg.Port)))
		if err != nil {
			return fmt.Errorf("aiocqhttp: listen %s: %w", net.JoinHostPort(r.cfg.Host, strconv.Itoa(r.cfg.Port)), err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc(r.cfg.Path, r.handleHTTPEvent)
		if r.cfg.SSEPath != "" && r.cfg.SSEPath != r.cfg.Path {
			mux.HandleFunc(r.cfg.SSEPath, r.handleEventsSSE)
		}
		r.ln = ln
		r.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		r.wg.Add(2)
		go func() {
			defer r.wg.Done()
			if err := r.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !r.isStopping() {
				r.log("aiocqhttp: http event server error: " + err.Error())
			}
		}()
		go func() {
			defer r.wg.Done()
			r.initHTTP()
		}()
		return nil
	}
	return fmt.Errorf("aiocqhttp: unsupported protocol %q", r.cfg.Protocol)
}

func (r *onebotRuntime) stop(reason string) {
	r.stopOnce.Do(func() {
		r.mu.Lock()
		r.stopping = true
		sessions := make([]*onebotSession, 0, len(r.sessions))
		for s := range r.sessions {
			sessions = append(sessions, s)
		}
		r.sessions = map[*onebotSession]struct{}{}
		r.primary = nil
		srv := r.srv
		r.mu.Unlock()
		close(r.done)
		if srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = srv.Shutdown(ctx)
			cancel()
		}
		for _, s := range sessions {
			r.a.unregisterSession(s)
			if s.botID != "" {
				r.a.emitBotDisconnected(s.botID, reason)
			}
			s.close()
		}
		done := make(chan struct{})
		go func() {
			r.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})
}

func (r *onebotRuntime) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-r.done:
		return false
	case <-t.C:
		return true
	}
}

func (r *onebotRuntime) forwardURL() string {
	host := r.cfg.Host
	if strings.HasPrefix(host, "ws://") || strings.HasPrefix(host, "wss://") {
		return strings.TrimRight(host, "/") + normalizePath(r.cfg.Path)
	}
	return fmt.Sprintf("ws://%s:%d%s", host, r.cfg.Port, normalizePath(r.cfg.Path))
}

func (r *onebotRuntime) forwardHeader() http.Header {
	h := http.Header{}
	for k, v := range r.cfg.Headers {
		h.Set(k, v)
	}
	if r.cfg.Token != "" {
		h.Set("Authorization", "Bearer "+r.cfg.Token)
	}
	return h
}

func (r *onebotRuntime) runForward() {
	defer r.wg.Done()
	reconnect := true
	if r.cfg.Reconnect != nil {
		reconnect = *r.cfg.Reconnect
	}
	delay := time.Duration(r.cfg.ReconnectInterval) * time.Millisecond
	if delay <= 0 {
		delay = 3 * time.Second
	}
	attempts := 0
	for {
		if r.isStopping() {
			return
		}
		err := r.connectForwardOnce()
		if r.isStopping() {
			return
		}
		if err != nil {
			r.log("aiocqhttp: forward connection failed: " + err.Error())
		}
		if !reconnect {
			return
		}
		attempts++
		if r.cfg.MaxReconnectAttempts > 0 && attempts >= r.cfg.MaxReconnectAttempts {
			r.log("aiocqhttp: max reconnect attempts reached")
			return
		}
		if !r.sleep(delay) {
			return
		}
	}
}

func (r *onebotRuntime) connectForwardOnce() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-r.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	wsURL := r.forwardURL()
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 10 * time.Second
	ws, _, err := dialer.DialContext(ctx, wsURL, r.forwardHeader())
	if err != nil {
		return fmt.Errorf("dial %s: %w", wsURL, err)
	}
	sess := newOnebotSession(r, ws)
	readErr := make(chan error, 1)
	go func() { readErr <- sess.readLoop() }()

	botID, nickname := r.loginInfo(sess, "")
	r.registerSession(sess, botID, nickname)

	err = <-readErr
	reason := "connection closed"
	if err != nil {
		reason = err.Error()
	}
	r.unregisterSession(sess, reason, true)
	return err
}

func (r *onebotRuntime) loginInfo(sess *onebotSession, fallbackID string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var login struct {
		UserID   int64  `json:"user_id"`
		Nickname string `json:"nickname"`
	}
	err := sess.callAction(ctx, "get_login_info", nil, &login)
	if err == nil && login.UserID != 0 {
		return strconv.FormatInt(login.UserID, 10), login.Nickname
	}
	if err != nil {
		r.log("aiocqhttp: get_login_info failed: " + err.Error())
	}
	botID := strings.TrimSpace(fallbackID)
	if botID == "" {
		botID = strings.TrimSpace(r.cfg.SelfID)
	}
	if botID == "" {
		botID = r.cfg.Name
	}
	return botID, login.Nickname
}

// ---------- reverse WebSocket server ----------

var onebotUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(*http.Request) bool { return true },
}

func onebotAuthorized(token string, r *http.Request) bool {
	if token == "" {
		return true
	}
	candidate := ""
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		lower := strings.ToLower(h)
		if strings.HasPrefix(lower, "bearer ") {
			candidate = strings.TrimSpace(h[7:])
		} else if strings.HasPrefix(lower, "token ") {
			candidate = strings.TrimSpace(h[6:])
		} else {
			candidate = h
		}
	}
	if candidate == "" {
		candidate = strings.TrimSpace(r.URL.Query().Get("access_token"))
	}
	if candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1
}

func (r *onebotRuntime) handleReverseWS(w http.ResponseWriter, req *http.Request) {
	if r.isStopping() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !onebotAuthorized(r.cfg.Token, req) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ws, err := onebotUpgrader.Upgrade(w, req, nil)
	if err != nil {
		return
	}
	selfIDHeader := strings.TrimSpace(req.Header.Get("X-Self-ID"))
	role := strings.ToLower(strings.TrimSpace(req.Header.Get("X-Client-Role")))
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.serveReverseConn(ws, selfIDHeader, role)
	}()
}

func (r *onebotRuntime) serveReverseConn(ws *websocket.Conn, selfIDHeader, role string) {
	sess := newOnebotSession(r, ws)
	switch role {
	case "event":
		sess.role = "event"
		sess.canEvent = true
		sess.canAPI = false
	case "api":
		sess.role = "api"
		sess.canEvent = false
		sess.canAPI = true
	default:
		sess.role = "universal"
		sess.canEvent = true
		sess.canAPI = true
	}
	readErr := make(chan error, 1)
	go func() { readErr <- sess.readLoop() }()

	var botID, nickname string
	if sess.canAPI {
		botID, nickname = r.loginInfo(sess, selfIDHeader)
	} else {
		botID = strings.TrimSpace(selfIDHeader)
		if botID == "" {
			botID = strings.TrimSpace(r.cfg.SelfID)
		}
		if botID == "" {
			botID = r.cfg.Name
		}
		nickname = ""
	}
	r.registerSession(sess, botID, nickname)

	err := <-readErr
	reason := "connection closed"
	if err != nil {
		reason = err.Error()
	}
	r.unregisterSession(sess, reason, true)
}

// ---------- HTTP event server ----------

func (r *onebotRuntime) initHTTP() {
	sess := newOnebotSession(r, nil)
	botID, nickname := r.loginInfo(sess, "")
	if r.isStopping() {
		sess.close()
		return
	}
	r.registerSession(sess, botID, nickname)
}

func (r *onebotRuntime) handleHTTPEvent(w http.ResponseWriter, req *http.Request) {
	if r.isStopping() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if req.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !onebotAuthorized(r.cfg.Token, req) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, 4<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !verifyOnebotSignature(r.cfg.Secret, body, req.Header.Get("X-Signature")) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !json.Valid(body) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.broadcastSSE(body)
	fallback := r.cfg.SelfID
	if fallback == "" {
		fallback = r.cfg.Name
	}
	if payload := convertOnebotEvent(body, fallback, time.Now().Unix()); payload != nil {
		if sess := r.anySession(); sess != nil {
			r.handleOnebotPayload(sess, *payload)
		} else {
			r.a.emitEvent(*payload)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func normalizePath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}
