package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var errSlackNotSupported = errors.New("not supported")

var slackMentionRe = regexp.MustCompile(`<@([A-Za-z0-9]+)(?:\|[^>]*)?>`)

type slackConn struct {
	cfg        InstanceConfig
	a          *pluginAdapter
	httpClient *http.Client

	mu           sync.Mutex
	online       bool
	botID        string
	nickname     string
	userCache    map[string]slackCacheEntry
	channelCache map[string]slackCacheEntry
}

type slackCacheEntry struct {
	value   map[string]string
	expires time.Time
}

func newPlatformConn(cfg InstanceConfig, a *pluginAdapter) platformConn {
	return &slackConn{
		cfg:          cfg,
		a:            a,
		httpClient:   &http.Client{Timeout: 30 * time.Second},
		userCache:    map[string]slackCacheEntry{},
		channelCache: map[string]slackCacheEntry{},
	}
}

func (s *slackConn) info() InstanceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return InstanceInfo{
		Name:     s.cfg.Name,
		BotID:    s.botID,
		Nickname: s.nickname,
		Protocol: adapterName,
		URL:      s.cfg.APIBase,
		Online:   s.online,
	}
}

func (s *slackConn) markOffline(reason string) {
	s.mu.Lock()
	was := s.online
	s.online = false
	botID := s.botID
	s.mu.Unlock()
	if was {
		s.a.emitBotDisconnected(botID, reason)
	}
}

func (s *slackConn) selfID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.botID
}

func (s *slackConn) slackCall(ctx context.Context, method, token string, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.APIBase+"/"+method, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("invalid JSON response: %w", err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		errCode := toStr(out["error"])
		if errCode == "" {
			errCode = "unknown_error"
		}
		return out, fmt.Errorf("slack API error: %s", errCode)
	}
	return out, nil
}

func (s *slackConn) authTest(ctx context.Context) (string, string, error) {
	out, err := s.slackCall(ctx, "auth.test", s.cfg.BotToken, map[string]any{})
	if err != nil {
		return "", "", err
	}
	userID := firstNonEmpty(toStr(out["user_id"]), toStr(out["bot_id"]))
	if userID == "" {
		return "", "", errors.New("auth.test returned empty user_id")
	}
	nickname := firstNonEmpty(toStr(out["user"]), userID)
	return userID, nickname, nil
}

func (s *slackConn) run(ctx context.Context) error {
	userID, nickname, err := s.authTest(ctx)
	if err != nil {
		return fmt.Errorf("auth.test failed: %w", err)
	}
	s.mu.Lock()
	s.botID = userID
	s.nickname = nickname
	s.online = true
	s.mu.Unlock()
	s.a.emitBotConnected(userID, nickname)
	s.a.emitLog(fmt.Sprintf("slack[%s] connected as %s (%s)", s.cfg.Name, nickname, userID))
	defer s.markOffline("connection closed")

	switch s.cfg.ConnectionMode {
	case "webhook":
		return s.runWebhook(ctx)
	default:
		return s.runSocket(ctx)
	}
}

func (s *slackConn) runSocket(ctx context.Context) error {
	out, err := s.slackCall(ctx, "apps.connections.open", s.cfg.AppToken, map[string]any{})
	if err != nil {
		return fmt.Errorf("apps.connections.open failed: %w", err)
	}
	wsURL := toStr(out["url"])
	if wsURL == "" {
		return errors.New("apps.connections.open returned empty url")
	}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("socket mode dial failed: %w", err)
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
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("socket mode read failed: %w", err)
		}
		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}
		frameType := toStr(frame["type"])
		if envID := toStr(frame["envelope_id"]); envID != "" {
			if err := writeJSON(map[string]any{"envelope_id": envID}); err != nil {
				return fmt.Errorf("socket mode ack failed: %w", err)
			}
		}
		switch frameType {
		case "hello":
			s.a.emitLog(fmt.Sprintf("slack[%s] socket mode hello", s.cfg.Name))
		case "disconnect":
			if reason := toStr(frame["reason"]); reason != "" {
				return fmt.Errorf("socket mode disconnect requested: %s", reason)
			}
			return errors.New("socket mode disconnect requested")
		case "events_api":
			payload := asMap(frame["payload"])
			event := asMap(payload["event"])
			s.handleSlackEvent(ctx, event)
		case "interactive":
			payload := asMap(frame["payload"])
			s.handleInteractive(ctx, payload)
		case "slash_commands":
			payload := asMap(frame["payload"])
			s.handleSlashCommand(ctx, payload)
		default:
			// Unknown envelope types are acknowledged only.
		}
	}
}

func (s *slackConn) runWebhook(ctx context.Context) error {
	addr := net.JoinHostPort(s.cfg.WebhookHost, strconv.Itoa(s.cfg.WebhookPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("webhook listen failed: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(s.cfg.WebhookPath, s.handleWebhookHTTP)
	srv := &http.Server{Handler: mux}
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ln) }()
	s.a.emitLog(fmt.Sprintf("slack[%s] webhook listening on %s%s", s.cfg.Name, addr, s.cfg.WebhookPath))
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return ctx.Err()
	case err := <-serveDone:
		if err == nil {
			return errors.New("webhook server stopped")
		}
		return err
	}
}

func (s *slackConn) handleWebhookHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	ts := r.Header.Get("X-Slack-Request-Timestamp")
	sig := r.Header.Get("X-Slack-Signature")
	if ts == "" || sig == "" || !verifySlackSignature(s.cfg.SigningSecret, ts, body, sig) {
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	payload := body
	if strings.Contains(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		p := form.Get("payload")
		if p == "" {
			if form.Get("command") != "" {
				cmdPayload := map[string]any{}
				for k, vals := range form {
					if len(vals) > 0 {
						cmdPayload[k] = vals[0]
					}
				}
				go s.handleSlashCommand(context.Background(), cmdPayload)
				w.WriteHeader(http.StatusOK)
				return
			}
			http.Error(w, "missing payload", http.StatusBadRequest)
			return
		}
		payload = []byte(p)
	}
	var data map[string]any
	if err := json.Unmarshal(payload, &data); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	switch toStr(data["type"]) {
	case "url_verification":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"challenge": toStr(data["challenge"])})
	case "event_callback":
		event := asMap(data["event"])
		go s.handleSlackEvent(context.Background(), event)
		w.WriteHeader(http.StatusOK)
	case "block_actions", "view_submission":
		payload := data
		go s.handleInteractive(context.Background(), payload)
		w.WriteHeader(http.StatusOK)
	case "slash_commands":
		go s.handleSlashCommand(context.Background(), data)
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (s *slackConn) handleInteractive(ctx context.Context, payload map[string]any) {
	if len(payload) == 0 {
		return
	}
	pType := toStr(payload["type"])
	if pType == "" {
		pType = "block_actions"
	}
	user := asMap(payload["user"])
	userID := firstNonEmpty(toStr(user["id"]), toStr(user["username"]))
	channel := asMap(payload["channel"])
	channelID := toStr(channel["id"])
	message := asMap(payload["message"])
	nickname := userID
	if userID != "" {
		nickname = s.lookupUserName(ctx, userID)
	}
	messageType := "private"
	if channelID != "" {
		messageType = "group"
	}
	ev := &EventPayload{
		Kind:        "notice",
		Type:        "notice." + pType,
		Adapter:     adapterName,
		BotID:       s.selfID(),
		Time:        time.Now().Unix(),
		MessageType: messageType,
		UserID:      userID,
		GroupID:     channelID,
		MessageID:   toStr(message["ts"]),
		Sender:      SenderInfo{UserID: userID, Nickname: nickname, Card: nickname},
		NoticeType:  pType,
		OperatorID:  userID,
	}
	switch pType {
	case "view_submission":
		view := asMap(payload["view"])
		callbackID := toStr(view["callback_id"])
		ev.Text = callbackID
		ev.Comment = callbackID
		if vid := toStr(view["id"]); vid != "" {
			ev.MessageID = vid
		}
	default: // block_actions
		var values []string
		actionID := ""
		blockID := ""
		if actions, ok := payload["actions"].([]any); ok {
			for _, raw := range actions {
				am := asMap(raw)
				if actionID == "" {
					actionID = toStr(am["action_id"])
				}
				if blockID == "" {
					blockID = toStr(am["block_id"])
				}
				val := ""
				if selected := asMap(am["selected_option"]); len(selected) > 0 {
					val = firstNonEmpty(toStr(selected["value"]), toStr(selected["text"]))
				}
				if val == "" {
					if selected, ok := am["selected_options"].([]any); ok && len(selected) > 0 {
						val = toStr(asMap(selected[0])["value"])
					}
				}
				if val == "" {
					if date, ok := am["selected_date"].(string); ok {
						val = date
					}
				}
				if val == "" {
					val = firstNonEmpty(toStr(am["value"]), toStr(am["action_id"]))
				}
				if val != "" {
					values = append(values, val)
				}
			}
		}
		ev.Text = strings.Join(values, ",")
		ev.Comment = actionID
		ev.Flag = blockID
	}
	s.a.emitEvent(ev)
}

func (s *slackConn) handleSlashCommand(ctx context.Context, payload map[string]any) {
	if len(payload) == 0 {
		return
	}
	cmd := toStr(payload["command"])
	text := toStr(payload["text"])
	userID := toStr(payload["user_id"])
	channelID := toStr(payload["channel_id"])
	nickname := userID
	if userID != "" {
		nickname = s.lookupUserName(ctx, userID)
	}
	messageType := "private"
	if channelID != "" {
		messageType = "group"
	}
	fullText := strings.TrimSpace(strings.TrimSpace(cmd) + " " + text)
	s.a.emitEvent(&EventPayload{
		Kind:        "notice",
		Type:        "notice.slash_command",
		Adapter:     adapterName,
		BotID:       s.selfID(),
		Time:        time.Now().Unix(),
		MessageType: messageType,
		UserID:      userID,
		GroupID:     channelID,
		Text:        fullText,
		Sender:      SenderInfo{UserID: userID, Nickname: nickname, Card: nickname},
		NoticeType:  "slash_command",
		OperatorID:  userID,
		Comment:     strings.TrimPrefix(cmd, "/"),
	})
}

func verifySlackSignature(secret, timestamp string, body []byte, signature string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	expected := "v0=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signature))
}

type slackUserInfo struct {
	Name string
}

func (s *slackConn) lookupUserName(ctx context.Context, userID string) string {
	name, _ := s.lookupUser(ctx, userID)
	return name
}

func (s *slackConn) lookupUser(ctx context.Context, userID string) (string, string) {
	s.mu.Lock()
	if e, ok := s.userCache[userID]; ok && time.Now().Before(e.expires) {
		name := e.value["name"]
		role := firstNonEmpty(e.value["role"], "member")
		s.mu.Unlock()
		return name, role
	}
	s.mu.Unlock()
	name := userID
	role := "member"
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if out, err := s.slackCall(callCtx, "users.info", s.cfg.BotToken, map[string]any{"user": userID}); err == nil {
		user := asMap(out["user"])
		profile := asMap(user["profile"])
		name = firstNonEmpty(toStr(user["real_name"]), toStr(user["name"]), toStr(profile["display_name"]), userID)
		if b, ok := user["is_primary_owner"].(bool); ok && b {
			role = "owner"
		} else if b, ok := user["is_owner"].(bool); ok && b {
			role = "owner"
		} else if b, ok := user["is_admin"].(bool); ok && b {
			role = "admin"
		}
	}
	s.mu.Lock()
	if len(s.userCache) > 2048 {
		s.userCache = map[string]slackCacheEntry{}
	}
	s.userCache[userID] = slackCacheEntry{value: map[string]string{"name": name, "role": role}, expires: time.Now().Add(5 * time.Minute)}
	s.mu.Unlock()
	return name, role
}

func slackBlocksText(blocks []any) string {
	var lines []string
	for _, raw := range blocks {
		m := asMap(raw)
		switch toStr(m["type"]) {
		case "rich_text":
			if text := slackRichElements(m["elements"]); strings.TrimSpace(text) != "" {
				lines = append(lines, strings.TrimSpace(text))
			}
		case "section":
			if textObj := asMap(m["text"]); len(textObj) > 0 {
				lines = append(lines, toStr(textObj["text"]))
			} else if txt := toStr(m["text"]); txt != "" {
				lines = append(lines, txt)
			}
			if fields, ok := m["fields"].([]any); ok {
				for _, f := range fields {
					if txt := toStr(asMap(f)["text"]); txt != "" {
						lines = append(lines, txt)
					}
				}
			}
		case "header", "markdown":
			if textObj := asMap(m["text"]); len(textObj) > 0 {
				lines = append(lines, toStr(textObj["text"]))
			} else if txt := toStr(m["text"]); txt != "" {
				lines = append(lines, txt)
			}
		case "context":
			if elems, ok := m["elements"].([]any); ok {
				for _, e := range elems {
					em := asMap(e)
					if txt := firstNonEmpty(toStr(em["text"]), toStr(asMap(em["text"])["text"])); txt != "" {
						lines = append(lines, txt)
					}
				}
			}
		case "image":
			if alt := toStr(m["alt_text"]); alt != "" {
				lines = append(lines, "[image: "+alt+"]")
			}
		}
	}
	var out []string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func slackRichElements(raw any) string {
	elements, ok := raw.([]any)
	if !ok {
		return ""
	}
	return slackRichInline(elements)
}

func slackRichInline(elements []any) string {
	var b strings.Builder
	for _, raw := range elements {
		e := asMap(raw)
		switch toStr(e["type"]) {
		case "text":
			b.WriteString(toStr(e["text"]))
		case "user":
			b.WriteString("<@" + toStr(e["user_id"]) + ">")
		case "channel":
			b.WriteString("<#" + toStr(e["channel_id"]) + ">")
		case "link":
			if txt := toStr(e["text"]); txt != "" {
				b.WriteString(txt)
			} else {
				b.WriteString(toStr(e["url"]))
			}
		case "emoji":
			b.WriteString(":" + toStr(e["name"]) + ":")
		case "usergroup":
			b.WriteString("<!subteam^" + toStr(e["usergroup_id"]) + ">")
		case "broadcast":
			b.WriteString("<!" + toStr(e["range"]) + ">")
		case "rich_text_section", "rich_text_preformatted", "rich_text_quote":
			b.WriteString(slackRichElements(e["elements"]))
		case "rich_text_list":
			if items, ok := e["elements"].([]any); ok {
				for _, item := range items {
					line := slackRichInline([]any{item})
					if line != "" {
						b.WriteString("\n- ")
						b.WriteString(line)
					}
				}
			}
		default:
			if txt := toStr(e["text"]); txt != "" {
				b.WriteString(txt)
			}
		}
	}
	return b.String()
}

func (s *slackConn) lookupChannel(ctx context.Context, channelID string) (isIM bool, name string) {
	s.mu.Lock()
	if e, ok := s.channelCache[channelID]; ok && time.Now().Before(e.expires) {
		im := e.value["is_im"] == "true"
		name := e.value["name"]
		s.mu.Unlock()
		return im, name
	}
	s.mu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	found := false
	if out, err := s.slackCall(callCtx, "conversations.info", s.cfg.BotToken, map[string]any{"channel": channelID}); err == nil {
		ch := asMap(out["channel"])
		isIM = out["channel"] != nil && toStr(ch["is_im"]) == "true"
		// toStr(bool) is supported; re-check with direct type assertion.
		if v, ok := ch["is_im"].(bool); ok {
			isIM = v
		}
		name = toStr(ch["name"])
		found = true
	}
	if found {
		val := map[string]string{"name": name}
		if isIM {
			val["is_im"] = "true"
		}
		s.mu.Lock()
		if len(s.channelCache) > 1024 {
			s.channelCache = map[string]slackCacheEntry{}
		}
		s.channelCache[channelID] = slackCacheEntry{value: val, expires: time.Now().Add(5 * time.Minute)}
		s.mu.Unlock()
	}
	return isIM, name
}

func (s *slackConn) handleSlackEvent(ctx context.Context, event map[string]any) {
	if len(event) == 0 {
		return
	}
	evType := toStr(event["type"])
	if evType != "message" && evType != "app_mention" {
		return
	}
	switch toStr(event["subtype"]) {
	case "bot_message", "message_changed", "message_deleted":
		return
	}
	if toStr(event["bot_id"]) != "" {
		return
	}
	ev := s.convertMessage(ctx, event)
	if ev == nil {
		return
	}
	s.a.emitEvent(ev)
}

func (s *slackConn) convertMessage(ctx context.Context, event map[string]any) *EventPayload {
	userID := toStr(event["user"])
	channelID := toStr(event["channel"])
	if userID == "" || channelID == "" {
		return nil
	}
	botID := s.selfID()
	if userID == botID {
		return nil
	}
	channelType := toStr(event["channel_type"])
	isIM := channelType == "im"
	groupName := ""
	if im, name := s.lookupChannel(ctx, channelID); im || name != "" {
		isIM = im
		groupName = name
	}
	messageType := "group"
	groupID := channelID
	if isIM {
		messageType = "private"
		groupID = ""
	}
	nickname, role := s.lookupUser(ctx, userID)
	sender := SenderInfo{UserID: userID, Nickname: nickname, Card: nickname}
	if messageType == "group" {
		sender.Role = role
	}

	rawText := toStr(event["text"])
	if blocks, ok := event["blocks"].([]any); ok && len(blocks) > 0 && strings.TrimSpace(rawText) == "" {
		rawText = slackBlocksText(blocks)
	}
	type mentionSpan struct {
		start, end int
		id         string
	}
	var spans []mentionSpan
	for _, loc := range slackMentionRe.FindAllStringSubmatchIndex(rawText, -1) {
		spans = append(spans, mentionSpan{start: loc[0], end: loc[1], id: rawText[loc[2]:loc[3]]})
	}
	var segs []Segment
	var at []string
	isToMe := false
	cursor := 0
	var plain strings.Builder
	appendText := func(txt string) {
		cleaned := unescapeSlack(txt)
		if cleaned == "" {
			return
		}
		segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": cleaned}})
		plain.WriteString(cleaned)
	}
	for _, sp := range spans {
		if sp.start > cursor {
			appendText(rawText[cursor:sp.start])
		}
		name := s.lookupUserName(ctx, sp.id)
		segs = append(segs, Segment{Type: "at", Data: map[string]string{"qq": sp.id, "name": name}})
		at = append(at, sp.id)
		if sp.id == botID {
			isToMe = true
		}
		cursor = sp.end
	}
	if cursor < len(rawText) {
		appendText(rawText[cursor:])
	}
	text := strings.TrimSpace(plain.String())

	var quoteID string
	if threadTS := toStr(event["thread_ts"]); threadTS != "" && threadTS != toStr(event["ts"]) {
		quoteID = threadTS
		segs = append([]Segment{{Type: "reply", Data: map[string]string{"id": threadTS, "thread_ts": threadTS}}}, segs...)
	}
	if files, ok := event["files"].([]any); ok {
		for _, f := range files {
			fm := asMap(f)
			mime := toStr(fm["mimetype"])
			fileURL := firstNonEmpty(toStr(fm["url_private_download"]), toStr(fm["url_private"]))
			name := toStr(fm["name"])
			id := toStr(fm["id"])
			segType := "file"
			if strings.HasPrefix(strings.ToLower(mime), "image/") {
				segType = "image"
			}
			segs = append(segs, Segment{
				Type:   segType,
				Data:   map[string]string{"url": fileURL, "name": name, "id": id, "mime": mime},
				Attach: &Attachment{ID: id, URL: fileURL, Name: name, Mime: mime},
			})
		}
	}

	ts := time.Now().Unix()
	if rawTS := toStr(event["ts"]); rawTS != "" {
		if f, err := strconv.ParseFloat(rawTS, 64); err == nil && f > 0 {
			ts = int64(f)
		}
	}
	msgID := firstNonEmpty(toStr(event["client_msg_id"]), toStr(event["ts"]))
	rawMessage := rawText
	if rawMessage == "" && len(segs) > 0 {
		rawMessage = "[attachment]"
	}
	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(ts, time.Now().Unix()),
		MessageType: messageType,
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   msgID,
		RawMessage:  rawMessage,
		Text:        text,
		QuoteID:     quoteID,
		Sender:      sender,
		Message:     &Message{Segments: segs, Raw: rawMessage},
		IsToMe:      isToMe,
		At:          at,
	}
	return ev
}

func unescapeSlack(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">").Replace(s)
}

type slackUpload struct {
	data    []byte
	name    string
	isImage bool
}

func (s *slackConn) send(ctx context.Context, target MessageTarget, m *Message) (*SentMessage, error) {
	channelID := strings.TrimSpace(target.GroupID)
	if strings.EqualFold(strings.TrimSpace(target.Type), "private") || channelID == "" {
		channelID = firstNonEmpty(strings.TrimSpace(target.UserID), strings.TrimSpace(target.GroupID))
	}
	if channelID == "" {
		return nil, errors.New("slack: target channel_id or user_id is required")
	}
	var textParts []string
	var threadTS string
	var uploads []slackUpload
	for _, seg := range m.Segments {
		switch seg.Type {
		case "text":
			textParts = append(textParts, seg.Data["text"])
		case "at":
			t := seg.AtTarget()
			if t == "all" || t == "everyone" {
				textParts = append(textParts, "<!here>")
			} else if t != "" {
				textParts = append(textParts, "<@"+t+">")
			} else if n := seg.AtName(); n != "" {
				textParts = append(textParts, "@"+strings.TrimPrefix(n, "@"))
			}
		case "reply":
			if threadTS == "" {
				threadTS = firstNonEmpty(seg.Data["thread_ts"], seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "image", "file", "document", "video", "audio", "record":
			up, err := s.loadImage(ctx, seg)
			if err != nil {
				return nil, err
			}
			uploads = append(uploads, up)
		default:
			// Unsupported segments are skipped (see README).
		}
	}
	text := strings.Join(textParts, "")
	if text == "" && len(uploads) == 0 {
		return nil, errors.New("slack: no sendable segments")
	}
	var blocks []map[string]any
	var names []string
	for _, up := range uploads {
		fileID, err := s.uploadFile(ctx, up, channelID, threadTS)
		if err != nil {
			return nil, err
		}
		if up.isImage {
			blocks = append(blocks, map[string]any{
				"type":       "image",
				"slack_file": map[string]any{"id": fileID},
				"alt_text":   firstNonEmpty(up.name, "image"),
			})
		} else if up.name != "" {
			names = append(names, up.name)
		}
	}
	params := map[string]any{"channel": channelID}
	fallback := text
	if fallback == "" {
		if len(names) > 0 {
			fallback = strings.Join(names, ", ")
		} else {
			fallback = firstNonEmpty(uploads[0].name, "image")
		}
	}
	params["text"] = fallback
	if len(blocks) > 0 {
		params["blocks"] = blocks
	}
	if threadTS != "" {
		params["thread_ts"] = threadTS
	}
	out, err := s.slackCall(ctx, "chat.postMessage", s.cfg.BotToken, params)
	if err != nil {
		return nil, fmt.Errorf("slack: chat.postMessage failed: %w", err)
	}
	return &SentMessage{MessageID: firstNonEmpty(toStr(out["ts"]), toStr(out["message_id"]))}, nil
}

func (s *slackConn) loadImage(ctx context.Context, seg Segment) (slackUpload, error) {
	isImage := seg.Type == "image" || seg.Type == "sticker"
	defaultName := "file"
	if isImage {
		defaultName = "image.png"
	}
	name := firstNonEmpty(seg.Data["name"], seg.Data["file"])
	if seg.Attach != nil {
		name = firstNonEmpty(name, seg.Attach.Name)
		if len(seg.Attach.Data) > 0 {
			if name == "" {
				name = defaultName
			}
			return slackUpload{data: seg.Attach.Data, name: name, isImage: isImage}, nil
		}
	}
	ref := firstNonEmpty(seg.Data["url"], seg.Data["file"])
	if seg.Attach != nil {
		ref = firstNonEmpty(ref, seg.Attach.URL, seg.Attach.File)
	}
	if ref == "" {
		return slackUpload{}, fmt.Errorf("slack: %s segment has no url or bytes", seg.Type)
	}
	if !strings.HasPrefix(strings.ToLower(ref), "http://") && !strings.HasPrefix(strings.ToLower(ref), "https://") {
		return slackUpload{}, fmt.Errorf("slack: %s file paths are not supported, use URL or bytes", seg.Type)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
	if err != nil {
		return slackUpload{}, err
	}
	if s.cfg.BotToken != "" {
		// Slack private file URLs require the bot token.
		req.Header.Set("Authorization", "Bearer "+s.cfg.BotToken)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return slackUpload{}, fmt.Errorf("slack: fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return slackUpload{}, fmt.Errorf("slack: fetch image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return slackUpload{}, err
	}
	if len(data) == 0 {
		return slackUpload{}, errors.New("slack: fetched empty image")
	}
	if name == "" {
		name = defaultName
	}
	return slackUpload{data: data, name: name, isImage: isImage}, nil
}

// uploadFile uses Slack's external upload flow:
// files.getUploadURLExternal -> PUT bytes -> files.completeUploadExternal.
func (s *slackConn) uploadFile(ctx context.Context, up slackUpload, channelID, threadTS string) (string, error) {
	out, err := s.slackCall(ctx, "files.getUploadURLExternal", s.cfg.BotToken, map[string]any{
		"filename": up.name,
		"length":   len(up.data),
	})
	if err != nil {
		return "", fmt.Errorf("slack: files.getUploadURLExternal failed: %w", err)
	}
	uploadURL := toStr(out["upload_url"])
	fileID := toStr(out["file_id"])
	if uploadURL == "" || fileID == "" {
		return "", errors.New("slack: files.getUploadURLExternal returned no upload_url/file_id")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(up.data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("slack: upload bytes failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("slack: upload bytes HTTP %d", resp.StatusCode)
	}
	completeParams := map[string]any{
		"files": []map[string]any{{"id": fileID, "title": up.name}},
	}
	if channelID != "" {
		completeParams["channel_id"] = channelID
	}
	if threadTS != "" {
		completeParams["thread_ts"] = threadTS
	}
	if _, err := s.slackCall(ctx, "files.completeUploadExternal", s.cfg.BotToken, completeParams); err != nil {
		return "", fmt.Errorf("slack: files.completeUploadExternal failed: %w", err)
	}
	return fileID, nil
}

func (s *slackConn) api(ctx context.Context, action string, params map[string]any) (any, error) {
	return nil, fmt.Errorf("%s: action %q %w", adapterName, action, errSlackNotSupported)
}
