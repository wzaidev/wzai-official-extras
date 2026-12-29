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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var errMattermostNotSupported = errors.New("not supported")

const mattermostDedupTTL = 5 * time.Minute

type mattermostConn struct {
	cfg        InstanceConfig
	a          *pluginAdapter
	httpClient *http.Client

	mu           sync.Mutex
	online       bool
	botID        string
	botUsername  string
	nickname     string
	directCache  map[string]string
	roleCache    map[string]mattermostCacheEntry
	seenPosts    map[string]time.Time
	seenPostList []mattermostSeen
}

type mattermostCacheEntry struct {
	value   string
	expires time.Time
}

type mattermostSeen struct {
	id string
	at time.Time
}

func newPlatformConn(cfg InstanceConfig, a *pluginAdapter) platformConn {
	return &mattermostConn{
		cfg:         cfg,
		a:           a,
		httpClient:  &http.Client{Timeout: 30 * time.Second},
		directCache: map[string]string{},
		roleCache:   map[string]mattermostCacheEntry{},
		seenPosts:   map[string]time.Time{},
	}
}

func (m *mattermostConn) info() InstanceInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return InstanceInfo{
		Name:     m.cfg.Name,
		BotID:    m.botID,
		Nickname: m.nickname,
		Protocol: adapterName,
		URL:      m.cfg.MattermostURL,
		Online:   m.online,
	}
}

func (m *mattermostConn) markOffline(reason string) {
	m.mu.Lock()
	was := m.online
	m.online = false
	botID := m.botID
	m.mu.Unlock()
	if was {
		m.a.emitBotDisconnected(botID, reason)
	}
}

func (m *mattermostConn) selfState() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.botID, m.botUsername
}

func (m *mattermostConn) apiBase() string {
	return m.cfg.MattermostURL + "/api/v4/"
}

func (m *mattermostConn) rest(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.apiBase()+strings.TrimLeft(path, "/"), reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.cfg.MattermostBotToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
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
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &apiErr) == nil && apiErr.Message != "" {
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, apiErr.Message)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return json.RawMessage(data), nil
}

func (m *mattermostConn) getMe(ctx context.Context) (string, string, string, error) {
	raw, err := m.rest(ctx, http.MethodGet, "users/me", nil)
	if err != nil {
		return "", "", "", err
	}
	var me struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Nickname string `json:"nickname"`
	}
	if err := json.Unmarshal(raw, &me); err != nil || me.ID == "" {
		return "", "", "", errors.New("users/me returned empty id")
	}
	nick := firstNonEmpty(me.Nickname, me.Username, me.ID)
	return me.ID, me.Username, nick, nil
}

func mattermostWSURL(base string) string {
	ws := strings.Replace(base, "https://", "wss://", 1)
	ws = strings.Replace(ws, "http://", "ws://", 1)
	return strings.TrimRight(ws, "/") + "/api/v4/websocket"
}

func (m *mattermostConn) run(ctx context.Context) error {
	botID, username, nick, err := m.getMe(ctx)
	if err != nil {
		return fmt.Errorf("users/me failed: %w", err)
	}
	m.mu.Lock()
	m.botID = botID
	m.botUsername = username
	m.nickname = nick
	m.online = true
	m.mu.Unlock()
	m.a.emitBotConnected(botID, nick)
	m.a.emitLog(fmt.Sprintf("mattermost[%s] connected as @%s (%s)", m.cfg.Name, username, botID))
	defer m.markOffline("connection closed")

	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, mattermostWSURL(m.cfg.MattermostURL), nil)
	if err != nil {
		return fmt.Errorf("websocket dial failed: %w", err)
	}
	defer conn.Close()
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	const pongWait = 90 * time.Second
	const pingPeriod = 30 * time.Second
	conn.SetReadLimit(8 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(v)
	}
	if err := writeJSON(map[string]any{
		"seq":    1,
		"action": "authentication_challenge",
		"data":   map[string]any{"token": m.cfg.MattermostBotToken},
	}); err != nil {
		return fmt.Errorf("auth challenge failed: %w", err)
	}
	pingStop := make(chan struct{})
	defer close(pingStop)
	go func() {
		ticker := time.NewTicker(pingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				writeMu.Lock()
				err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				writeMu.Unlock()
				if err != nil {
					_ = conn.Close()
					return
				}
			case <-pingStop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("websocket read failed: %w", err)
		}
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			continue
		}
		switch toStr(payload["event"]) {
		case "posted":
			m.handlePosted(ctx, asMap(payload["data"]))
		case "post_edited":
			m.handlePostEdited(ctx, asMap(payload["data"]))
		case "post_deleted":
			m.handlePostDeleted(asMap(payload["data"]))
		case "reaction_added", "reaction_removed":
			m.handleReaction(toStr(payload["event"]), asMap(payload["data"]))
		case "hello":
			// server hello event; nothing to do
		}
	}
}

func (m *mattermostConn) isDuplicatePost(postID string) bool {
	if postID == "" {
		return false
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.seenPostList) > 0 && now.Sub(m.seenPostList[0].at) > mattermostDedupTTL {
		old := m.seenPostList[0]
		m.seenPostList = m.seenPostList[1:]
		if t, ok := m.seenPosts[old.id]; ok && t.Equal(old.at) {
			delete(m.seenPosts, old.id)
		}
	}
	if _, ok := m.seenPosts[postID]; ok {
		return true
	}
	m.seenPosts[postID] = now
	m.seenPostList = append(m.seenPostList, mattermostSeen{id: postID, at: now})
	return false
}

func parseMattermostPost(data map[string]any) (map[string]any, bool) {
	post := map[string]any{}
	switch raw := data["post"].(type) {
	case string:
		if err := json.Unmarshal([]byte(raw), &post); err != nil {
			return nil, false
		}
	case map[string]any:
		post = raw
	default:
		return nil, false
	}
	return post, len(post) > 0
}

func (m *mattermostConn) handlePostEdited(ctx context.Context, data map[string]any) {
	if len(data) == 0 {
		return
	}
	post, ok := parseMattermostPost(data)
	if !ok {
		return
	}
	botID, _ := m.selfState()
	if userID := toStr(post["user_id"]); userID == botID {
		return
	}
	ev := m.convertMessage(ctx, post, data)
	if ev == nil {
		return
	}
	ev.Kind = "notice"
	ev.Type = "notice.message_update"
	ev.NoticeType = "message_update"
	ev.Comment = "edited"
	ev.OperatorID = ev.UserID
	m.a.emitEvent(ev)
}

func (m *mattermostConn) handlePostDeleted(data map[string]any) {
	if len(data) == 0 {
		return
	}
	post, _ := parseMattermostPost(data)
	if post == nil {
		post = map[string]any{}
	}
	postID := firstNonEmpty(toStr(post["id"]), toStr(data["post_id"]))
	if postID == "" {
		return
	}
	channelID := firstNonEmpty(toStr(post["channel_id"]), toStr(data["channel_id"]))
	channelType := toStr(data["channel_type"])
	if channelType == "" {
		channelType = "O"
	}
	messageType := "group"
	groupID := channelID
	if channelType == "D" {
		messageType = "private"
		groupID = ""
	}
	botID, _ := m.selfState()
	m.a.emitEvent(&EventPayload{
		Kind:        "notice",
		Type:        "notice.message_delete",
		Adapter:     adapterName,
		BotID:       botID,
		Time:        time.Now().Unix(),
		MessageType: messageType,
		GroupID:     groupID,
		MessageID:   postID,
		NoticeType:  "message_delete",
		Comment:     "deleted",
		OperatorID:  firstNonEmpty(toStr(data["user_id"]), toStr(post["user_id"])),
	})
}

func (m *mattermostConn) handleReaction(eventName string, data map[string]any) {
	reaction := map[string]any{}
	switch raw := data["reaction"].(type) {
	case string:
		_ = json.Unmarshal([]byte(raw), &reaction)
	case map[string]any:
		reaction = raw
	}
	postID := firstNonEmpty(toStr(reaction["post_id"]), toStr(data["post_id"]))
	emoji := firstNonEmpty(toStr(reaction["emoji_name"]), toStr(reaction["emoji"]), toStr(data["emoji_name"]))
	userID := firstNonEmpty(toStr(reaction["user_id"]), toStr(data["user_id"]))
	if postID == "" || emoji == "" {
		return
	}
	botID, _ := m.selfState()
	if userID != "" && userID == botID {
		return
	}
	channelID := firstNonEmpty(toStr(data["channel_id"]), toStr(reaction["channel_id"]))
	messageType := "private"
	groupID := ""
	if channelID != "" {
		messageType = "group"
		groupID = channelID
	}
	m.a.emitEvent(&EventPayload{
		Kind:        "notice",
		Type:        "notice." + eventName,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        time.Now().Unix(),
		MessageType: messageType,
		GroupID:     groupID,
		MessageID:   postID,
		UserID:      userID,
		Text:        emoji,
		Sender:      SenderInfo{UserID: userID, Nickname: userID, Card: userID},
		NoticeType:  eventName,
		OperatorID:  userID,
		Comment:     emoji,
	})
}

func (m *mattermostConn) handlePosted(ctx context.Context, data map[string]any) {
	if len(data) == 0 {
		return
	}
	post, ok := parseMattermostPost(data)
	if !ok {
		return
	}
	botID, _ := m.selfState()
	userID := toStr(post["user_id"])
	if userID == "" || userID == botID {
		return
	}
	if toStr(post["type"]) != "" {
		return
	}
	if m.isDuplicatePost(toStr(post["id"])) {
		return
	}
	ev := m.convertMessage(ctx, post, data)
	if ev == nil {
		return
	}
	m.a.emitEvent(ev)
}

func (m *mattermostConn) convertMessage(ctx context.Context, post, data map[string]any) *EventPayload {
	botID, botUsername := m.selfState()
	channelID := toStr(post["channel_id"])
	if channelID == "" {
		return nil
	}
	channelType := toStr(data["channel_type"])
	if channelType == "" {
		channelType = "O"
	}
	isDirect := channelType == "D"
	messageType := "group"
	groupID := channelID
	groupName := firstNonEmpty(toStr(data["channel_display_name"]), toStr(data["channel_name"]))
	if isDirect {
		messageType = "private"
		groupID = ""
		groupName = ""
	}
	senderID := toStr(post["user_id"])
	senderName := strings.TrimPrefix(toStr(data["sender_name"]), "@")
	senderName = firstNonEmpty(senderName, senderID)
	sender := SenderInfo{UserID: senderID, Nickname: senderName, Card: senderName}
	if messageType == "group" {
		sender.Role = m.lookupRole(ctx, channelID, senderID)
	}

	rawMessage := toStr(post["message"])
	segs, atList, text, isToMe := m.parseMessage(rawMessage, botID, botUsername)
	var quoteID string
	if rootID := toStr(post["root_id"]); rootID != "" {
		quoteID = rootID
		segs = append([]Segment{{Type: "reply", Data: map[string]string{"id": rootID, "message_id": rootID}}}, segs...)
	}
	if fileIDs, ok := post["file_ids"].([]any); ok {
		for _, raw := range fileIDs {
			fid := toStr(raw)
			if fid == "" {
				continue
			}
			if files, ok := m.fileSegment(ctx, fid); ok {
				segs = append(segs, files...)
			}
		}
	}

	createAt := int64(0)
	switch v := post["create_at"].(type) {
	case float64:
		createAt = int64(v)
	case string:
		createAt, _ = strconv.ParseInt(v, 10, 64)
	}
	ts := time.Now().Unix()
	if createAt > 0 {
		ts = normalizeUnixSeconds(createAt)
	}
	msgID := toStr(post["id"])
	if msgID == "" {
		msgID = channelID
	}
	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(ts, time.Now().Unix()),
		MessageType: messageType,
		UserID:      senderID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   msgID,
		RawMessage:  rawMessage,
		Text:        text,
		QuoteID:     quoteID,
		Sender:      sender,
		Message:     &Message{Segments: segs, Raw: rawMessage},
		IsToMe:      isToMe,
		At:          atList,
	}
	return ev
}

// parseMessage converts Mattermost text into text/at segments, recognizing
// @botUsername mentions like AstrBot's Mattermost adapter.
func (m *mattermostConn) parseMessage(text, botID, botUsername string) ([]Segment, []string, string, bool) {
	if text == "" {
		return nil, nil, "", false
	}
	if botUsername == "" {
		return []Segment{{Type: "text", Data: map[string]string{"text": text}}}, nil, strings.TrimSpace(text), false
	}
	re := regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.-])@` + regexp.QuoteMeta(botUsername) + `([^A-Za-z0-9_.-]|$)`)
	var segs []Segment
	var at []string
	var plain strings.Builder
	isToMe := false
	rest := text
	for {
		loc := re.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		prefix := rest[loc[2]:loc[3]]
		tailStart := loc[1]
		if loc[4] >= 0 && loc[4] < loc[5] {
			// keep the trailing delimiter (space/punctuation) for the next chunk
			tailStart = loc[4]
		}
		before := rest[:loc[0]] + prefix
		if before != "" {
			segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": before}})
			plain.WriteString(before)
		}
		segs = append(segs, Segment{Type: "at", Data: map[string]string{"qq": botID, "name": botUsername, "username": botUsername}})
		at = append(at, botID)
		isToMe = true
		rest = rest[tailStart:]
	}
	if rest != "" {
		segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": rest}})
		plain.WriteString(rest)
	}
	clean := strings.TrimSpace(plain.String())
	return segs, at, clean, isToMe
}

func (m *mattermostConn) lookupRole(ctx context.Context, channelID, userID string) string {
	key := channelID + ":" + userID
	now := time.Now()
	m.mu.Lock()
	if e, ok := m.roleCache[key]; ok && now.Before(e.expires) {
		role := e.value
		m.mu.Unlock()
		return role
	}
	m.mu.Unlock()
	role := "member"
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if raw, err := m.rest(callCtx, http.MethodGet, "channels/"+channelID+"/members/"+userID, nil); err == nil {
		var member struct {
			Roles string `json:"roles"`
		}
		if json.Unmarshal(raw, &member) == nil {
			roles := " " + member.Roles + " "
			switch {
			case strings.Contains(roles, " channel_owner "):
				role = "owner"
			case strings.Contains(roles, " channel_admin "), strings.Contains(roles, " team_admin "), strings.Contains(roles, " system_admin "):
				role = "admin"
			}
		}
	}
	m.mu.Lock()
	if len(m.roleCache) > 2048 {
		m.roleCache = map[string]mattermostCacheEntry{}
	}
	m.roleCache[key] = mattermostCacheEntry{value: role, expires: now.Add(5 * time.Minute)}
	m.mu.Unlock()
	return role
}

func (m *mattermostConn) fileSegment(ctx context.Context, fileID string) ([]Segment, bool) {
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := m.rest(callCtx, http.MethodGet, "files/"+fileID+"/info", nil)
	if err != nil {
		return nil, false
	}
	var info struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		MimeType string `json:"mime_type"`
		Size     int64  `json:"size"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return nil, false
	}
	if info.ID == "" {
		info.ID = fileID
	}
	segType := "file"
	if strings.HasPrefix(strings.ToLower(info.MimeType), "image/") {
		segType = "image"
	}
	url := m.apiBase() + "files/" + fileID
	data := map[string]string{"id": fileID, "url": url, "name": info.Name, "mime": info.MimeType}
	if info.Size > 0 {
		data["size"] = strconv.FormatInt(info.Size, 10)
	}
	return []Segment{{
		Type:   segType,
		Data:   data,
		Attach: &Attachment{ID: fileID, URL: url, Name: info.Name, Mime: info.MimeType, Size: info.Size},
	}}, true
}

type mattermostUpload struct {
	data []byte
	name string
	mime string
}

func (m *mattermostConn) send(ctx context.Context, target MessageTarget, msg *Message) (*SentMessage, error) {
	channelID := strings.TrimSpace(target.GroupID)
	if channelID == "" {
		if !strings.EqualFold(strings.TrimSpace(target.Type), "private") && strings.TrimSpace(target.UserID) == "" {
			return nil, errors.New("mattermost: target channel_id or user_id is required")
		}
		userID := strings.TrimSpace(target.UserID)
		if userID == "" {
			return nil, errors.New("mattermost: target channel_id or user_id is required")
		}
		id, err := m.directChannel(ctx, userID)
		if err != nil {
			return nil, err
		}
		channelID = id
	}

	var textParts []string
	var rootID string
	var uploads []mattermostUpload
	for _, seg := range msg.Segments {
		switch seg.Type {
		case "text":
			textParts = append(textParts, seg.Data["text"])
		case "at":
			t := seg.AtTarget()
			name := seg.AtName()
			if t == "all" || t == "here" || t == "channel" {
				name = t
			} else if name == "" && t != "" {
				botID, botUsername := m.selfState()
				if t == botID && botUsername != "" {
					name = botUsername
				} else {
					name = t
				}
			}
			if name != "" {
				textParts = append(textParts, "@"+strings.TrimPrefix(name, "@"))
			}
		case "reply":
			if rootID == "" {
				rootID = firstNonEmpty(seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "image", "file", "document", "video", "audio", "record":
			up, err := m.loadImage(ctx, seg)
			if err != nil {
				return nil, err
			}
			uploads = append(uploads, up)
		default:
			// Unsupported segments are skipped (see README).
		}
	}
	message := strings.Join(textParts, "")
	if message == "" && len(uploads) == 0 {
		return nil, errors.New("mattermost: no sendable segments")
	}
	var fileIDs []string
	for _, up := range uploads {
		fid, err := m.uploadFile(ctx, channelID, up)
		if err != nil {
			return nil, err
		}
		fileIDs = append(fileIDs, fid)
	}
	payload := map[string]any{"channel_id": channelID, "message": message}
	if len(fileIDs) > 0 {
		payload["file_ids"] = fileIDs
	}
	if rootID != "" {
		payload["root_id"] = rootID
	}
	raw, err := m.rest(ctx, http.MethodPost, "posts", payload)
	if err != nil {
		return nil, fmt.Errorf("mattermost: create post failed: %w", err)
	}
	var res struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &res) == nil {
		return &SentMessage{MessageID: res.ID}, nil
	}
	return &SentMessage{}, nil
}

func (m *mattermostConn) directChannel(ctx context.Context, userID string) (string, error) {
	botID, _ := m.selfState()
	if botID == "" {
		return "", errors.New("mattermost: bot is not connected")
	}
	if botID == userID {
		return "", errors.New("mattermost: cannot open direct channel with self")
	}
	m.mu.Lock()
	if id, ok := m.directCache[userID]; ok {
		m.mu.Unlock()
		return id, nil
	}
	m.mu.Unlock()
	raw, err := m.rest(ctx, http.MethodPost, "channels/direct", []string{botID, userID})
	if err != nil {
		return "", fmt.Errorf("mattermost: create direct channel failed: %w", err)
	}
	var ch struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &ch); err != nil || ch.ID == "" {
		return "", errors.New("mattermost: create direct channel returned no id")
	}
	m.mu.Lock()
	m.directCache[userID] = ch.ID
	m.mu.Unlock()
	return ch.ID, nil
}

func (m *mattermostConn) loadImage(ctx context.Context, seg Segment) (mattermostUpload, error) {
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
			return mattermostUpload{data: seg.Attach.Data, name: name, mime: mime}, nil
		}
	}
	ref := firstNonEmpty(seg.Data["url"], seg.Data["file"])
	if seg.Attach != nil {
		ref = firstNonEmpty(ref, seg.Attach.URL, seg.Attach.File)
	}
	if ref == "" {
		return mattermostUpload{}, fmt.Errorf("mattermost: %s segment has no url or bytes", seg.Type)
	}
	if !strings.HasPrefix(strings.ToLower(ref), "http://") && !strings.HasPrefix(strings.ToLower(ref), "https://") {
		return mattermostUpload{}, fmt.Errorf("mattermost: %s file paths are not supported, use URL or bytes", seg.Type)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
	if err != nil {
		return mattermostUpload{}, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return mattermostUpload{}, fmt.Errorf("mattermost: fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mattermostUpload{}, fmt.Errorf("mattermost: fetch image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return mattermostUpload{}, err
	}
	if len(data) == 0 {
		return mattermostUpload{}, errors.New("mattermost: fetched empty image")
	}
	if name == "" {
		name = defaultName
	}
	if mime == "" {
		mime = firstNonEmpty(strings.Split(resp.Header.Get("Content-Type"), ";")[0], http.DetectContentType(data))
	}
	return mattermostUpload{data: data, name: name, mime: mime}, nil
}

func (m *mattermostConn) uploadFile(ctx context.Context, channelID string, up mattermostUpload) (string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("channel_id", channelID); err != nil {
		return "", err
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="files"; filename="%s"`, strings.ReplaceAll(up.name, `"`, "")))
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.apiBase()+"files", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+m.cfg.MattermostBotToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("mattermost: upload file failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("mattermost: upload file HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var res struct {
		FileInfos []struct {
			ID string `json:"id"`
		} `json:"file_infos"`
	}
	if err := json.Unmarshal(data, &res); err != nil || len(res.FileInfos) == 0 || res.FileInfos[0].ID == "" {
		return "", errors.New("mattermost: upload file returned no file_infos")
	}
	return res.FileInfos[0].ID, nil
}

func (m *mattermostConn) api(ctx context.Context, action string, params map[string]any) (any, error) {
	return nil, fmt.Errorf("%s: action %q %w", adapterName, action, errMattermostNotSupported)
}
