package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var errMisskeyNotSupported = errors.New("not supported")

type misskeyConn struct {
	cfg        InstanceConfig
	a          *pluginAdapter
	httpClient *http.Client

	mu                sync.Mutex
	online            bool
	botID             string
	botUsername       string
	nickname          string
	roomCache         map[string]bool
	seenNotifications map[string]time.Time
	lastNotification  string
	hasStreamed       bool
}

func newPlatformConn(cfg InstanceConfig, a *pluginAdapter) platformConn {
	return &misskeyConn{
		cfg:               cfg,
		a:                 a,
		httpClient:        &http.Client{Timeout: 45 * time.Second},
		roomCache:         map[string]bool{},
		seenNotifications: map[string]time.Time{},
	}
}

func (m *misskeyConn) info() InstanceInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return InstanceInfo{
		Name:     m.cfg.Name,
		BotID:    m.botID,
		Nickname: m.nickname,
		Protocol: adapterName,
		URL:      m.cfg.MisskeyURL,
		Online:   m.online,
	}
}

func (m *misskeyConn) markOffline(reason string) {
	m.mu.Lock()
	was := m.online
	m.online = false
	botID := m.botID
	m.mu.Unlock()
	if was {
		m.a.emitBotDisconnected(botID, reason)
	}
}

func (m *misskeyConn) selfState() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.botID, m.botUsername
}

func (m *misskeyConn) apiCall(ctx context.Context, endpoint string, payload map[string]any) (json.RawMessage, error) {
	body := map[string]any{"i": m.cfg.MisskeyToken}
	for k, v := range payload {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.cfg.MisskeyURL+"/api/"+endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &apiErr) == nil && (apiErr.Error.Message != "" || apiErr.Error.Code != "") {
			return nil, fmt.Errorf("HTTP %d: %s (%s)", resp.StatusCode, apiErr.Error.Message, apiErr.Error.Code)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return json.RawMessage(data), nil
}

func (m *misskeyConn) getCurrentUser(ctx context.Context) (string, string, string, error) {
	raw, err := m.apiCall(ctx, "i", map[string]any{})
	if err != nil {
		return "", "", "", err
	}
	var me struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal(raw, &me); err != nil || me.ID == "" {
		return "", "", "", errors.New("i returned empty id")
	}
	nick := firstNonEmpty(me.Name, me.Username, me.ID)
	return me.ID, me.Username, nick, nil
}

func misskeyWSURL(base, token string) string {
	ws := strings.Replace(base, "https://", "wss://", 1)
	ws = strings.Replace(ws, "http://", "ws://", 1)
	return strings.TrimRight(ws, "/") + "/streaming?i=" + url.QueryEscape(token)
}

func (m *misskeyConn) run(ctx context.Context) error {
	botID, username, nick, err := m.getCurrentUser(ctx)
	if err != nil {
		return fmt.Errorf("i failed: %w", err)
	}
	m.mu.Lock()
	m.botID = botID
	m.botUsername = username
	m.nickname = nick
	m.online = true
	m.mu.Unlock()
	m.a.emitBotConnected(botID, nick)
	m.a.emitLog(fmt.Sprintf("misskey[%s] connected as @%s (%s)", m.cfg.Name, username, botID))
	defer m.markOffline("connection closed")

	if !boolOrDefault(m.cfg.Websocket, true) {
		<-ctx.Done()
		return ctx.Err()
	}

	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, misskeyWSURL(m.cfg.MisskeyURL, m.cfg.MisskeyToken), nil)
	if err != nil {
		return fmt.Errorf("streaming dial failed: %w", err)
	}
	defer conn.Close()
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(v)
	}

	subs := map[string]string{} // channel connection id -> channel type
	subscribe := func(channelType string) error {
		id := fmt.Sprintf("%s-%d", channelType, time.Now().UnixNano())
		if err := writeJSON(map[string]any{
			"type": "connect",
			"body": map[string]any{"channel": channelType, "id": id},
		}); err != nil {
			return err
		}
		subs[id] = channelType
		return nil
	}
	if err := subscribe("main"); err != nil {
		return fmt.Errorf("subscribe main failed: %w", err)
	}
	if boolOrDefault(m.cfg.EnableChat, true) {
		if err := subscribe("messaging"); err != nil {
			return fmt.Errorf("subscribe messaging failed: %w", err)
		}
		if err := subscribe("messagingIndex"); err != nil {
			return fmt.Errorf("subscribe messagingIndex failed: %w", err)
		}
	}

	m.mu.Lock()
	wasStreamed := m.hasStreamed
	m.mu.Unlock()
	if wasStreamed && boolOrDefault(m.cfg.ReplayMissed, true) {
		m.replayMissedNotifications(ctx)
	}
	m.mu.Lock()
	m.hasStreamed = true
	m.mu.Unlock()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("streaming read failed: %w", err)
		}
		var frame struct {
			Type string          `json:"type"`
			Body json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}
		switch frame.Type {
		case "ping":
			_ = writeJSON(map[string]any{"type": "pong", "body": map[string]any{}})
		case "channel":
			var ch struct {
				ID   string          `json:"id"`
				Type string          `json:"type"`
				Body json.RawMessage `json:"body"`
			}
			if json.Unmarshal(frame.Body, &ch) != nil {
				continue
			}
			channelType := subs[ch.ID]
			switch {
			case ch.Type == "notification" || (channelType == "main" && ch.Type == "notification"):
				var notif map[string]any
				if json.Unmarshal(ch.Body, &notif) == nil {
					m.handleNotification(ctx, notif)
				}
			case ch.Type == "newChatMessage" && (channelType == "messaging" || channelType == "messagingIndex" || channelType == ""):
				var chat map[string]any
				if json.Unmarshal(ch.Body, &chat) == nil {
					m.handleChatMessage(ctx, chat)
				}
			}
		case "notification":
			var notif map[string]any
			if json.Unmarshal(frame.Body, &notif) == nil {
				m.handleNotification(ctx, notif)
			}
		case "newChatMessage":
			var chat map[string]any
			if json.Unmarshal(frame.Body, &chat) == nil {
				m.handleChatMessage(ctx, chat)
			}
		}
	}
}

func (m *misskeyConn) notificationSeen(key string) bool {
	if key == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if t, ok := m.seenNotifications[key]; ok && now.Sub(t) < 30*time.Minute {
		return true
	}
	if len(m.seenNotifications) > 4096 {
		m.seenNotifications = map[string]time.Time{}
	}
	m.seenNotifications[key] = now
	return false
}

func (m *misskeyConn) handleNotification(ctx context.Context, data map[string]any) {
	if len(data) == 0 {
		return
	}
	notifID := toStr(data["id"])
	if notifID != "" {
		m.mu.Lock()
		m.lastNotification = notifID
		m.mu.Unlock()
	}
	notifType := toStr(data["type"])
	if notifType != "mention" && notifType != "reply" && notifType != "quote" {
		return
	}
	note := asMap(data["note"])
	if len(note) == 0 {
		return
	}
	if !m.isBotMentioned(note) {
		return
	}
	noteID := toStr(note["id"])
	key := notifID
	if key == "" && noteID != "" {
		key = "note:" + noteID
	}
	if m.notificationSeen(key) {
		return
	}
	ev := m.convertNote(ctx, note)
	if ev == nil {
		return
	}
	m.a.emitEvent(ev)
}

// replayMissedNotifications fetches mention/reply/quote notifications newer
// than the last streamed notification via REST i/notifications after a
// streaming reconnect.
func (m *misskeyConn) replayMissedNotifications(ctx context.Context) {
	params := map[string]any{"limit": 100}
	m.mu.Lock()
	last := m.lastNotification
	m.mu.Unlock()
	if last != "" {
		params["sinceId"] = last
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := m.apiCall(callCtx, "i/notifications", params)
	if err != nil {
		m.a.emitLog(fmt.Sprintf("misskey[%s] replay missed notifications failed: %v", m.cfg.Name, err))
		return
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return
	}
	// Misskey returns newest first; replay oldest first so lastNotification
	// converges to the newest ID.
	for i := len(items) - 1; i >= 0; i-- {
		m.handleNotification(ctx, items[i])
	}
}

func (m *misskeyConn) isBotMentioned(note map[string]any) bool {
	botID, botUsername := m.selfState()
	if botID == "" {
		return false
	}
	text := toStr(note["text"])
	if botUsername != "" && m.findBotMentionSpans(text, botUsername) != nil {
		return true
	}
	if mentions, ok := note["mentions"].([]any); ok {
		for _, raw := range mentions {
			if toStr(raw) == botID {
				return true
			}
		}
	}
	if reply := asMap(note["reply"]); len(reply) > 0 {
		if user := asMap(reply["user"]); toStr(user["id"]) == botID {
			return true
		}
	}
	return false
}

func (m *misskeyConn) findBotMentionSpans(text, botUsername string) [][2]int {
	if text == "" || botUsername == "" {
		return nil
	}
	re := regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.-])@` + regexp.QuoteMeta(botUsername) + `(?:@[A-Za-z0-9_.-]+)?([^A-Za-z0-9_.-]|$)`)
	locs := re.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return nil
	}
	out := make([][2]int, 0, len(locs))
	for _, loc := range locs {
		start := loc[0]
		if loc[2] >= 0 && loc[2] < loc[3] {
			// skip the leading delimiter captured by group 1
			start = loc[3]
		}
		end := loc[1]
		if loc[4] >= 0 && loc[4] < loc[5] {
			end = loc[4]
		}
		if end > start {
			out = append(out, [2]int{start, end})
		}
	}
	return out
}

func (m *misskeyConn) parseNoteText(text, botID, botUsername string) ([]Segment, string, bool) {
	if text == "" {
		return nil, "", false
	}
	spans := m.findBotMentionSpans(text, botUsername)
	if len(spans) == 0 {
		return []Segment{{Type: "text", Data: map[string]string{"text": text}}}, strings.TrimSpace(text), false
	}
	var segs []Segment
	var plain strings.Builder
	cursor := 0
	for _, sp := range spans {
		if sp[0] > cursor {
			part := text[cursor:sp[0]]
			segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": part}})
			plain.WriteString(part)
		}
		segs = append(segs, Segment{Type: "at", Data: map[string]string{"qq": botID, "name": botUsername, "username": botUsername}})
		cursor = sp[1]
	}
	if cursor < len(text) {
		part := text[cursor:]
		segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": part}})
		plain.WriteString(part)
	}
	return segs, strings.TrimSpace(plain.String()), true
}

func misskeyFilesSegments(files []any) []Segment {
	var out []Segment
	for _, raw := range files {
		f := asMap(raw)
		if len(f) == 0 {
			continue
		}
		mime := toStr(f["type"])
		if !strings.HasPrefix(strings.ToLower(mime), "image/") {
			continue
		}
		fileURL := firstNonEmpty(toStr(f["url"]), toStr(f["thumbnailUrl"]))
		name := toStr(f["name"])
		id := toStr(f["id"])
		data := map[string]string{"url": fileURL, "name": name, "id": id, "mime": mime}
		if b, ok := f["isSensitive"].(bool); ok && b {
			data["sensitive"] = "true"
		}
		out = append(out, Segment{
			Type:   "image",
			Data:   data,
			Attach: &Attachment{ID: id, URL: fileURL, Name: name, Mime: mime},
		})
	}
	return out
}

func parseMisskeyTime(raw any) int64 {
	switch v := raw.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t.Unix()
		}
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.Unix()
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return normalizeUnixSeconds(n)
		}
	case float64:
		return normalizeUnixSeconds(int64(v))
	case int64:
		return normalizeUnixSeconds(v)
	}
	return time.Now().Unix()
}

func formatMisskeyPoll(poll map[string]any) string {
	if len(poll) == 0 {
		return ""
	}
	var parts []string
	if choices, ok := poll["choices"].([]any); ok {
		for i, raw := range choices {
			c := asMap(raw)
			txt := toStr(c["text"])
			if txt == "" {
				continue
			}
			line := fmt.Sprintf("%d. %s", i+1, txt)
			if votes, ok := c["votes"].(float64); ok && votes > 0 {
				line += fmt.Sprintf(" (%d)", int(votes))
			}
			parts = append(parts, line)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	prefix := "[poll]"
	if b, ok := poll["multiple"].(bool); ok && b {
		prefix += " (multiple)"
	}
	return prefix + " " + strings.Join(parts, " / ")
}

func (m *misskeyConn) convertNote(ctx context.Context, note map[string]any) *EventPayload {
	botID, botUsername := m.selfState()
	user := asMap(note["user"])
	senderID := firstNonEmpty(toStr(user["id"]), toStr(note["userId"]))
	if senderID == "" || senderID == botID {
		return nil
	}
	nickname := firstNonEmpty(toStr(user["name"]), toStr(user["username"]), senderID)
	rawText := toStr(note["text"])
	segs, text, isToMe := m.parseNoteText(rawText, botID, botUsername)
	noteID := toStr(note["id"])
	var quoteID string
	var prefix []Segment
	if reply := asMap(note["reply"]); len(reply) > 0 {
		rid := toStr(reply["id"])
		if rid != "" {
			quoteID = rid
			data := map[string]string{"id": rid, "message_id": rid}
			if ru := asMap(reply["user"]); len(ru) > 0 {
				data["user_id"] = toStr(ru["id"])
				data["name"] = firstNonEmpty(toStr(ru["name"]), toStr(ru["username"]))
			}
			prefix = append(prefix, Segment{Type: "reply", Data: data})
			if ru := asMap(reply["user"]); toStr(ru["id"]) == botID {
				isToMe = true
			}
		}
	}
	renote := asMap(note["renote"])
	renoteID := firstNonEmpty(toStr(note["renoteId"]), toStr(renote["id"]))
	if len(renote) > 0 || renoteID != "" {
		data := map[string]string{"id": renoteID, "message_id": renoteID}
		if txt := toStr(renote["text"]); txt != "" {
			data["text"] = txt
		}
		if ru := asMap(renote["user"]); len(ru) > 0 {
			data["user_id"] = toStr(ru["id"])
			data["name"] = firstNonEmpty(toStr(ru["name"]), toStr(ru["username"]), toStr(ru["username"]))
		}
		if renoteID != "" {
			prefix = append(prefix, Segment{Type: "quote", Data: data})
			if quoteID == "" {
				quoteID = renoteID
			}
		}
	}
	if len(prefix) > 0 {
		segs = append(prefix, segs...)
	}
	if files, ok := note["files"].([]any); ok {
		segs = append(segs, misskeyFilesSegments(files)...)
	}
	cw := toStr(note["cw"])
	sensitive := cw != ""
	if b, ok := note["isSensitive"].(bool); ok && b {
		sensitive = true
	}
	if b, ok := note["sensitive"].(bool); ok && b {
		sensitive = true
	}
	if files, ok := note["files"].([]any); ok {
		for _, raw := range files {
			if b, ok := asMap(raw)["isSensitive"].(bool); ok && b {
				sensitive = true
			}
		}
	}
	if pollText := formatMisskeyPoll(asMap(note["poll"])); pollText != "" {
		segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": pollText, "poll": "true"}})
		if text != "" {
			text += "\n" + pollText
		} else {
			text = pollText
		}
	}
	rawMessage := rawText
	if rawMessage == "" && renoteID != "" {
		rawMessage = "[renote]"
	} else if rawMessage == "" && len(segs) > 0 {
		rawMessage = "[attachment]"
	}
	sender := SenderInfo{UserID: senderID, Nickname: nickname, Card: firstNonEmpty(toStr(user["name"]), toStr(user["username"]), senderID), Role: "member"}
	// Notes are mapped to the "group" message kind with group_id = note id so a
	// reply can reference the note via notes/create replyId.
	return &EventPayload{
		Kind:        "message",
		Type:        "message.group",
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(parseMisskeyTime(note["createdAt"]), time.Now().Unix()),
		MessageType: "group",
		UserID:      senderID,
		GroupID:     noteID,
		MessageID:   noteID,
		RawMessage:  rawMessage,
		Text:        text,
		QuoteID:     quoteID,
		Sender:      sender,
		Message:     &Message{Segments: segs, Raw: rawMessage},
		IsToMe:      isToMe,
		At:          messageAtList(segs),
		CW:          cw,
		Sensitive:   sensitive,
	}
}

func messageAtList(segs []Segment) []string {
	var out []string
	for _, s := range segs {
		if s.Type == "at" {
			if t := s.AtTarget(); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func (m *misskeyConn) handleChatMessage(ctx context.Context, data map[string]any) {
	if len(data) == 0 {
		return
	}
	ev := m.convertChatMessage(ctx, data)
	if ev == nil {
		return
	}
	m.a.emitEvent(ev)
}

func (m *misskeyConn) convertChatMessage(ctx context.Context, data map[string]any) *EventPayload {
	botID, _ := m.selfState()
	fromUser := asMap(data["fromUser"])
	senderID := firstNonEmpty(toStr(data["fromUserId"]), toStr(fromUser["id"]))
	if senderID == "" || senderID == botID {
		return nil
	}
	nickname := firstNonEmpty(toStr(fromUser["name"]), toStr(fromUser["username"]), senderID)
	rawText := toStr(data["text"])
	roomID := toStr(data["toRoomId"])
	messageType := "private"
	groupID := ""
	groupName := ""
	role := ""
	if roomID != "" {
		messageType = "group"
		groupID = roomID
		room := asMap(data["toRoom"])
		groupName = toStr(room["name"])
		role = "member"
		if ownerID := toStr(room["ownerId"]); ownerID != "" && ownerID == senderID {
			role = "owner"
		}
		m.mu.Lock()
		m.roomCache[roomID] = true
		m.mu.Unlock()
	}
	var segs []Segment
	if rawText != "" {
		segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": rawText}})
	}
	if files, ok := data["files"].([]any); ok {
		segs = append(segs, misskeyFilesSegments(files)...)
	}
	if fileObj := asMap(data["file"]); len(fileObj) > 0 {
		segs = append(segs, misskeyFilesSegments([]any{fileObj})...)
	}
	var quoteID string
	replyObj := asMap(data["reply"])
	replyID := firstNonEmpty(toStr(data["replyId"]), toStr(replyObj["id"]))
	if replyID != "" {
		quoteID = replyID
		replyData := map[string]string{"id": replyID, "message_id": replyID}
		if txt := toStr(replyObj["text"]); txt != "" {
			replyData["text"] = txt
		}
		segs = append([]Segment{{Type: "reply", Data: replyData}}, segs...)
	}
	rawMessage := rawText
	if rawMessage == "" && len(segs) > 0 {
		rawMessage = "[attachment]"
	}
	sender := SenderInfo{UserID: senderID, Nickname: nickname, Card: firstNonEmpty(toStr(fromUser["name"]), toStr(fromUser["username"]), senderID), Role: role}
	return &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(parseMisskeyTime(data["createdAt"]), time.Now().Unix()),
		MessageType: messageType,
		UserID:      senderID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   toStr(data["id"]),
		RawMessage:  rawMessage,
		Text:        rawText,
		QuoteID:     quoteID,
		Sender:      sender,
		Message:     &Message{Segments: segs, Raw: rawMessage},
		At:          messageAtList(segs),
	}
}

func (m *misskeyConn) resolveUsername(ctx context.Context, id string) string {
	botID, botUsername := m.selfState()
	if id == botID && botUsername != "" {
		return botUsername
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if raw, err := m.apiCall(callCtx, "users/show", map[string]any{"userId": id}); err == nil {
		var u struct {
			Username string `json:"username"`
		}
		if json.Unmarshal(raw, &u) == nil && u.Username != "" {
			return u.Username
		}
	}
	return ""
}

type misskeyUpload struct {
	data []byte
	name string
	mime string
}

func (m *misskeyConn) send(ctx context.Context, target MessageTarget, msg *Message) (*SentMessage, error) {
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	groupID := strings.TrimSpace(target.GroupID)
	userID := strings.TrimSpace(target.UserID)
	isPrivate := targetType == "private" || (groupID == "" && userID != "")

	botIDVal, botUsername := m.selfState()
	var textParts []string
	var replyID string
	var renoteID string
	var cw string
	var uploads []misskeyUpload
	for _, seg := range msg.Segments {
		switch seg.Type {
		case "cw":
			cw = firstNonEmpty(seg.Data["text"], seg.Data["cw"], seg.Data["content"])
		case "text":
			if cw == "" {
				cw = seg.Data["cw"]
			}
			textParts = append(textParts, seg.Data["text"])
		case "at":
			t := seg.AtTarget()
			name := firstNonEmpty(seg.Data["username"], seg.AtName())
			if t == botIDVal && botUsername != "" {
				name = botUsername
			}
			if name == "" && t != "" {
				name = m.resolveUsername(ctx, t)
			}
			if name == "" {
				if t != "" {
					name = t
				} else {
					continue
				}
			}
			textParts = append(textParts, "@"+strings.TrimPrefix(name, "@"))
		case "reply":
			if replyID == "" {
				replyID = firstNonEmpty(seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "renote", "quote":
			if renoteID == "" {
				renoteID = firstNonEmpty(seg.Data["renote_id"], seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "image", "file", "document", "video", "audio", "record":
			if !boolOrDefault(m.cfg.EnableFileUpload, true) {
				return nil, fmt.Errorf("%s: %s segments not supported when misskey_enable_file_upload=false", adapterName, seg.Type)
			}
			up, err := m.loadImage(ctx, seg)
			if err != nil {
				return nil, err
			}
			uploads = append(uploads, up)
		default:
			// Unsupported segments are skipped (see README).
		}
	}
	text := strings.Join(textParts, "")
	if cw == "" {
		cw = m.cfg.DefaultCW
	}
	if text == "" && len(uploads) == 0 && renoteID == "" && cw == "" {
		return nil, errors.New("misskey: no sendable segments")
	}
	if m.cfg.MaxMessageLength > 0 && len([]rune(text)) > m.cfg.MaxMessageLength {
		return nil, fmt.Errorf("misskey: text exceeds max_message_length (%d)", m.cfg.MaxMessageLength)
	}
	var fileIDs []string
	for _, up := range uploads {
		id, err := m.uploadFile(ctx, up)
		if err != nil {
			return nil, err
		}
		fileIDs = append(fileIDs, id)
	}

	if isPrivate {
		if userID == "" {
			return nil, errors.New("misskey: target user_id is required")
		}
		if boolOrDefault(m.cfg.EnableTyping, false) {
			m.sendTyping(ctx, map[string]any{"userId": userID})
		}
		payload := map[string]any{"toUserId": userID, "text": text}
		if replyID != "" {
			payload["replyId"] = replyID
		}
		if len(fileIDs) > 0 {
			payload["fileId"] = fileIDs[0] // chat messages accept a single fileId
		}
		raw, err := m.apiCall(ctx, "chat/messages/create-to-user", payload)
		if err != nil {
			return nil, fmt.Errorf("misskey: create chat message failed: %w", err)
		}
		return &SentMessage{MessageID: misskeyResponseID(raw)}, nil
	}

	if groupID == "" {
		return nil, errors.New("misskey: target group_id or user_id is required")
	}
	kind := ""
	id := groupID
	renoteTarget := ""
	switch {
	case strings.HasPrefix(groupID, "room:"):
		kind = "room"
		id = strings.TrimPrefix(groupID, "room:")
	case strings.HasPrefix(groupID, "note:"):
		kind = "note"
		id = strings.TrimPrefix(groupID, "note:")
	case strings.HasPrefix(groupID, "renote:"):
		kind = "note"
		id = ""
		renoteTarget = strings.TrimPrefix(groupID, "renote:")
	case strings.HasPrefix(groupID, "quote:"):
		kind = "note"
		id = ""
		renoteTarget = strings.TrimPrefix(groupID, "quote:")
	default:
		m.mu.Lock()
		knownRoom := m.roomCache[groupID]
		m.mu.Unlock()
		if knownRoom {
			kind = "room"
		} else {
			kind = "note"
		}
	}
	if kind == "room" {
		if boolOrDefault(m.cfg.EnableTyping, false) {
			m.sendTyping(ctx, map[string]any{"roomId": id})
		}
		payload := map[string]any{"toRoomId": id, "text": text}
		if replyID != "" {
			payload["replyId"] = replyID
		}
		if len(fileIDs) > 0 {
			payload["fileIds"] = fileIDs
		}
		raw, err := m.apiCall(ctx, "chat/messages/create-to-room", payload)
		if err != nil {
			return nil, fmt.Errorf("misskey: create room message failed: %w", err)
		}
		return &SentMessage{MessageID: misskeyResponseID(raw)}, nil
	}
	payload := map[string]any{
		"text":       text,
		"visibility": m.cfg.DefaultVisibility,
		"localOnly":  boolOrDefault(m.cfg.LocalOnly, false),
	}
	if cw != "" {
		payload["cw"] = cw
	}
	if id != "" {
		payload["replyId"] = id
	} else if replyID != "" {
		payload["replyId"] = replyID
	}
	if finalRenote := firstNonEmpty(renoteID, renoteTarget); finalRenote != "" {
		payload["renoteId"] = finalRenote
	}
	if len(fileIDs) > 0 {
		payload["fileIds"] = fileIDs
	}
	raw, err := m.apiCall(ctx, "notes/create", payload)
	if err != nil {
		return nil, fmt.Errorf("misskey: create note failed: %w", err)
	}
	return &SentMessage{MessageID: misskeyResponseID(raw)}, nil
}

func (m *misskeyConn) sendTyping(ctx context.Context, payload map[string]any) {
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _ = m.apiCall(callCtx, "chat/typing", payload)
}

func misskeyResponseID(raw json.RawMessage) string {
	var res map[string]any
	if json.Unmarshal(raw, &res) != nil {
		return ""
	}
	if cn, ok := res["createdNote"].(map[string]any); ok {
		if id := toStr(cn["id"]); id != "" {
			return id
		}
	}
	if id := toStr(res["id"]); id != "" {
		return id
	}
	if note, ok := res["note"].(map[string]any); ok {
		return toStr(note["id"])
	}
	return ""
}

func (m *misskeyConn) loadImage(ctx context.Context, seg Segment) (misskeyUpload, error) {
	isImage := seg.Type == "image" || seg.Type == "sticker"
	defaultName := "file"
	if isImage {
		defaultName = "image.png"
	}
	name := firstNonEmpty(seg.Data["name"], seg.Data["file"])
	mime := firstNonEmpty(seg.Data["mime"], seg.Data["content_type"])
	if seg.Attach != nil {
		name = firstNonEmpty(name, seg.Attach.Name)
		mime = firstNonEmpty(mime, seg.Attach.Mime)
		if len(seg.Attach.Data) > 0 {
			if name == "" {
				name = defaultName
			}
			if mime == "" {
				mime = http.DetectContentType(seg.Attach.Data)
			}
			return misskeyUpload{data: seg.Attach.Data, name: name, mime: mime}, nil
		}
	}
	ref := firstNonEmpty(seg.Data["url"], seg.Data["file"])
	if seg.Attach != nil {
		ref = firstNonEmpty(ref, seg.Attach.URL, seg.Attach.File)
	}
	if ref == "" {
		return misskeyUpload{}, fmt.Errorf("misskey: %s segment has no url or bytes", seg.Type)
	}
	if !strings.HasPrefix(strings.ToLower(ref), "http://") && !strings.HasPrefix(strings.ToLower(ref), "https://") {
		return misskeyUpload{}, fmt.Errorf("misskey: %s file paths are not supported, use URL or bytes", seg.Type)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
	if err != nil {
		return misskeyUpload{}, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return misskeyUpload{}, fmt.Errorf("misskey: fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return misskeyUpload{}, fmt.Errorf("misskey: fetch image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return misskeyUpload{}, err
	}
	if len(data) == 0 {
		return misskeyUpload{}, errors.New("misskey: fetched empty image")
	}
	if name == "" {
		name = defaultName
	}
	if mime == "" {
		mime = firstNonEmpty(strings.Split(resp.Header.Get("Content-Type"), ";")[0], http.DetectContentType(data))
	}
	return misskeyUpload{data: data, name: name, mime: mime}, nil
}

func (m *misskeyConn) uploadFile(ctx context.Context, up misskeyUpload) (string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("i", m.cfg.MisskeyToken); err != nil {
		return "", err
	}
	if m.cfg.UploadFolder != "" {
		if err := writer.WriteField("folderId", m.cfg.UploadFolder); err != nil {
			return "", err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, strings.ReplaceAll(up.name, `"`, "")))
	h.Set("Content-Type", firstNonEmpty(up.mime, "application/octet-stream"))
	part, err := writer.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(up.data); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.cfg.MisskeyURL+"/api/drive/files/create", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("misskey: upload file failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("misskey: upload file HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &res); err != nil || res.ID == "" {
		return "", errors.New("misskey: upload file returned no id")
	}
	return res.ID, nil
}

func (m *misskeyConn) api(ctx context.Context, action string, params map[string]any) (any, error) {
	return nil, fmt.Errorf("%s: action %q %w", adapterName, action, errMisskeyNotSupported)
}
