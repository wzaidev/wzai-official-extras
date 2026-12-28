package main

import (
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

type webchatIncoming struct {
	ConversationID string          `json:"conversation_id"`
	SessionID      string          `json:"session_id"`
	UserID         string          `json:"user_id"`
	Username       string          `json:"username"`
	Nickname       string          `json:"nickname"`
	Text           string          `json:"text"`
	Content        string          `json:"content"`
	Message        json.RawMessage `json:"message"`
	MessageID      string          `json:"message_id"`
}

type wsClient struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	// default routing parameters supplied on the WebSocket URL.
	conversationID string
	userID         string
	username       string
}

func (w *wsClient) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return w.conn.WriteMessage(websocket.TextMessage, raw)
}

type wsHub struct {
	mu      sync.Mutex
	clients map[*wsClient]struct{}
}

func newWSHub() *wsHub {
	return &wsHub{clients: map[*wsClient]struct{}{}}
}

func (h *wsHub) add(c *wsClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

func (h *wsHub) remove(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

func (h *wsHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *wsHub) broadcast(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()
	for _, c := range clients {
		c.writeMu.Lock()
		err := c.conn.WriteMessage(websocket.TextMessage, raw)
		c.writeMu.Unlock()
		if err != nil {
			h.remove(c)
			_ = c.conn.Close()
		}
	}
}

func (h *wsHub) closeAll() {
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.clients = map[*wsClient]struct{}{}
	h.mu.Unlock()
	for _, c := range clients {
		_ = c.conn.Close()
	}
}

type webchatClient struct {
	cfg InstanceConfig

	onEvent func(EventPayload)
	onLog   func(msg string)

	httpClient *http.Client
	hub        *wsHub

	mu         sync.Mutex
	online     bool
	ln         net.Listener
	srv        *http.Server
	history    []map[string]any
	convByUser map[string]string
	seq        atomic.Int64
	done       chan struct{}
	stopOnce   sync.Once
}

const maxHistoryEntries = 200

func newWebchatClient(cfg InstanceConfig) *webchatClient {
	return &webchatClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		hub:        newWSHub(),
		convByUser: map[string]string{},
		done:       make(chan struct{}),
	}
}

func (c *webchatClient) log(msg string) {
	if c.onLog != nil {
		c.onLog(msg)
	}
}

func (c *webchatClient) nextID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), c.seq.Add(1))
}

func (c *webchatClient) startListener() error {
	addr := net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("webchat: listen %s: %w", addr, err)
	}
	c.ln = ln
	c.srv = &http.Server{Handler: c.handler(), ReadHeaderTimeout: 10 * time.Second}
	c.mu.Lock()
	c.online = true
	c.mu.Unlock()
	return nil
}

func (c *webchatClient) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", c.handleIndex)
	mux.HandleFunc("/api/health", c.handleHealth)
	mux.HandleFunc("/api/message", c.handleHTTPMessage)
	mux.HandleFunc("/api/send", c.handleHTTPMessage)
	mux.HandleFunc("/api/history", c.handleHistory)
	mux.HandleFunc("/ws", c.handleWS)
	return mux
}

func (c *webchatClient) serve() {
	if c.srv == nil || c.ln == nil {
		return
	}
	err := c.srv.Serve(c.ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		select {
		case <-c.done:
		default:
			c.log("webchat: server error: " + err.Error())
		}
	}
}

func (c *webchatClient) stop() {
	c.stopOnce.Do(func() {
		close(c.done)
		c.mu.Lock()
		c.online = false
		srv := c.srv
		c.mu.Unlock()
		c.hub.closeAll()
		if srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}
	})
}

func (c *webchatClient) IsOnline() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online
}

func (c *webchatClient) URL() string {
	return fmt.Sprintf("http://%s:%d", c.cfg.Host, c.cfg.Port)
}

func (c *webchatClient) authorized(r *http.Request) bool {
	if c.cfg.Token == "" {
		return true
	}
	token := ""
	if h := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(h), "bearer ") {
		token = strings.TrimSpace(h[7:])
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Webchat-Token"))
	}
	if token == "" {
		token = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(c.cfg.Token)) == 1
}

func (c *webchatClient) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(webchatIndexHTML))
}

func (c *webchatClient) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"ok":      true,
		"adapter": adapterName,
		"name":    c.cfg.Name,
		"online":  c.IsOnline(),
		"clients": c.hub.count(),
	})
}

func (c *webchatClient) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !c.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conv := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
	c.mu.Lock()
	out := make([]map[string]any, 0, len(c.history))
	for _, m := range c.history {
		if conv == "" || toStr(m["conversation_id"]) == conv {
			out = append(out, m)
		}
	}
	c.mu.Unlock()
	writeJSONResponse(w, http.StatusOK, map[string]any{"messages": out})
}

func (c *webchatClient) handleHTTPMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !c.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var inc webchatIncoming
	if err := json.Unmarshal(body, &inc); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	payload, conv, err := c.acceptIncoming(inc)
	if err != nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"ok":              true,
		"message_id":      payload.MessageID,
		"conversation_id": conv,
	})
}

func (c *webchatClient) handleWS(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin:     func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	wc := &wsClient{
		conn:           conn,
		conversationID: strings.TrimSpace(r.URL.Query().Get("conversation_id")),
		userID:         strings.TrimSpace(r.URL.Query().Get("user_id")),
		username:       strings.TrimSpace(r.URL.Query().Get("username")),
	}
	c.hub.add(wc)
	defer func() {
		c.hub.remove(wc)
		_ = conn.Close()
	}()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		text := strings.TrimSpace(string(raw))
		if text == "" {
			continue
		}
		var inc webchatIncoming
		if err := json.Unmarshal(raw, &inc); err != nil {
			inc = webchatIncoming{Text: string(raw)}
		}
		if inc.ConversationID == "" && inc.SessionID == "" {
			inc.ConversationID = wc.conversationID
		}
		if inc.UserID == "" {
			inc.UserID = wc.userID
		}
		if inc.Username == "" {
			inc.Username = wc.username
		}
		payload, conv, err := c.acceptIncoming(inc)
		if err != nil {
			_ = wc.writeJSON(map[string]any{"type": "error", "error": err.Error()})
			continue
		}
		_ = wc.writeJSON(map[string]any{
			"type":         "ack",
			"message_id":   payload.MessageID,
			"conversation": conv,
		})
	}
}

func parseIncomingSegments(inc webchatIncoming) ([]Segment, string, error) {
	text := strings.TrimSpace(inc.Text)
	if text == "" {
		text = strings.TrimSpace(inc.Content)
	}
	var segments []Segment
	if raw := strings.TrimSpace(string(inc.Message)); raw != "" && raw != "null" {
		if msg, err := parseOutgoingMessage(inc.Message); err == nil {
			segments = normalizeIncomingSegments(msg.Segments)
			if text == "" {
				text = flattenEventSegments(segments)
			}
		} else if text == "" {
			return nil, "", errors.New("webchat: bad message")
		}
	}
	if len(segments) == 0 {
		if text == "" {
			return nil, "", errors.New("webchat: text is required")
		}
		segments = []Segment{textSegment(text)}
	}
	if text == "" {
		text = flattenEventSegments(segments)
	}
	return segments, text, nil
}

func normalizeIncomingSegments(in []Segment) []Segment {
	out := make([]Segment, 0, len(in))
	for _, s := range in {
		switch s.Type {
		case "text", "at", "image", "reply":
			if s.Data == nil {
				s.Data = map[string]string{}
			}
			out = append(out, s)
		default:
			if s.Type != "" {
				out = append(out, textSegment("["+s.Type+"]"))
			}
		}
	}
	return out
}

func flattenEventSegments(segments []Segment) string {
	var b strings.Builder
	for _, s := range segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			name := s.Data["name"]
			if name == "" {
				name = s.Data["user_id"]
			}
			if name == "" {
				name = s.Data["qq"]
			}
			if name != "" {
				b.WriteString("@" + name)
			}
		case "image":
			b.WriteString("[image]")
		}
	}
	return b.String()
}

func (c *webchatClient) acceptIncoming(inc webchatIncoming) (EventPayload, string, error) {
	segments, text, err := parseIncomingSegments(inc)
	if err != nil {
		return EventPayload{}, "", err
	}
	conv := strings.TrimSpace(inc.ConversationID)
	if conv == "" {
		conv = strings.TrimSpace(inc.SessionID)
	}
	if conv == "" {
		conv = "default"
	}
	userID := strings.TrimSpace(inc.UserID)
	if userID == "" {
		userID = strings.TrimSpace(inc.Username)
	}
	if userID == "" {
		userID = "webchat-user"
	}
	nickname := strings.TrimSpace(inc.Nickname)
	if nickname == "" {
		nickname = strings.TrimSpace(inc.Username)
	}
	if nickname == "" {
		nickname = userID
	}
	msgID := strings.TrimSpace(inc.MessageID)
	if msgID == "" {
		msgID = c.nextID("wc")
	}
	now := time.Now().Unix()
	payload := EventPayload{
		Kind:        "message",
		Type:        "message.private",
		Adapter:     adapterName,
		BotID:       c.cfg.Name,
		Time:        now,
		MessageType: "private",
		UserID:      userID,
		MessageID:   msgID,
		RawMessage:  text,
		Text:        text,
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: nickname,
			Role:     "member",
		},
		Message: &Message{Segments: segments, Raw: text},
	}
	c.mu.Lock()
	c.convByUser[userID] = conv
	c.mu.Unlock()

	if c.onEvent != nil {
		c.onEvent(payload)
	}
	c.appendHistory(map[string]any{
		"type":            "message",
		"from":            "user",
		"adapter":         adapterName,
		"bot_id":          c.cfg.Name,
		"conversation_id": conv,
		"user_id":         userID,
		"nickname":        nickname,
		"message_id":      msgID,
		"text":            text,
		"message":         map[string]any{"segments": segments, "raw_message": text},
		"time":            now,
		"sender":          map[string]any{"user_id": userID, "nickname": nickname, "role": "member"},
	})
	c.hub.broadcast(map[string]any{
		"type":            "user_message",
		"from":            "user",
		"adapter":         adapterName,
		"conversation_id": conv,
		"user_id":         userID,
		"nickname":        nickname,
		"message_id":      msgID,
		"text":            text,
		"message":         map[string]any{"segments": segments, "raw_message": text},
		"time":            now,
	})
	return payload, conv, nil
}

func (c *webchatClient) appendHistory(entry map[string]any) {
	c.mu.Lock()
	if len(c.history) >= maxHistoryEntries {
		copy(c.history, c.history[1:])
		c.history = c.history[:len(c.history)-1]
	}
	c.history = append(c.history, entry)
	c.mu.Unlock()
}

func (c *webchatClient) conversationForUser(userID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.convByUser[userID]
}

func (c *webchatClient) sendReply(target MessageTarget, m *Message, messageID string) *SentMessage {
	now := time.Now().Unix()
	conv := strings.TrimSpace(target.GroupID)
	if conv == "" {
		conv = c.conversationForUser(strings.TrimSpace(target.UserID))
	}
	text := MessageText(m)
	if text == "" {
		text = flattenEventSegments(m.Segments)
	}
	if messageID == "" {
		messageID = c.nextID("wb")
	}
	msg := map[string]any{
		"type":            "message",
		"from":            "bot",
		"adapter":         adapterName,
		"bot_id":          c.cfg.Name,
		"conversation_id": conv,
		"user_id":         strings.TrimSpace(target.UserID),
		"target":          target,
		"message_id":      messageID,
		"text":            text,
		"message":         map[string]any{"segments": m.Segments, "raw_message": m.Raw},
		"time":            now,
		"sender":          map[string]any{"user_id": c.cfg.Name, "nickname": c.cfg.Name, "role": "member"},
	}
	c.hub.broadcast(msg)
	c.appendHistory(msg)
	return &SentMessage{MessageID: messageID}
}

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const webchatIndexHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>wzai WebChat</title>
<style>
body { font-family: system-ui, sans-serif; margin: 0; background: #f4f6f8; color: #1f2933; }
main { max-width: 760px; margin: 0 auto; padding: 20px; }
#log { background: #fff; border: 1px solid #d9e2ec; border-radius: 8px; height: 60vh; overflow: auto; padding: 12px; }
.msg { margin: 8px 0; padding: 8px 10px; border-radius: 8px; max-width: 80%; white-space: pre-wrap; }
.user { background: #e3f2fd; margin-left: auto; }
.bot { background: #eef2f6; }
form { display: flex; gap: 8px; margin-top: 12px; }
input, button { padding: 8px 10px; font-size: 14px; }
input[type=text] { flex: 1; }
</style>
</head>
<body>
<main>
<h1>wzai WebChat</h1>
<div style="display:flex;gap:8px;margin-bottom:8px">
<input id="conv" type="text" value="default" placeholder="conversation">
<input id="user" type="text" value="web-user" placeholder="user">
<input id="token" type="password" placeholder="token (if configured)">
</div>
<div id="log"></div>
<form id="form">
<input id="text" type="text" placeholder="Type a message..." autocomplete="off">
<button type="submit">Send</button>
</form>
</main>
<script>
const log = document.getElementById('log');
function add(text, cls) {
  const d = document.createElement('div');
  d.className = 'msg ' + cls;
  d.textContent = text;
  log.appendChild(d);
  log.scrollTop = log.scrollHeight;
}
let ws = null;
function connect() {
  const conv = document.getElementById('conv').value || 'default';
  const user = document.getElementById('user').value || 'web-user';
  const token = document.getElementById('token').value;
  const proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
  const params = new URLSearchParams({ conversation_id: conv, user_id: user, username: user });
  if (token) params.set('token', token);
  ws = new WebSocket(proto + location.host + '/ws?' + params.toString());
  ws.onmessage = (e) => {
    try {
      const m = JSON.parse(e.data);
      if (m.type === 'message') add((m.from === 'bot' ? 'bot: ' : '') + (m.text || ''), m.from === 'bot' ? 'bot' : 'user');
    } catch (_) {}
  };
  ws.onclose = () => setTimeout(connect, 1500);
}
connect();
document.getElementById('form').onsubmit = (e) => {
  e.preventDefault();
  const input = document.getElementById('text');
  const text = input.value.trim();
  if (!text || !ws || ws.readyState !== 1) return;
  ws.send(JSON.stringify({ text, conversation_id: document.getElementById('conv').value || 'default', user_id: document.getElementById('user').value || 'web-user', username: document.getElementById('user').value || 'web-user' }));
  add(text, 'user');
  input.value = '';
};
</script>
</body>
</html>`
