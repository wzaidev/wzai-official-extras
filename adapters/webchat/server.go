package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
	Attachments    []Attachment    `json:"attachments,omitempty"`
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

type sseSubscriber struct {
	ch chan []byte
}

type wsHub struct {
	mu      sync.Mutex
	clients map[*wsClient]struct{}
	sse     map[*sseSubscriber]struct{}
}

func newWSHub() *wsHub {
	return &wsHub{clients: map[*wsClient]struct{}{}, sse: map[*sseSubscriber]struct{}{}}
}

func (h *wsHub) subscribeSSE() *sseSubscriber {
	sub := &sseSubscriber{ch: make(chan []byte, 32)}
	h.mu.Lock()
	h.sse[sub] = struct{}{}
	h.mu.Unlock()
	return sub
}

func (h *wsHub) unsubscribeSSE(sub *sseSubscriber) {
	h.mu.Lock()
	delete(h.sse, sub)
	h.mu.Unlock()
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
	subs := make([]*sseSubscriber, 0, len(h.sse))
	for s := range h.sse {
		subs = append(subs, s)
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
	for _, s := range subs {
		select {
		case s.ch <- raw:
		default:
		}
	}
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

func (h *wsHub) closeAll() {
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.clients = map[*wsClient]struct{}{}
	h.sse = map[*sseSubscriber]struct{}{}
	h.mu.Unlock()
	for _, c := range clients {
		_ = c.conn.Close()
	}
}

type webchatStoredAttachment struct {
	Attachment Attachment
	Data       []byte
	Path       string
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

	persistMu   sync.Mutex
	attMu       sync.Mutex
	attachments map[string]webchatStoredAttachment
	attOrder    []string
	attTotal    int64
}

const maxHistoryEntries = 200

func (c *webchatClient) maxHistory() int {
	if c.cfg.MaxHistory > 0 {
		return c.cfg.MaxHistory
	}
	return maxHistoryEntries
}

func newWebchatClient(cfg InstanceConfig) *webchatClient {
	c := &webchatClient{
		cfg:         cfg,
		httpClient:  &http.Client{Timeout: 15 * time.Second},
		hub:         newWSHub(),
		convByUser:  map[string]string{},
		attachments: map[string]webchatStoredAttachment{},
		done:        make(chan struct{}),
	}
	c.loadHistory()
	return c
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
	mux.HandleFunc("/api/upload", c.handleUpload)
	mux.HandleFunc("/api/attachments/", c.handleAttachmentDownload)
	mux.HandleFunc("/api/events", c.handleSSE)
	mux.HandleFunc("/api/stream", c.handleSSE)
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

func (c *webchatClient) loadHistory() {
	path := strings.TrimSpace(c.cfg.HistoryPath)
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		return
	}
	limit := c.maxHistory()
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	c.history = entries
}

func (c *webchatClient) persistHistory(entries []map[string]any) {
	path := strings.TrimSpace(c.cfg.HistoryPath)
	if path == "" {
		return
	}
	c.persistMu.Lock()
	defer c.persistMu.Unlock()
	raw, err := json.Marshal(entries)
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		c.log("webchat: create history dir failed: " + err.Error())
		return
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		c.log("webchat: create history temp failed: " + err.Error())
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		c.log("webchat: write history failed: " + err.Error())
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		c.log("webchat: close history temp failed: " + err.Error())
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		c.log("webchat: replace history failed: " + err.Error())
	}
}

func (c *webchatClient) storeAttachment(name, mimeType string, data []byte) (Attachment, error) {
	if len(data) == 0 {
		return Attachment{}, errors.New("webchat: attachment is empty")
	}
	maxBytes := c.cfg.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	if int64(len(data)) > maxBytes {
		return Attachment{}, fmt.Errorf("webchat: attachment size %d exceeds max_upload_bytes %d", len(data), maxBytes)
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = http.DetectContentType(data)
	}
	if strings.TrimSpace(name) == "" {
		name = "attachment"
	}
	safeName := filepath.Base(strings.ReplaceAll(strings.ReplaceAll(name, "\\", "_"), "/", "_"))
	id := c.nextID("att")
	att := Attachment{
		ID:   id,
		URL:  "/api/attachments/" + id,
		Name: safeName,
		Mime: mimeType,
		Size: int64(len(data)),
	}
	stored := webchatStoredAttachment{Attachment: att, Data: data}
	if dir := strings.TrimSpace(c.cfg.MediaDir); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err == nil {
			path := filepath.Join(dir, id)
			tmp, err := os.CreateTemp(dir, id+"-*.tmp")
			if err == nil {
				tmpName := tmp.Name()
				if _, werr := tmp.Write(data); werr == nil {
					if cerr := tmp.Close(); cerr == nil && os.Rename(tmpName, path) == nil {
						stored.Path = path
						att.File = path
					} else {
						_ = os.Remove(tmpName)
					}
				} else {
					_ = tmp.Close()
					_ = os.Remove(tmpName)
				}
			}
		} else {
			c.log("webchat: create media dir failed: " + err.Error())
		}
	}
	c.attMu.Lock()
	c.attachments[id] = stored
	c.attOrder = append(c.attOrder, id)
	c.attTotal += int64(len(data))
	maxStored := maxBytes * 4
	if maxStored < maxBytes {
		maxStored = maxBytes
	}
	for len(c.attOrder) > 64 || (c.attTotal > maxStored && len(c.attOrder) > 1) {
		oldID := c.attOrder[0]
		c.attOrder = c.attOrder[1:]
		if old, ok := c.attachments[oldID]; ok {
			delete(c.attachments, oldID)
			c.attTotal -= int64(len(old.Data))
			if old.Path != "" {
				_ = os.Remove(old.Path)
			}
		}
	}
	c.attMu.Unlock()
	return att, nil
}

func (c *webchatClient) getAttachment(id string) (webchatStoredAttachment, bool) {
	c.attMu.Lock()
	defer c.attMu.Unlock()
	stored, ok := c.attachments[id]
	if ok && len(stored.Data) == 0 && stored.Path != "" {
		if raw, err := os.ReadFile(stored.Path); err == nil {
			stored.Data = raw
		}
	}
	return stored, ok
}

func (c *webchatClient) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !c.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	maxBytes := c.cfg.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "bad multipart upload"})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		file, header, err = r.FormFile("attachment")
	}
	if err != nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": "file or attachment field is required"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		writeJSONResponse(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "attachment too large"})
		return
	}
	mimeType := ""
	if header != nil {
		mimeType = header.Header.Get("Content-Type")
	}
	att, err := c.storeAttachment(header.Filename, mimeType, data)
	if err != nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"ok":            true,
		"attachment":    att,
		"attachment_id": att.ID,
		"url":           att.URL,
	})
}

func (c *webchatClient) handleAttachmentDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !c.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/attachments/"))
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	stored, ok := c.getAttachment(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" || r.URL.Query().Get("download") == "true" {
		disposition = "attachment"
	}
	if cd := mime.FormatMediaType(disposition, map[string]string{"filename": stored.Attachment.Name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.Header().Set("Content-Type", stored.Attachment.Mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(stored.Data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(stored.Data)
	}
}

func (c *webchatClient) handleSSE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !c.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	sub := c.hub.subscribeSSE()
	defer c.hub.unsubscribeSSE(sub)
	_, _ = w.Write([]byte("event: connected\ndata: {\"ok\":true}\n\n"))
	flusher.Flush()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-c.done:
			return
		case raw := <-sub.ch:
			var probe struct {
				Type string `json:"type"`
			}
			eventName := "message"
			if json.Unmarshal(raw, &probe) == nil && probe.Type != "" {
				eventName = probe.Type
			}
			_, _ = w.Write([]byte("event: " + eventName + "\ndata: " + string(raw) + "\n\n"))
			flusher.Flush()
		case <-ticker.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			flusher.Flush()
		}
	}
}

func (c *webchatClient) deleteHistoryMessage(messageID string) bool {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false
	}
	c.mu.Lock()
	out := make([]map[string]any, 0, len(c.history))
	conv := ""
	deleted := false
	for _, entry := range c.history {
		if toStr(entry["message_id"]) == messageID {
			deleted = true
			if conv == "" {
				conv = toStr(entry["conversation_id"])
			}
			continue
		}
		out = append(out, entry)
	}
	c.history = out
	snapshot := append([]map[string]any(nil), out...)
	c.mu.Unlock()
	if deleted {
		c.persistHistory(snapshot)
		c.hub.broadcast(map[string]any{
			"type":            "message_deleted",
			"adapter":         adapterName,
			"conversation_id": conv,
			"message_id":      messageID,
			"time":            time.Now().Unix(),
		})
	}
	return deleted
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

func (c *webchatClient) parseIncomingSegments(inc webchatIncoming) ([]Segment, string, error) {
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
	for _, att := range inc.Attachments {
		seg := c.incomingAttachmentSegment(att)
		segments = append(segments, seg)
	}
	if len(segments) > 0 {
		for i := range segments {
			if segments[i].Attach != nil && len(segments[i].Attach.Data) > 0 {
				att := *segments[i].Attach
				stored, err := c.storeAttachment(att.Name, att.Mime, att.Data)
				if err == nil {
					att.ID = stored.ID
					att.URL = stored.URL
					att.Name = stored.Name
					att.Mime = stored.Mime
					att.Size = stored.Size
					att.Data = nil
					if att.File != "" && strings.HasPrefix(att.File, "/") && !strings.Contains(att.File, "/api/") {
						att.File = ""
					}
					segments[i].Attach = &att
					if segments[i].Data == nil {
						segments[i].Data = map[string]string{}
					}
					if att.ID != "" {
						segments[i].Data["id"] = att.ID
					}
					if att.URL != "" {
						segments[i].Data["url"] = att.URL
					}
					if att.Name != "" {
						segments[i].Data["name"] = att.Name
					}
				} else {
					return nil, "", err
				}
			}
		}
	}
	hasText := false
	for _, s := range segments {
		if s.Type == "text" || s.Type == "at" {
			hasText = true
			break
		}
	}
	if text != "" && !hasText {
		segments = append([]Segment{textSegment(text)}, segments...)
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

func (c *webchatClient) incomingAttachmentSegment(att Attachment) Segment {
	attCopy := att
	if len(attCopy.Data) > 0 {
		if stored, err := c.storeAttachment(attCopy.Name, attCopy.Mime, attCopy.Data); err == nil {
			attCopy.ID = stored.ID
			attCopy.URL = stored.URL
			attCopy.Name = stored.Name
			attCopy.Mime = stored.Mime
			attCopy.Size = stored.Size
			attCopy.Data = nil
		}
	}
	typ := "file"
	mimeLower := strings.ToLower(attCopy.Mime)
	switch {
	case strings.HasPrefix(mimeLower, "image/"):
		typ = "image"
	case strings.HasPrefix(mimeLower, "audio/"):
		typ = "audio"
	case strings.HasPrefix(mimeLower, "video/"):
		typ = "video"
	}
	data := map[string]string{}
	if attCopy.ID != "" {
		data["id"] = attCopy.ID
	}
	if attCopy.URL != "" {
		data["url"] = attCopy.URL
	}
	if attCopy.Name != "" {
		data["name"] = attCopy.Name
		data["file"] = attCopy.Name
	}
	if attCopy.Mime != "" {
		data["mime"] = attCopy.Mime
	}
	return Segment{Type: typ, Data: data, Attach: &attCopy}
}

func normalizeIncomingSegments(in []Segment) []Segment {
	out := make([]Segment, 0, len(in))
	for _, s := range in {
		switch s.Type {
		case "text", "at", "image", "reply", "file", "audio", "video", "record", "face":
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
		case "file":
			b.WriteString("[file]")
		case "audio", "record":
			b.WriteString("[audio]")
		case "video":
			b.WriteString("[video]")
		case "face":
			b.WriteString("[face]")
		}
	}
	return b.String()
}

func (c *webchatClient) acceptIncoming(inc webchatIncoming) (EventPayload, string, error) {
	segments, text, err := c.parseIncomingSegments(inc)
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
	limit := c.maxHistory()
	c.mu.Lock()
	if len(c.history) >= limit {
		drop := len(c.history) - limit + 1
		c.history = append([]map[string]any(nil), c.history[drop:]...)
	}
	c.history = append(c.history, entry)
	snapshot := append([]map[string]any(nil), c.history...)
	c.mu.Unlock()
	c.persistHistory(snapshot)
}

func (c *webchatClient) conversationForUser(userID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.convByUser[userID]
}

func (c *webchatClient) prepareOutboundSegments(segments []Segment) []Segment {
	out := make([]Segment, len(segments))
	copy(out, segments)
	for i := range out {
		if out[i].Attach == nil {
			continue
		}
		att := *out[i].Attach
		if len(att.Data) > 0 {
			if stored, err := c.storeAttachment(att.Name, att.Mime, att.Data); err == nil {
				att.ID = stored.ID
				att.URL = stored.URL
				att.Name = stored.Name
				att.Mime = stored.Mime
				att.Size = stored.Size
				att.Data = nil
				out[i].Attach = &att
				if out[i].Data == nil {
					out[i].Data = map[string]string{}
				}
				if att.ID != "" {
					out[i].Data["id"] = att.ID
				}
				if att.URL != "" {
					out[i].Data["url"] = att.URL
				}
			}
		}
	}
	return out
}

func (c *webchatClient) sendReply(target MessageTarget, m *Message, messageID string) *SentMessage {
	now := time.Now().Unix()
	conv := strings.TrimSpace(target.GroupID)
	if conv == "" {
		conv = c.conversationForUser(strings.TrimSpace(target.UserID))
	}
	segments := c.prepareOutboundSegments(m.Segments)
	text := MessageText(m)
	if text == "" {
		text = flattenEventSegments(segments)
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
		"message":         map[string]any{"segments": segments, "raw_message": text},
		"time":            now,
		"sender":          map[string]any{"user_id": c.cfg.Name, "nickname": c.cfg.Name, "role": "member"},
	}
	c.hub.broadcast(msg)
	c.appendHistory(msg)
	return &SentMessage{MessageID: messageID}
}

func (c *webchatClient) broadcastStreamChunk(params map[string]any) map[string]any {
	streamID := strings.TrimSpace(toStr(params["stream_id"]))
	if streamID == "" {
		streamID = c.nextID("stream")
	}
	conv := strings.TrimSpace(toStr(params["conversation_id"]))
	userID := strings.TrimSpace(toStr(params["user_id"]))
	if conv == "" && userID != "" {
		conv = c.conversationForUser(userID)
	}
	if conv == "" {
		conv = "default"
	}
	delta := toStr(params["delta"])
	if delta == "" {
		delta = toStr(params["text"])
	}
	done := false
	if b, ok := params["done"].(bool); ok {
		done = b
	} else if s := strings.ToLower(strings.TrimSpace(toStr(params["done"]))); s == "true" || s == "1" {
		done = true
	}
	event := map[string]any{
		"type":            "stream_chunk",
		"adapter":         adapterName,
		"conversation_id": conv,
		"user_id":         userID,
		"stream_id":       streamID,
		"delta":           delta,
		"done":            done,
		"time":            time.Now().Unix(),
	}
	c.hub.broadcast(event)
	return event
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
.msg { margin: 8px 0; padding: 8px 10px; border-radius: 8px; max-width: 80%; white-space: pre-wrap; overflow-wrap: anywhere; }
.user { background: #e3f2fd; margin-left: auto; }
.bot { background: #eef2f6; }
.sys { background: #fff7e6; color: #7c5e10; }
form { display: flex; gap: 8px; margin-top: 12px; }
input, button { padding: 8px 10px; font-size: 14px; }
input[type=text] { flex: 1; }
.row { display: flex; gap: 8px; margin-bottom: 8px; flex-wrap: wrap; }
.row input { min-width: 100px; }
#status { font-size: 12px; color: #52606d; margin-bottom: 6px; }
.file { margin-top: 8px; font-size: 13px; }
</style>
</head>
<body>
<main>
<h1>wzai WebChat</h1>
<div class="row">
<input id="conv" type="text" value="default" placeholder="conversation">
<input id="user" type="text" value="web-user" placeholder="user">
<input id="token" type="password" placeholder="token (if configured)">
<button id="load" type="button">Load history</button>
</div>
<div id="status">connecting...</div>
<div id="log"></div>
<div class="file">
<input id="file" type="file">
<button id="upload" type="button">Upload &amp; send</button>
</div>
<form id="form">
<input id="text" type="text" placeholder="Type a message..." autocomplete="off">
<button type="submit">Send</button>
</form>
</main>
<script>
const log = document.getElementById('log');
const statusEl = document.getElementById('status');
const tokenInput = document.getElementById('token');
try { tokenInput.value = sessionStorage.getItem('webchat_token') || ''; } catch (_) {}
tokenInput.onchange = () => { try { sessionStorage.setItem('webchat_token', tokenInput.value); } catch (_) {} };
function add(text, cls) {
  const d = document.createElement('div');
  d.className = 'msg ' + cls;
  d.textContent = text;
  log.appendChild(d);
  log.scrollTop = log.scrollHeight;
}
function renderEntry(m) {
  const who = m.from === 'bot' ? 'bot: ' : (m.from === 'user' ? 'user: ' : '');
  add(who + (m.text || ''), m.from === 'bot' ? 'bot' : 'user');
}
function authHeaders(extra) {
  const h = extra || {};
  if (tokenInput.value) h['Authorization'] = 'Bearer ' + tokenInput.value;
  return h;
}
async function loadHistory() {
  const conv = document.getElementById('conv').value || 'default';
  log.innerHTML = '';
  try {
    const r = await fetch('/api/history?conversation_id=' + encodeURIComponent(conv), { headers: authHeaders() });
    if (!r.ok) { statusEl.textContent = 'history: HTTP ' + r.status; return; }
    const data = await r.json();
    (data.messages || []).forEach(renderEntry);
    statusEl.textContent = 'loaded ' + (data.messages || []).length + ' history entries';
  } catch (e) {
    statusEl.textContent = 'history load failed';
  }
}
let ws = null;
let reconnectTimer = null;
function connect() {
  const conv = document.getElementById('conv').value || 'default';
  const user = document.getElementById('user').value || 'web-user';
  const token = tokenInput.value;
  const proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
  const params = new URLSearchParams({ conversation_id: conv, user_id: user, username: user });
  if (token) params.set('token', token);
  ws = new WebSocket(proto + location.host + '/ws?' + params.toString());
  ws.onopen = () => {
    statusEl.textContent = 'connected';
    loadHistory();
  };
  ws.onmessage = (e) => {
    try {
      const m = JSON.parse(e.data);
      if (m.type === 'message') add((m.from === 'bot' ? 'bot: ' : '') + (m.text || ''), m.from === 'bot' ? 'bot' : 'user');
      else if (m.type === 'user_message') {}
      else if (m.type === 'stream_chunk') {
        if (!window._streamEl) {
          window._streamEl = document.createElement('div');
          window._streamEl.className = 'msg bot';
          log.appendChild(window._streamEl);
        }
        window._streamEl.textContent += (m.delta || '');
        if (m.done) window._streamEl = null;
        log.scrollTop = log.scrollHeight;
      } else if (m.type === 'message_deleted') {
        add('message deleted: ' + (m.message_id || ''), 'sys');
      } else if (m.type === 'error') {
        add('error: ' + (m.error || ''), 'sys');
      }
    } catch (_) {}
  };
  ws.onclose = () => {
    statusEl.textContent = 'disconnected, reconnecting...';
    if (reconnectTimer) clearTimeout(reconnectTimer);
    reconnectTimer = setTimeout(connect, 1500);
  };
}
connect();
document.getElementById('load').onclick = loadHistory;
document.getElementById('conv').onchange = loadHistory;
document.getElementById('form').onsubmit = (e) => {
  e.preventDefault();
  const input = document.getElementById('text');
  const text = input.value.trim();
  if (!text || !ws || ws.readyState !== 1) return;
  ws.send(JSON.stringify({ text, conversation_id: document.getElementById('conv').value || 'default', user_id: document.getElementById('user').value || 'web-user', username: document.getElementById('user').value || 'web-user' }));
  add(text, 'user');
  input.value = '';
};
document.getElementById('upload').onclick = async () => {
  const input = document.getElementById('file');
  if (!input.files || !input.files.length || !ws || ws.readyState !== 1) return;
  const fd = new FormData();
  fd.append('file', input.files[0]);
  const r = await fetch('/api/upload', { method: 'POST', headers: authHeaders(), body: fd });
  const data = await r.json().catch(() => ({}));
  if (!r.ok || !data.attachment) { add('upload failed: ' + (data.error || r.status), 'sys'); return; }
  const att = data.attachment;
  const type = (att.mime || '').indexOf('image/') === 0 ? 'image' : 'file';
  ws.send(JSON.stringify({
    conversation_id: document.getElementById('conv').value || 'default',
    user_id: document.getElementById('user').value || 'web-user',
    username: document.getElementById('user').value || 'web-user',
    attachments: [att]
  }));
  add('[uploaded ' + type + ': ' + (att.name || att.id) + ']', 'user');
  input.value = '';
};
</script>
</body>
</html>`
