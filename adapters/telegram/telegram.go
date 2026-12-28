package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

var errTelegramNotSupported = errors.New("not supported")

type telegramConn struct {
	cfg    InstanceConfig
	a      *pluginAdapter
	client *http.Client

	mu           sync.Mutex
	online       bool
	botID        string
	username     string
	nickname     string
	lastUpdateID int64
	roleCache    map[string]roleCacheEntry
}

type roleCacheEntry struct {
	role    string
	expires time.Time
}

func newPlatformConn(cfg InstanceConfig, a *pluginAdapter) platformConn {
	return &telegramConn{
		cfg:       cfg,
		a:         a,
		client:    &http.Client{Timeout: 45 * time.Second},
		roleCache: map[string]roleCacheEntry{},
	}
}

func (t *telegramConn) info() InstanceInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	info := InstanceInfo{
		Name:     t.cfg.Name,
		BotID:    t.botID,
		Nickname: t.nickname,
		Protocol: adapterName,
		URL:      t.cfg.APIBase,
		Online:   t.online,
	}
	if id, err := strconv.ParseInt(t.botID, 10, 64); err == nil && id > 0 {
		info.Uin = id
	}
	return info
}

func (t *telegramConn) markOffline(reason string) {
	t.mu.Lock()
	was := t.online
	t.online = false
	botID := t.botID
	t.mu.Unlock()
	if was {
		t.a.emitBotDisconnected(botID, reason)
	}
}

type tgResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
}

func (t *telegramConn) endpoint(method string) string {
	return t.cfg.APIBase + t.cfg.TelegramToken + "/" + method
}

func (t *telegramConn) callJSON(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint(method), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	return parseTGResponse(resp.StatusCode, body)
}

func parseTGResponse(status int, body []byte) (json.RawMessage, error) {
	var parsed tgResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("HTTP %d", status)
		}
		return nil, fmt.Errorf("invalid JSON response: %w", err)
	}
	if !parsed.OK {
		desc := parsed.Description
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", status)
		}
		return nil, fmt.Errorf("%s (code %d)", desc, parsed.ErrorCode)
	}
	return parsed.Result, nil
}

func (t *telegramConn) run(ctx context.Context) error {
	raw, err := t.callJSON(ctx, "getMe", map[string]any{})
	if err != nil {
		return fmt.Errorf("getMe failed: %w", err)
	}
	var me struct {
		ID        int64  `json:"id"`
		IsBot     bool   `json:"is_bot"`
		FirstName string `json:"first_name"`
		Username  string `json:"username"`
	}
	if err := json.Unmarshal(raw, &me); err != nil || me.ID == 0 {
		return errors.New("getMe returned invalid bot user")
	}
	botID := strconv.FormatInt(me.ID, 10)
	nickname := firstNonEmpty(me.Username, me.FirstName, botID)
	t.mu.Lock()
	t.botID = botID
	t.username = me.Username
	t.nickname = nickname
	t.online = true
	t.mu.Unlock()
	t.a.emitBotConnected(botID, nickname)
	t.a.emitLog(fmt.Sprintf("telegram[%s] connected as @%s (%s)", t.cfg.Name, me.Username, botID))
	defer t.markOffline("connection closed")

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		params := map[string]any{
			"timeout":         25,
			"allowed_updates": []string{"message"},
		}
		t.mu.Lock()
		if t.lastUpdateID > 0 {
			params["offset"] = t.lastUpdateID + 1
		}
		t.mu.Unlock()
		raw, err := t.callJSON(ctx, "getUpdates", params)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("getUpdates failed: %w", err)
		}
		var updates []tgUpdate
		if err := json.Unmarshal(raw, &updates); err != nil {
			return fmt.Errorf("bad getUpdates response: %w", err)
		}
		for _, up := range updates {
			t.mu.Lock()
			if up.UpdateID > t.lastUpdateID {
				t.lastUpdateID = up.UpdateID
			}
			t.mu.Unlock()
			if up.Message == nil {
				continue
			}
			ev := t.convertMessage(ctx, up.Message)
			if ev == nil {
				continue
			}
			t.a.emitEvent(ev)
		}
	}
}

type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}

type tgChat struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Title   string `json:"title"`
	IsForum bool   `json:"is_forum"`
}

type tgUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type tgEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url"`
}

type tgPhotoSize struct {
	FileID   string `json:"file_id"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	FileSize int64  `json:"file_size"`
}

type tgSticker struct {
	FileID     string `json:"file_id"`
	IsAnimated bool   `json:"is_animated"`
	IsVideo    bool   `json:"is_video"`
	Emoji      string `json:"emoji"`
}

type tgMessage struct {
	MessageID       int           `json:"message_id"`
	Date            int64         `json:"date"`
	Chat            tgChat        `json:"chat"`
	From            *tgUser       `json:"from"`
	Text            string        `json:"text"`
	Caption         string        `json:"caption"`
	Entities        []tgEntity    `json:"entities"`
	CaptionEntities []tgEntity    `json:"caption_entities"`
	Photo           []tgPhotoSize `json:"photo"`
	Sticker         *tgSticker    `json:"sticker"`
	ReplyToMessage  *tgMessage    `json:"reply_to_message"`
	MessageThreadID int           `json:"message_thread_id"`
	IsTopicMessage  bool          `json:"is_topic_message"`
}

func (t *telegramConn) botUsername() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.username
}

func (t *telegramConn) selfID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.botID
}

// parseTextEntities builds ordered text/at segments from Telegram entities
// (UTF-16 offsets) like AstrBot's _parse_text_entities.
func parseTextEntities(text string, entities []tgEntity, botID, botUsername string) (string, []Segment) {
	if text == "" {
		return "", nil
	}
	if len(entities) == 0 {
		return text, []Segment{{Type: "text", Data: map[string]string{"text": text}}}
	}
	units := utf16.Encode([]rune(text))
	sorted := append([]tgEntity(nil), entities...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Offset < sorted[j].Offset })
	cursor := 0
	var segs []Segment
	var textBuf strings.Builder
	var plain strings.Builder
	flushText := func() {
		if textBuf.Len() > 0 {
			segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": textBuf.String()}})
			textBuf.Reset()
		}
	}
	slice := func(start, end int) string {
		if start < 0 {
			start = 0
		}
		if end > len(units) {
			end = len(units)
		}
		if start > end {
			start = end
		}
		return string(utf16.Decode(units[start:end]))
	}
	for _, ent := range sorted {
		start := ent.Offset
		end := ent.Offset + ent.Length
		if start < cursor || end > len(units) || end < start {
			continue
		}
		before := slice(cursor, start)
		chunk := slice(start, end)
		switch ent.Type {
		case "mention":
			textBuf.WriteString(before)
			flushText()
			name := strings.TrimPrefix(chunk, "@")
			qq := name
			if strings.EqualFold(name, botUsername) && botID != "" {
				qq = botID
			}
			segs = append(segs, Segment{Type: "at", Data: map[string]string{"qq": qq, "name": name, "username": name}})
			plain.WriteString(before)
			plain.WriteString(chunk)
		case "text_link":
			withURL := chunk + " (" + ent.URL + ")"
			textBuf.WriteString(before)
			textBuf.WriteString(withURL)
			plain.WriteString(before)
			plain.WriteString(withURL)
		default:
			continue
		}
		cursor = end
	}
	tail := slice(cursor, len(units))
	textBuf.WriteString(tail)
	plain.WriteString(tail)
	flushText()
	return plain.String(), segs
}

func (t *telegramConn) convertMessage(ctx context.Context, m *tgMessage) *EventPayload {
	if m == nil || m.From == nil || m.Chat.ID == 0 {
		return nil
	}
	botID := t.selfID()
	userID := strconv.FormatInt(m.From.ID, 10)
	if userID == botID || (m.From.IsBot && userID == botID) {
		return nil
	}
	messageType := "group"
	groupID := ""
	if strings.EqualFold(m.Chat.Type, "private") {
		messageType = "private"
	} else {
		groupID = strconv.FormatInt(m.Chat.ID, 10)
	}
	fullName := strings.TrimSpace(strings.TrimSpace(m.From.FirstName + " " + m.From.LastName))
	nickname := firstNonEmpty(m.From.Username, fullName, userID)
	sender := SenderInfo{
		UserID:   userID,
		Nickname: nickname,
		Card:     firstNonEmpty(fullName, m.From.Username),
	}
	if messageType == "group" {
		sender.Role = t.lookupRole(ctx, m.Chat.ID, m.From.ID)
	}

	rawText := firstNonEmpty(m.Text, m.Caption)
	entities := m.Entities
	if rawText == m.Caption && m.Caption != "" {
		entities = m.CaptionEntities
	}
	plainText, segs := parseTextEntities(rawText, entities, botID, t.botUsername())

	var segments []Segment
	var quoteID string
	if m.ReplyToMessage != nil {
		qid := strconv.Itoa(m.ReplyToMessage.MessageID)
		quoteID = qid
		replyData := map[string]string{"id": qid, "message_id": qid}
		if m.ReplyToMessage.From != nil {
			replyData["user_id"] = strconv.FormatInt(m.ReplyToMessage.From.ID, 10)
			replyData["name"] = firstNonEmpty(m.ReplyToMessage.From.Username, m.ReplyToMessage.From.FirstName)
		}
		segments = append(segments, Segment{Type: "reply", Data: replyData})
	}
	segments = append(segments, segs...)

	// Best-effort photo/sticker resolution through getFile.
	if len(m.Photo) > 0 {
		photo := m.Photo[0]
		for _, p := range m.Photo {
			if p.Width*p.Height >= photo.Width*photo.Height {
				photo = p
			}
		}
		segments = append(segments, t.imageSegment(ctx, photo.FileID, "photo"))
	} else if m.Sticker != nil && !m.Sticker.IsAnimated && !m.Sticker.IsVideo {
		segments = append(segments, t.imageSegment(ctx, m.Sticker.FileID, "sticker"))
	}

	text := plainText
	if text == "" && len(m.Photo) == 0 && m.Sticker == nil {
		text = rawText
	}
	msg := &Message{Segments: segments, Raw: firstNonEmpty(rawText, text)}
	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(m.Date, time.Now().Unix()),
		MessageType: messageType,
		UserID:      userID,
		GroupID:     groupID,
		MessageID:   strconv.Itoa(m.MessageID),
		RawMessage:  firstNonEmpty(rawText, text),
		Text:        text,
		QuoteID:     quoteID,
		Sender:      sender,
		Message:     msg,
	}
	if messageType == "group" {
		ev.GroupName = m.Chat.Title
	}
	ev.At = msg.AtOf()
	for _, target := range ev.At {
		if target == botID || strings.EqualFold(target, t.botUsername()) {
			ev.IsToMe = true
		}
	}
	return ev
}

func (t *telegramConn) imageSegment(ctx context.Context, fileID, name string) Segment {
	seg := Segment{
		Type:   "image",
		Data:   map[string]string{"file": fileID},
		Attach: &Attachment{ID: fileID, Name: name},
	}
	if fileID == "" {
		return seg
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := t.callJSON(callCtx, "getFile", map[string]any{"file_id": fileID})
	if err != nil {
		return seg
	}
	var file struct {
		FileID   string `json:"file_id"`
		FilePath string `json:"file_path"`
	}
	if json.Unmarshal(raw, &file) != nil || file.FilePath == "" {
		return seg
	}
	url := t.cfg.FileBase + t.cfg.TelegramToken + "/" + strings.TrimPrefix(file.FilePath, "/")
	seg.Data["url"] = url
	seg.Attach.URL = url
	seg.Attach.File = file.FilePath
	return seg
}

func (t *telegramConn) lookupRole(ctx context.Context, chatID, userID int64) string {
	key := fmt.Sprintf("%d:%d", chatID, userID)
	now := time.Now()
	t.mu.Lock()
	if e, ok := t.roleCache[key]; ok && now.Before(e.expires) {
		role := e.role
		t.mu.Unlock()
		return role
	}
	t.mu.Unlock()

	role := "member"
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := t.callJSON(callCtx, "getChatMember", map[string]any{"chat_id": chatID, "user_id": userID})
	if err == nil {
		var member struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &member) == nil {
			switch member.Status {
			case "creator":
				role = "owner"
			case "administrator":
				role = "admin"
			case "member", "restricted":
				role = "member"
			}
		}
	}
	t.mu.Lock()
	if len(t.roleCache) > 2048 {
		t.roleCache = map[string]roleCacheEntry{}
	}
	t.roleCache[key] = roleCacheEntry{role: role, expires: now.Add(5 * time.Minute)}
	t.mu.Unlock()
	return role
}

func (t *telegramConn) send(ctx context.Context, target MessageTarget, m *Message) (*SentMessage, error) {
	chatID := strings.TrimSpace(target.GroupID)
	if strings.EqualFold(strings.TrimSpace(target.Type), "private") || chatID == "" {
		chatID = strings.TrimSpace(target.UserID)
		if chatID == "" {
			chatID = strings.TrimSpace(target.GroupID)
		}
	}
	if chatID == "" {
		return nil, errors.New("telegram: target chat_id is required")
	}
	var threadID string
	if base, thread, ok := strings.Cut(chatID, "#"); ok {
		chatID = base
		threadID = thread
	}

	var replyID string
	var texts []string
	var images []Segment
	useHTML := false
	for _, seg := range m.Segments {
		if seg.Type == "at" && seg.AtName() == "" && seg.AtTarget() != "" && seg.AtTarget() != "all" {
			useHTML = true
		}
	}
	for _, seg := range m.Segments {
		switch seg.Type {
		case "reply":
			if replyID == "" {
				replyID = firstNonEmpty(seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "text":
			if useHTML {
				texts = append(texts, html.EscapeString(seg.Data["text"]))
			} else {
				texts = append(texts, seg.Data["text"])
			}
		case "at":
			name := firstNonEmpty(seg.AtName(), seg.Data["username"])
			target := seg.AtTarget()
			if target == "all" {
				continue
			}
			if name != "" {
				if useHTML {
					texts = append(texts, "@"+html.EscapeString(strings.TrimPrefix(name, "@")))
				} else {
					texts = append(texts, "@"+strings.TrimPrefix(name, "@"))
				}
			} else if target != "" && isNumericID(target) {
				texts = append(texts, `<a href="tg://user?id=`+html.EscapeString(target)+`">`+html.EscapeString(target)+`</a>`)
			}
		case "image":
			images = append(images, seg)
		default:
			// Unsupported segments are skipped (see README).
		}
	}
	text := strings.Join(texts, "")
	if text == "" && len(images) == 0 {
		return nil, errors.New("telegram: no sendable segments")
	}

	var messageID string
	first := true
	if text != "" {
		params := map[string]any{"chat_id": chatID, "text": text}
		if useHTML {
			params["parse_mode"] = "HTML"
		}
		if threadID != "" {
			if n, err := strconv.Atoi(threadID); err == nil {
				params["message_thread_id"] = n
			}
		}
		if replyID != "" {
			if n, err := strconv.Atoi(replyID); err == nil {
				params["reply_parameters"] = map[string]any{"message_id": n, "allow_sending_without_reply": true}
			}
		}
		raw, err := t.callJSON(ctx, "sendMessage", params)
		if err != nil {
			return nil, fmt.Errorf("telegram: sendMessage failed: %w", err)
		}
		if id := tgResultMessageID(raw); id != "" {
			messageID = id
		}
		first = false
	}
	for _, seg := range images {
		params := map[string]any{"chat_id": chatID}
		if threadID != "" {
			if n, err := strconv.Atoi(threadID); err == nil {
				params["message_thread_id"] = n
			}
		}
		if first && replyID != "" {
			if n, err := strconv.Atoi(replyID); err == nil {
				params["reply_parameters"] = map[string]any{"message_id": n, "allow_sending_without_reply": true}
			}
		}
		raw, err := t.sendPhoto(ctx, params, seg)
		if err != nil {
			return nil, fmt.Errorf("telegram: sendPhoto failed: %w", err)
		}
		if id := tgResultMessageID(raw); id != "" {
			messageID = id
		}
		first = false
	}
	return &SentMessage{MessageID: messageID}, nil
}

func tgResultMessageID(raw json.RawMessage) string {
	var res struct {
		MessageID int `json:"message_id"`
	}
	if json.Unmarshal(raw, &res) == nil && res.MessageID != 0 {
		return strconv.Itoa(res.MessageID)
	}
	return ""
}

func (t *telegramConn) sendPhoto(ctx context.Context, params map[string]any, seg Segment) (json.RawMessage, error) {
	data, name, mime := segmentImageBytes(seg)
	ref := firstNonEmpty(seg.AttachURL(), seg.Data["url"], seg.Data["file"])
	if ref == "" && seg.Attach != nil {
		ref = seg.Attach.File
	}
	if len(data) == 0 {
		if ref == "" {
			return nil, errors.New("image segment has no url, file id, or bytes")
		}
		params["photo"] = ref
		return t.callJSON(ctx, "sendPhoto", params)
	}
	if name == "" {
		name = "image"
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, key := range []string{"chat_id", "parse_mode", "message_thread_id"} {
		if v, ok := params[key]; ok {
			_ = writer.WriteField(key, fmt.Sprint(v))
		}
	}
	if rp, ok := params["reply_parameters"].(map[string]any); ok {
		enc, _ := json.Marshal(rp)
		_ = writer.WriteField("reply_parameters", string(enc))
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="photo"; filename="%s"`, strings.ReplaceAll(name, `"`, "")))
	h.Set("Content-Type", mime)
	part, err := writer.CreatePart(h)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint("sendPhoto"), &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	return parseTGResponse(resp.StatusCode, respBody)
}

func (s Segment) AttachURL() string {
	if s.Attach != nil {
		return firstNonEmpty(s.Attach.URL, s.Attach.File)
	}
	return ""
}

func segmentImageBytes(seg Segment) ([]byte, string, string) {
	if seg.Attach == nil {
		return nil, "", ""
	}
	name := firstNonEmpty(seg.Attach.Name, seg.Data["name"], seg.Data["file"])
	if len(seg.Attach.Data) > 0 {
		return seg.Attach.Data, name, seg.Attach.Mime
	}
	return nil, name, seg.Attach.Mime
}

func (t *telegramConn) api(ctx context.Context, action string, params map[string]any) (any, error) {
	switch action {
	case "get_status", "get_login_info":
		info := t.info()
		return map[string]any{
			"online":   info.Online,
			"bot_id":   info.BotID,
			"name":     info.Name,
			"nickname": info.Nickname,
			"url":      info.URL,
			"protocol": info.Protocol,
		}, nil
	default:
		return nil, fmt.Errorf("%s: action %q %w", adapterName, action, errTelegramNotSupported)
	}
}

func isNumericID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
