package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net"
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

	if t.cfg.webhookEnabled() {
		return t.runWebhook(ctx)
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		params := map[string]any{
			"timeout":         25,
			"allowed_updates": []string{"message", "callback_query"},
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
			t.processUpdate(ctx, up)
		}
	}
}

func (t *telegramConn) processUpdate(ctx context.Context, up tgUpdate) {
	t.mu.Lock()
	if up.UpdateID > t.lastUpdateID {
		t.lastUpdateID = up.UpdateID
	}
	t.mu.Unlock()
	if up.CallbackQuery != nil {
		if ev := t.convertCallbackQuery(ctx, up.CallbackQuery); ev != nil {
			t.a.emitEvent(ev)
		}
	}
	if up.Message == nil {
		return
	}
	ev := t.convertMessage(ctx, up.Message)
	if ev == nil {
		return
	}
	t.a.emitEvent(ev)
}

const tgWebhookMaxBody = 1 << 20

func (t *telegramConn) runWebhook(ctx context.Context) error {
	addr := net.JoinHostPort(t.cfg.WebhookHost, strconv.Itoa(t.cfg.WebhookPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("telegram webhook listen failed: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(t.cfg.WebhookPath, t.handleWebhookHTTP)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ln) }()
	t.a.emitLog(fmt.Sprintf("telegram[%s] webhook listening on %s%s", t.cfg.Name, addr, t.cfg.WebhookPath))
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return ctx.Err()
	case err := <-serveDone:
		if err == nil {
			return errors.New("telegram webhook server stopped")
		}
		return err
	}
}

func (t *telegramConn) handleWebhookHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if t.cfg.WebhookSecretToken != "" {
		got := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(t.cfg.WebhookSecretToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	if r.ContentLength > tgWebhookMaxBody {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, tgWebhookMaxBody+1))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if len(body) > tgWebhookMaxBody {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	var up tgUpdate
	if err := json.Unmarshal(body, &up); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	t.processUpdate(r.Context(), up)
	w.WriteHeader(http.StatusOK)
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message"`
	EditedMessage *tgMessage       `json:"edited_message"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgCallbackQuery struct {
	ID      string     `json:"id"`
	From    *tgUser    `json:"from"`
	Message *tgMessage `json:"message"`
	Data    string     `json:"data"`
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

type tgFile struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	FileName     string `json:"file_name"`
	MimeType     string `json:"mime_type"`
	FileSize     int64  `json:"file_size"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Duration     int    `json:"duration"`
	Title        string `json:"title"`
	Performer    string `json:"performer"`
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
	Document        *tgFile       `json:"document"`
	Voice           *tgFile       `json:"voice"`
	Video           *tgFile       `json:"video"`
	VideoNote       *tgFile       `json:"video_note"`
	Animation       *tgFile       `json:"animation"`
	Audio           *tgFile       `json:"audio"`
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
	hasMedia := false
	if len(m.Photo) > 0 {
		photo := m.Photo[0]
		for _, p := range m.Photo {
			if p.Width*p.Height >= photo.Width*photo.Height {
				photo = p
			}
		}
		segments = append(segments, t.imageSegment(ctx, photo.FileID, "photo"))
		hasMedia = true
	} else if m.Sticker != nil && !m.Sticker.IsAnimated && !m.Sticker.IsVideo {
		segments = append(segments, t.imageSegment(ctx, m.Sticker.FileID, "sticker"))
		hasMedia = true
	}
	for _, media := range []struct {
		segType  string
		file     *tgFile
		fallback string
	}{
		{"file", m.Document, "document"},
		{"record", m.Voice, "voice"},
		{"video", m.Video, "video"},
		{"video", m.VideoNote, "video_note"},
		{"animation", m.Animation, "animation"},
		{"audio", m.Audio, "audio"},
	} {
		if media.file == nil || media.file.FileID == "" {
			continue
		}
		segments = append(segments, t.mediaSegment(ctx, media.segType, media.file, media.fallback))
		hasMedia = true
	}
	if m.Sticker != nil && (m.Sticker.IsAnimated || m.Sticker.IsVideo) {
		segType := "animation"
		if m.Sticker.IsVideo {
			segType = "video"
		}
		segments = append(segments, Segment{
			Type:   segType,
			Data:   map[string]string{"file": m.Sticker.FileID, "sticker": "true", "emoji": m.Sticker.Emoji},
			Attach: &Attachment{ID: m.Sticker.FileID, Name: "sticker"},
		})
		hasMedia = true
	}

	text := plainText
	if text == "" && !hasMedia {
		text = rawText
	}
	rawMsg := firstNonEmpty(rawText, text)
	if rawMsg == "" && hasMedia {
		rawMsg = "[attachment]"
	}
	msg := &Message{Segments: segments, Raw: rawMsg}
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
		RawMessage:  rawMsg,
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

func (t *telegramConn) resolveFile(ctx context.Context, fileID string) (string, string) {
	if fileID == "" {
		return "", ""
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := t.callJSON(callCtx, "getFile", map[string]any{"file_id": fileID})
	if err != nil {
		return "", ""
	}
	var file struct {
		FileID   string `json:"file_id"`
		FilePath string `json:"file_path"`
	}
	if json.Unmarshal(raw, &file) != nil || file.FilePath == "" {
		return "", ""
	}
	url := t.cfg.FileBase + t.cfg.TelegramToken + "/" + strings.TrimPrefix(file.FilePath, "/")
	return url, file.FilePath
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
	url, path := t.resolveFile(ctx, fileID)
	if url == "" {
		return seg
	}
	seg.Data["url"] = url
	seg.Attach.URL = url
	seg.Attach.File = path
	return seg
}

// mediaSegment converts Telegram document/voice/video/animation/audio metadata
// into a host segment carrying file metadata and (best-effort) a resolved URL.
func (t *telegramConn) mediaSegment(ctx context.Context, segType string, f *tgFile, fallbackName string) Segment {
	name := firstNonEmpty(f.FileName, fallbackName)
	data := map[string]string{
		"file":      f.FileID,
		"file_id":   f.FileID,
		"name":      name,
		"mime":      f.MimeType,
		"mime_type": f.MimeType,
	}
	if f.FileSize > 0 {
		data["size"] = strconv.FormatInt(f.FileSize, 10)
	}
	if f.Width > 0 {
		data["width"] = strconv.Itoa(f.Width)
	}
	if f.Height > 0 {
		data["height"] = strconv.Itoa(f.Height)
	}
	if f.Duration > 0 {
		data["duration"] = strconv.Itoa(f.Duration)
	}
	if f.Title != "" {
		data["title"] = f.Title
	}
	if f.Performer != "" {
		data["performer"] = f.Performer
	}
	att := &Attachment{ID: f.FileID, Name: name, Mime: f.MimeType, Size: f.FileSize}
	if url, path := t.resolveFile(ctx, f.FileID); url != "" {
		data["url"] = url
		att.URL = url
		att.File = path
	}
	return Segment{Type: segType, Data: data, Attach: att}
}

func (t *telegramConn) convertCallbackQuery(ctx context.Context, q *tgCallbackQuery) *EventPayload {
	if q == nil || q.From == nil {
		return nil
	}
	botID := t.selfID()
	userID := strconv.FormatInt(q.From.ID, 10)
	if userID == botID {
		return nil
	}
	fullName := strings.TrimSpace(q.From.FirstName + " " + q.From.LastName)
	nickname := firstNonEmpty(q.From.Username, fullName, userID)
	sender := SenderInfo{UserID: userID, Nickname: nickname, Card: firstNonEmpty(fullName, q.From.Username)}
	messageType := "private"
	groupID := ""
	groupName := ""
	messageID := ""
	var ts int64
	if q.Message != nil {
		messageID = strconv.Itoa(q.Message.MessageID)
		ts = q.Message.Date
		if !strings.EqualFold(q.Message.Chat.Type, "private") {
			messageType = "group"
			groupID = strconv.FormatInt(q.Message.Chat.ID, 10)
			groupName = q.Message.Chat.Title
			sender.Role = t.lookupRole(ctx, q.Message.Chat.ID, q.From.ID)
		}
	}
	return &EventPayload{
		Kind:        "notice",
		Type:        "notice.callback_query",
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(ts, time.Now().Unix()),
		MessageType: messageType,
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   messageID,
		RawMessage:  q.Data,
		Text:        q.Data,
		Sender:      sender,
		IsToMe:      true,
		NoticeType:  "callback_query",
		OperatorID:  userID,
		Comment:     q.Data,
		Flag:        q.ID,
	}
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
	var media []Segment
	useMarkdown := t.cfg.textFormat() == "markdownv2"
	useHTML := false
	if !useMarkdown {
		for _, seg := range m.Segments {
			if seg.Type == "at" && seg.AtName() == "" && seg.AtTarget() != "" && seg.AtTarget() != "all" {
				useHTML = true
			}
		}
	}
	for _, seg := range m.Segments {
		switch seg.Type {
		case "reply":
			if replyID == "" {
				replyID = firstNonEmpty(seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "text":
			if useMarkdown {
				texts = append(texts, escapeMarkdownV2(seg.Data["text"]))
			} else if useHTML {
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
				clean := strings.TrimPrefix(name, "@")
				switch {
				case useMarkdown && target != "" && isNumericID(target):
					texts = append(texts, "["+escapeMarkdownV2(clean)+"](tg://user?id="+target+")")
				case useMarkdown:
					texts = append(texts, escapeMarkdownV2("@"+clean))
				case useHTML:
					texts = append(texts, "@"+html.EscapeString(clean))
				default:
					texts = append(texts, "@"+clean)
				}
			} else if target != "" && isNumericID(target) {
				if useMarkdown {
					texts = append(texts, "["+target+"](tg://user?id="+target+")")
				} else {
					texts = append(texts, `<a href="tg://user?id=`+html.EscapeString(target)+`">`+html.EscapeString(target)+`</a>`)
				}
			}
		case "image":
			images = append(images, seg)
		case "file", "document", "record", "voice", "video", "animation", "audio":
			media = append(media, seg)
		default:
			// Unsupported segments are skipped (see README).
		}
	}
	text := strings.Join(texts, "")
	if text == "" && len(images) == 0 && len(media) == 0 {
		return nil, errors.New("telegram: no sendable segments")
	}

	var messageID string
	first := true
	if text != "" {
		params := map[string]any{"chat_id": chatID, "text": text}
		if useMarkdown {
			params["parse_mode"] = "MarkdownV2"
		} else if useHTML {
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
	baseParams := func() map[string]any {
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
		return params
	}
	for _, seg := range images {
		raw, err := t.sendMedia(ctx, "sendPhoto", "photo", baseParams(), seg)
		if err != nil {
			return nil, fmt.Errorf("telegram: sendPhoto failed: %w", err)
		}
		if id := tgResultMessageID(raw); id != "" {
			messageID = id
		}
		first = false
	}
	for _, seg := range media {
		method, field := telegramMediaMethod(seg.Type)
		raw, err := t.sendMedia(ctx, method, field, baseParams(), seg)
		if err != nil {
			return nil, fmt.Errorf("telegram: %s failed: %w", method, err)
		}
		if id := tgResultMessageID(raw); id != "" {
			messageID = id
		}
		first = false
	}
	return &SentMessage{MessageID: messageID}, nil
}

func telegramMediaMethod(segType string) (string, string) {
	switch segType {
	case "record", "voice":
		return "sendVoice", "voice"
	case "video":
		return "sendVideo", "video"
	case "animation":
		return "sendAnimation", "animation"
	case "audio":
		return "sendAudio", "audio"
	default:
		return "sendDocument", "document"
	}
}

func escapeMarkdownV2(s string) string {
	const specials = "_*[]()~`>#+-=|{}.!\\"
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(specials, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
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

func (t *telegramConn) sendMedia(ctx context.Context, method, field string, params map[string]any, seg Segment) (json.RawMessage, error) {
	data, name, mime := segmentImageBytes(seg)
	ref := firstNonEmpty(seg.AttachURL(), seg.Data["url"], seg.Data["file"])
	if ref == "" && seg.Attach != nil {
		ref = seg.Attach.File
	}
	if len(data) == 0 {
		if ref == "" {
			return nil, fmt.Errorf("%s segment has no url, file id, or bytes", seg.Type)
		}
		params[field] = ref
		return t.callJSON(ctx, method, params)
	}
	if name == "" {
		if field == "photo" {
			name = "image"
		} else {
			name = "file"
		}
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
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, strings.ReplaceAll(name, `"`, "")))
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint(method), &body)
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
