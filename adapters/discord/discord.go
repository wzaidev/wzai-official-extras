package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var errDiscordNotSupported = errors.New("not supported")

const (
	discordIntents = (1 << 0) | (1 << 9) | (1 << 12) | (1 << 15)
	discordAPIUA   = "DiscordBot (https://github.com/wzaidev/wzai-official-extras, 1.0.0)"
)

type discordConn struct {
	cfg        InstanceConfig
	a          *pluginAdapter
	httpClient *http.Client
	proxyURL   *url.URL

	mu          sync.Mutex
	online      bool
	botID       string
	botNickname string
	sessionID   string
	resumeURL   string
	lastSeq     int64
	dmCache     map[string]string
	guildCache  map[string]discordGuildInfo
	roleCache   map[string]string
}

type discordGuildInfo struct {
	ownerID  string
	adminIDs map[string]bool
	expires  time.Time
}

func newPlatformConn(cfg InstanceConfig, a *pluginAdapter) platformConn {
	client := &http.Client{Timeout: 30 * time.Second}
	var proxyURL *url.URL
	if cfg.DiscordProxy != "" {
		if u, err := url.Parse(cfg.DiscordProxy); err == nil {
			proxyURL = u
			client.Transport = &http.Transport{Proxy: http.ProxyURL(u)}
		}
	}
	return &discordConn{
		cfg:        cfg,
		a:          a,
		httpClient: client,
		proxyURL:   proxyURL,
		dmCache:    map[string]string{},
		guildCache: map[string]discordGuildInfo{},
		roleCache:  map[string]string{},
	}
}

func (d *discordConn) info() InstanceInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	info := InstanceInfo{
		Name:     d.cfg.Name,
		BotID:    d.botID,
		Nickname: d.botNickname,
		Protocol: adapterName,
		URL:      d.cfg.APIBase,
		Online:   d.online,
	}
	if id, err := strconv.ParseInt(d.botID, 10, 64); err == nil && id > 0 {
		info.Uin = id
	}
	return info
}

func (d *discordConn) markOffline(reason string) {
	d.mu.Lock()
	was := d.online
	d.online = false
	botID := d.botID
	d.mu.Unlock()
	if was {
		d.a.emitBotDisconnected(botID, reason)
	}
}

func (d *discordConn) rest(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.cfg.APIBase+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bot "+d.cfg.DiscordToken)
	req.Header.Set("User-Agent", discordAPIUA)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.httpClient.Do(req)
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
			Code    int    `json:"code"`
		}
		if json.Unmarshal(data, &apiErr) == nil && apiErr.Message != "" {
			return nil, fmt.Errorf("HTTP %d: %s (code %d)", resp.StatusCode, apiErr.Message, apiErr.Code)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return json.RawMessage(data), nil
}

func (d *discordConn) resolveGatewayURL(ctx context.Context) (string, error) {
	if d.cfg.GatewayURL != "" {
		return normalizeGatewayURL(d.cfg.GatewayURL), nil
	}
	d.mu.Lock()
	resumeURL := d.resumeURL
	hasSession := d.sessionID != ""
	d.mu.Unlock()
	if hasSession && resumeURL != "" {
		return normalizeGatewayURL(resumeURL), nil
	}
	raw, err := d.rest(ctx, http.MethodGet, "/gateway/bot", nil)
	if err != nil {
		raw, err = d.rest(ctx, http.MethodGet, "/gateway", nil)
		if err != nil {
			return "", fmt.Errorf("gateway discovery failed: %w", err)
		}
	}
	var res struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || res.URL == "" {
		return "", errors.New("gateway discovery returned empty url")
	}
	return normalizeGatewayURL(res.URL), nil
}

func normalizeGatewayURL(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.Replace(u, "https://", "wss://", 1)
	u = strings.Replace(u, "http://", "ws://", 1)
	if !strings.Contains(u, "?") {
		u += "?v=10&encoding=json"
	}
	return u
}

func (d *discordConn) run(ctx context.Context) error {
	gwURL, err := d.resolveGatewayURL(ctx)
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	if d.proxyURL != nil {
		dialer.Proxy = http.ProxyURL(d.proxyURL)
	}
	conn, _, err := dialer.DialContext(ctx, gwURL, nil)
	if err != nil {
		return fmt.Errorf("gateway dial failed: %w", err)
	}
	defer conn.Close()
	defer d.markOffline("gateway closed")

	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
		return conn.WriteJSON(v)
	}

	getSeq := func() int64 {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.lastSeq
	}
	setSeq := func(v int64) {
		d.mu.Lock()
		d.lastSeq = v
		d.mu.Unlock()
	}

	hbStop := make(chan struct{})
	defer close(hbStop)
	hbStarted := false
	startHeartbeat := func(interval time.Duration) {
		if hbStarted || interval <= 0 {
			return
		}
		hbStarted = true
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					_ = writeJSON(map[string]any{"op": 1, "d": getSeq()})
				case <-hbStop:
					return
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	for {
		var frame struct {
			Op int             `json:"op"`
			D  json.RawMessage `json:"d"`
			S  *int64          `json:"s"`
			T  string          `json:"t"`
		}
		if err := conn.ReadJSON(&frame); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("gateway read failed: %w", err)
		}
		if frame.S != nil {
			setSeq(*frame.S)
		}
		switch frame.Op {
		case 10: // hello
			var hello struct {
				HeartbeatInterval float64 `json:"heartbeat_interval"`
			}
			_ = json.Unmarshal(frame.D, &hello)
			startHeartbeat(time.Duration(hello.HeartbeatInterval) * time.Millisecond)
			d.mu.Lock()
			sessionID := d.sessionID
			resumeURL := d.resumeURL
			seq := d.lastSeq
			_ = resumeURL
			d.mu.Unlock()
			if sessionID != "" {
				resume := map[string]any{
					"op": 6,
					"d": map[string]any{
						"token":      d.cfg.DiscordToken,
						"session_id": sessionID,
						"seq":        seq,
					},
				}
				if err := writeJSON(resume); err != nil {
					return fmt.Errorf("resume failed: %w", err)
				}
			} else {
				identify := map[string]any{
					"op": 2,
					"d": map[string]any{
						"token":   d.cfg.DiscordToken,
						"intents": discordIntents,
						"properties": map[string]any{
							"os":      "linux",
							"browser": "wzai",
							"device":  "wzai",
						},
					},
				}
				if err := writeJSON(identify); err != nil {
					return fmt.Errorf("identify failed: %w", err)
				}
			}
		case 1: // heartbeat request
			_ = writeJSON(map[string]any{"op": 1, "d": getSeq()})
		case 7: // reconnect (keep session for RESUME)
			return errors.New("gateway requested reconnect")
		case 9: // invalid session; clear session so next connect identifies
			d.mu.Lock()
			d.sessionID = ""
			d.resumeURL = ""
			d.lastSeq = 0
			d.mu.Unlock()
			return errors.New("gateway invalid session")
		case 0: // dispatch
			switch frame.T {
			case "READY":
				var ready struct {
					SessionID        string `json:"session_id"`
					ResumeGatewayURL string `json:"resume_gateway_url"`
					User             struct {
						ID         string `json:"id"`
						Username   string `json:"username"`
						GlobalName string `json:"global_name"`
					} `json:"user"`
				}
				if err := json.Unmarshal(frame.D, &ready); err != nil || ready.User.ID == "" {
					return errors.New("invalid READY payload")
				}
				nickname := firstNonEmpty(ready.User.GlobalName, ready.User.Username, ready.User.ID)
				d.mu.Lock()
				wasOnline := d.online
				d.botID = ready.User.ID
				d.botNickname = nickname
				d.online = true
				d.sessionID = ready.SessionID
				if ready.ResumeGatewayURL != "" {
					d.resumeURL = ready.ResumeGatewayURL
				}
				d.mu.Unlock()
				if !wasOnline {
					d.a.emitBotConnected(ready.User.ID, nickname)
				}
				d.a.emitLog(fmt.Sprintf("discord[%s] connected as %s (%s)", d.cfg.Name, nickname, ready.User.ID))
			case "RESUMED":
				d.mu.Lock()
				wasOnline := d.online
				if !wasOnline {
					d.online = true
				}
				botID := d.botID
				nickname := d.botNickname
				d.mu.Unlock()
				if !wasOnline && botID != "" {
					d.a.emitBotConnected(botID, nickname)
				}
				d.a.emitLog(fmt.Sprintf("discord[%s] resumed session", d.cfg.Name))
			case "MESSAGE_CREATE":
				ev := d.convertMessage(ctx, frame.D)
				if ev != nil {
					d.a.emitEvent(ev)
				}
			case "MESSAGE_UPDATE":
				if ev := d.convertMessageUpdate(frame.D); ev != nil {
					d.a.emitEvent(ev)
				}
			case "MESSAGE_DELETE":
				if ev := d.convertMessageDelete(frame.D); ev != nil {
					d.a.emitEvent(ev)
				}
			}
		}
	}
}

type discordEmbed struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Type        string `json:"type"`
	Footer      *struct {
		Text string `json:"text"`
	} `json:"footer"`
	Author *struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"author"`
	Fields []struct {
		Name   string `json:"name"`
		Value  string `json:"value"`
		Inline bool   `json:"inline"`
	} `json:"fields"`
}

type discordSticker struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Tags        string `json:"tags"`
	FormatType  int    `json:"format_type"`
}

type discordMessage struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"`
	GuildID   string `json:"guild_id"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
	EditedTS  string `json:"edited_timestamp"`
	Type      int    `json:"type"`
	Author    struct {
		ID            string `json:"id"`
		Username      string `json:"username"`
		GlobalName    string `json:"global_name"`
		Discriminator string `json:"discriminator"`
		Bot           bool   `json:"bot"`
	} `json:"author"`
	Member *struct {
		Nick  string   `json:"nick"`
		Roles []string `json:"roles"`
	} `json:"member"`
	Reference *struct {
		MessageID string `json:"message_id"`
		ChannelID string `json:"channel_id"`
		GuildID   string `json:"guild_id"`
	} `json:"reference"`
	Attachments []struct {
		ID          string `json:"id"`
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		URL         string `json:"url"`
		Size        int64  `json:"size"`
	} `json:"attachments"`
	Mentions []struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
	} `json:"mentions"`
	Embeds   []discordEmbed   `json:"embeds"`
	Stickers []discordSticker `json:"stickers"`
}

func formatDiscordEmbeds(embeds []discordEmbed) string {
	var parts []string
	for _, e := range embeds {
		var lines []string
		if e.Author != nil && e.Author.Name != "" {
			lines = append(lines, e.Author.Name)
		}
		if e.Title != "" {
			lines = append(lines, e.Title)
		}
		if e.Description != "" {
			lines = append(lines, e.Description)
		}
		for _, f := range e.Fields {
			lines = append(lines, f.Name+": "+f.Value)
		}
		if e.URL != "" {
			lines = append(lines, e.URL)
		}
		if e.Footer != nil && e.Footer.Text != "" {
			lines = append(lines, e.Footer.Text)
		}
		if len(lines) > 0 {
			parts = append(parts, strings.Join(lines, "\n"))
		}
	}
	return strings.Join(parts, "\n")
}

func (d *discordConn) selfState() (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.botID, d.cfg.Name
}

func (d *discordConn) convertMessage(ctx context.Context, raw json.RawMessage) *EventPayload {
	var m discordMessage
	if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" || m.Author.ID == "" {
		return nil
	}
	botID, _ := d.selfState()
	if m.Author.ID == botID {
		return nil
	}
	if m.Author.Bot && !d.cfg.AllowBotMsgs {
		return nil
	}
	messageType := "private"
	groupID := ""
	if m.GuildID != "" {
		messageType = "group"
		groupID = m.ChannelID
	}
	userID := m.Author.ID
	nickname := firstNonEmpty(d.authorNick(&m), m.Author.GlobalName, m.Author.Username, userID)
	card := firstNonEmpty(d.authorNick(&m), m.Author.GlobalName, m.Author.Username)
	sender := SenderInfo{UserID: userID, Nickname: nickname, Card: card}
	if messageType == "group" {
		roles := []string(nil)
		if m.Member != nil {
			roles = m.Member.Roles
		}
		sender.Role = d.lookupRole(ctx, m.GuildID, userID, roles)
	}

	content := m.Content
	if botID != "" {
		for _, prefix := range []string{"<@!" + botID + ">", "<@" + botID + ">"} {
			if strings.HasPrefix(content, prefix) {
				content = strings.TrimLeft(strings.TrimPrefix(content, prefix), " ")
				break
			}
		}
	}
	textSegs, atList, isToMe := parseDiscordContent(content, m, botID)
	segs := make([]Segment, 0, len(textSegs)+2)
	var quoteID string
	if m.Reference != nil && m.Reference.MessageID != "" {
		quoteID = m.Reference.MessageID
		data := map[string]string{"id": quoteID, "message_id": quoteID}
		if m.Reference.ChannelID != "" {
			data["channel_id"] = m.Reference.ChannelID
		}
		if m.Reference.GuildID != "" {
			data["guild_id"] = m.Reference.GuildID
		}
		segs = append(segs, Segment{Type: "reply", Data: data})
	}
	segs = append(segs, textSegs...)
	textSegsForText := append([]Segment(nil), textSegs...)
	if embedText := formatDiscordEmbeds(m.Embeds); embedText != "" {
		seg := Segment{Type: "text", Data: map[string]string{"text": embedText, "embed": "true"}}
		segs = append(segs, seg)
		textSegsForText = append(textSegsForText, seg)
	}
	for _, st := range m.Stickers {
		label := firstNonEmpty(st.Name, st.Description, st.ID)
		if label == "" {
			continue
		}
		seg := Segment{Type: "text", Data: map[string]string{"text": "[sticker] " + label, "sticker": firstNonEmpty(st.ID, label), "tags": st.Tags}}
		segs = append(segs, seg)
		textSegsForText = append(textSegsForText, seg)
	}
	for _, a := range m.Attachments {
		segType := "file"
		if strings.HasPrefix(strings.ToLower(a.ContentType), "image/") {
			segType = "image"
		}
		segs = append(segs, Segment{
			Type: segType,
			Data: map[string]string{
				"url": a.URL, "name": a.Filename, "id": a.ID,
				"mime": a.ContentType, "size": strconv.FormatInt(a.Size, 10),
			},
			Attach: &Attachment{ID: a.ID, URL: a.URL, Name: a.Filename, Mime: a.ContentType, Size: a.Size},
		})
	}
	text := strings.TrimSpace(joinTextSegments(textSegsForText))
	rawText := m.Content
	if rawText == "" {
		rawText = text
	}
	if rawText == "" && len(segs) > 0 {
		rawText = "[attachment]"
	}
	ts := time.Now().Unix()
	if t, err := time.Parse(time.RFC3339Nano, m.Timestamp); err == nil {
		ts = t.Unix()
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
		MessageID:   m.ID,
		RawMessage:  rawText,
		Text:        text,
		QuoteID:     quoteID,
		Sender:      sender,
		Message:     &Message{Segments: segs, Raw: rawText},
		IsToMe:      isToMe,
		At:          atList,
	}
	return ev
}

func (d *discordConn) convertMessageUpdate(raw json.RawMessage) *EventPayload {
	var m discordMessage
	if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
		return nil
	}
	botID, _ := d.selfState()
	if m.Author.ID != "" && m.Author.ID == botID {
		return nil
	}
	messageType := "private"
	groupID := ""
	if m.GuildID != "" {
		messageType = "group"
		groupID = m.ChannelID
	}
	content := m.Content
	if extra := formatDiscordEmbeds(m.Embeds); extra != "" {
		if content != "" {
			content += "\n" + extra
		} else {
			content = extra
		}
	}
	nickname := firstNonEmpty(m.Author.GlobalName, m.Author.Username, m.Author.ID)
	sender := SenderInfo{UserID: m.Author.ID, Nickname: nickname, Card: nickname}
	ts := time.Now().Unix()
	if t, err := time.Parse(time.RFC3339Nano, firstNonEmpty(m.EditedTS, m.Timestamp)); err == nil {
		ts = t.Unix()
	}
	return &EventPayload{
		Kind:        "notice",
		Type:        "notice.message_update",
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(ts, time.Now().Unix()),
		MessageType: messageType,
		UserID:      m.Author.ID,
		GroupID:     groupID,
		MessageID:   m.ID,
		RawMessage:  content,
		Text:        strings.TrimSpace(content),
		Sender:      sender,
		NoticeType:  "message_update",
		OperatorID:  m.Author.ID,
		Comment:     "edited",
	}
}

func (d *discordConn) convertMessageDelete(raw json.RawMessage) *EventPayload {
	var m struct {
		ID        string `json:"id"`
		ChannelID string `json:"channel_id"`
		GuildID   string `json:"guild_id"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
		return nil
	}
	botID, _ := d.selfState()
	messageType := "private"
	groupID := ""
	if m.GuildID != "" {
		messageType = "group"
		groupID = m.ChannelID
	}
	return &EventPayload{
		Kind:        "notice",
		Type:        "notice.message_delete",
		Adapter:     adapterName,
		BotID:       botID,
		Time:        time.Now().Unix(),
		MessageType: messageType,
		GroupID:     groupID,
		MessageID:   m.ID,
		NoticeType:  "message_delete",
		Comment:     "deleted",
	}
}

func (d *discordConn) authorNick(m *discordMessage) string {
	if m.Member != nil && strings.TrimSpace(m.Member.Nick) != "" {
		return m.Member.Nick
	}
	return ""
}

func parseDiscordContent(content string, m discordMessage, botID string) ([]Segment, []string, bool) {
	names := map[string]string{}
	for _, u := range m.Mentions {
		names[u.ID] = firstNonEmpty(u.GlobalName, u.Username, u.ID)
	}
	var segs []Segment
	var at []string
	isToMe := false
	if botID != "" {
		if strings.Contains(m.Content, "<@"+botID+">") || strings.Contains(m.Content, "<@!"+botID+">") {
			isToMe = true
		}
		for _, u := range m.Mentions {
			if u.ID == botID {
				isToMe = true
			}
		}
	}
	var textBuf strings.Builder
	flush := func() {
		if textBuf.Len() > 0 {
			segs = append(segs, Segment{Type: "text", Data: map[string]string{"text": textBuf.String()}})
			textBuf.Reset()
		}
	}
	for i := 0; i < len(content); {
		if content[i] == '<' && i+2 < len(content) && content[i+1] == '@' {
			end := strings.IndexByte(content[i:], '>')
			if end > 0 {
				inner := content[i+1 : i+end]
				kind := "user"
				if strings.HasPrefix(inner, "@&") {
					kind = "role"
					inner = strings.TrimPrefix(inner, "@&")
				} else {
					inner = strings.TrimPrefix(inner, "@!")
					inner = strings.TrimPrefix(inner, "@")
				}
				if (kind == "role" && inner != "" && !strings.ContainsAny(inner, " \t<>")) || (kind != "role" && isDigits(inner)) {
					flush()
					name := names[inner]
					if kind == "role" {
						name = firstNonEmpty(name, inner)
					} else {
						name = firstNonEmpty(name, inner)
					}
					target := inner
					if kind == "role" {
						target = "role:" + inner
					}
					segs = append(segs, Segment{Type: "at", Data: map[string]string{"qq": target, "id": inner, "name": name}})
					if kind == "user" {
						at = append(at, inner)
					}
					i += end + 1
					continue
				}
			}
		}
		textBuf.WriteByte(content[i])
		i++
	}
	flush()
	return segs, at, isToMe
}

func joinTextSegments(segs []Segment) string {
	var b strings.Builder
	for _, s := range segs {
		if s.Type == "text" {
			b.WriteString(s.Data["text"])
		}
	}
	return b.String()
}

func isDigits(s string) bool {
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

func (d *discordConn) lookupRole(ctx context.Context, guildID, userID string, memberRoles []string) string {
	if guildID == "" || userID == "" {
		return "member"
	}
	info, err := d.guildRoles(ctx, guildID)
	if err != nil {
		return "member"
	}
	if info.ownerID != "" && info.ownerID == userID {
		return "owner"
	}
	if len(info.adminIDs) > 0 {
		for _, rid := range memberRoles {
			if info.adminIDs[rid] {
				return "admin"
			}
		}
	}
	return "member"
}

func (d *discordConn) guildRoles(ctx context.Context, guildID string) (discordGuildInfo, error) {
	now := time.Now()
	d.mu.Lock()
	if info, ok := d.guildCache[guildID]; ok && now.Before(info.expires) {
		d.mu.Unlock()
		return info, nil
	}
	d.mu.Unlock()

	info := discordGuildInfo{adminIDs: map[string]bool{}}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if raw, err := d.rest(callCtx, http.MethodGet, "/guilds/"+guildID, nil); err == nil {
		var g struct {
			OwnerID string `json:"owner_id"`
		}
		if json.Unmarshal(raw, &g) == nil {
			info.ownerID = g.OwnerID
		}
	} else {
		return info, err
	}
	if raw, err := d.rest(callCtx, http.MethodGet, "/guilds/"+guildID+"/roles", nil); err == nil {
		var roles []struct {
			ID          string `json:"id"`
			Permissions string `json:"permissions"`
		}
		if json.Unmarshal(raw, &roles) == nil {
			for _, r := range roles {
				n, ok := new(big.Int).SetString(r.Permissions, 16)
				if !ok {
					n, ok = new(big.Int).SetString(r.Permissions, 10)
				}
				if ok && n.Bit(3) != 0 { // ADMINISTRATOR
					info.adminIDs[r.ID] = true
				}
			}
		}
	}
	info.expires = now.Add(5 * time.Minute)
	d.mu.Lock()
	if len(d.guildCache) > 512 {
		d.guildCache = map[string]discordGuildInfo{}
	}
	d.guildCache[guildID] = info
	d.mu.Unlock()
	return info, nil
}

type discordUpload struct {
	data []byte
	name string
	mime string
}

func (d *discordConn) send(ctx context.Context, target MessageTarget, m *Message) (*SentMessage, error) {
	channelID := ""
	if strings.EqualFold(strings.TrimSpace(target.Type), "group") || strings.TrimSpace(target.GroupID) != "" {
		channelID = strings.TrimSpace(firstNonEmpty(target.GroupID, target.UserID))
	}
	if channelID == "" {
		userID := strings.TrimSpace(target.UserID)
		if userID == "" {
			return nil, errors.New("discord: target channel_id or user_id is required")
		}
		id, err := d.dmChannel(ctx, userID)
		if err != nil {
			return nil, err
		}
		channelID = id
	}

	var contentParts []string
	var replyID string
	var uploads []discordUpload
	for _, seg := range m.Segments {
		switch seg.Type {
		case "text":
			contentParts = append(contentParts, seg.Data["text"])
		case "at":
			t := seg.AtTarget()
			name := seg.AtName()
			if t == "all" || t == "everyone" {
				contentParts = append(contentParts, "@everyone")
			} else if isDigits(t) {
				contentParts = append(contentParts, "<@"+t+">")
			} else if name != "" {
				contentParts = append(contentParts, "@"+strings.TrimPrefix(name, "@"))
			}
		case "reply":
			if replyID == "" {
				replyID = firstNonEmpty(seg.Data["id"], seg.Data["message_id"], seg.Data["seq"])
			}
		case "image", "file", "document", "video", "audio", "record":
			up, err := d.loadImage(ctx, seg)
			if err != nil {
				return nil, err
			}
			uploads = append(uploads, up)
		default:
			// Unsupported segments are skipped (see README).
		}
	}
	content := strings.Join(contentParts, "")
	if content == "" && len(uploads) == 0 {
		return nil, errors.New("discord: no sendable segments")
	}
	chunks := splitDiscordContent(content, 2000)
	if len(chunks) == 0 {
		chunks = []string{""}
	}
	messageID := ""
	for i, chunk := range chunks {
		payload := map[string]any{}
		if chunk != "" {
			payload["content"] = chunk
		}
		if i == 0 && replyID != "" {
			payload["message_reference"] = map[string]any{"message_id": replyID, "fail_if_not_exists": false}
		}
		var raw json.RawMessage
		var err error
		if i == 0 && len(uploads) > 0 {
			raw, err = d.sendMultipart(ctx, channelID, payload, uploads)
			if err != nil {
				return nil, fmt.Errorf("discord: create message with files failed: %w", err)
			}
		} else {
			raw, err = d.rest(ctx, http.MethodPost, "/channels/"+channelID+"/messages", payload)
			if err != nil {
				return nil, fmt.Errorf("discord: create message failed: %w", err)
			}
		}
		var res struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &res) == nil && res.ID != "" {
			messageID = res.ID
		}
	}
	return &SentMessage{MessageID: messageID}, nil
}

// splitDiscordContent splits text into <=limit-rune chunks, preferring
// newline/space boundaries and avoiding cutting through a <mention> token.
func splitDiscordContent(content string, limit int) []string {
	if content == "" {
		return nil
	}
	runes := []rune(content)
	if len(runes) <= limit {
		return []string{content}
	}
	var chunks []string
	for len(runes) > limit {
		cut := limit
		window := runes[:limit]
		best := -1
		for i := len(window) - 1; i >= limit/2; i-- {
			if window[i] == '\n' {
				best = i + 1
				break
			}
		}
		if best <= 0 {
			for i := len(window) - 1; i >= limit/2; i-- {
				if window[i] == ' ' {
					best = i + 1
					break
				}
			}
		}
		if best > 0 {
			cut = best
		}
		prefix := string(runes[:cut])
		if open := strings.LastIndex(prefix, "<"); open > strings.LastIndex(prefix, ">") {
			if rest := string(runes[cut:]); strings.Index(rest, ">") >= 0 && open > 0 {
				cut = open
			}
		}
		if cut <= 0 {
			cut = limit
		}
		chunks = append(chunks, string(runes[:cut]))
		runes = runes[cut:]
	}
	if len(runes) > 0 {
		chunks = append(chunks, string(runes))
	}
	return chunks
}

func (d *discordConn) dmChannel(ctx context.Context, userID string) (string, error) {
	d.mu.Lock()
	if id, ok := d.dmCache[userID]; ok {
		d.mu.Unlock()
		return id, nil
	}
	d.mu.Unlock()
	raw, err := d.rest(ctx, http.MethodPost, "/users/@me/channels", map[string]any{"recipient_id": userID})
	if err != nil {
		return "", fmt.Errorf("discord: open DM channel failed: %w", err)
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || res.ID == "" {
		return "", errors.New("discord: open DM channel returned no id")
	}
	d.mu.Lock()
	d.dmCache[userID] = res.ID
	d.mu.Unlock()
	return res.ID, nil
}

func (d *discordConn) loadImage(ctx context.Context, seg Segment) (discordUpload, error) {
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
			return discordUpload{data: seg.Attach.Data, name: name, mime: mime}, nil
		}
	}
	ref := firstNonEmpty(seg.Data["url"], seg.Data["file"])
	if seg.Attach != nil {
		ref = firstNonEmpty(ref, seg.Attach.URL, seg.Attach.File)
	}
	if ref == "" {
		return discordUpload{}, fmt.Errorf("discord: %s segment has no url or bytes", seg.Type)
	}
	if !strings.HasPrefix(strings.ToLower(ref), "http://") && !strings.HasPrefix(strings.ToLower(ref), "https://") {
		return discordUpload{}, fmt.Errorf("discord: %s file paths are not supported, use URL or bytes", seg.Type)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
	if err != nil {
		return discordUpload{}, err
	}
	// Reuse the adapter HTTP client (proxy aware) without Discord auth header.
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return discordUpload{}, fmt.Errorf("discord: fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return discordUpload{}, fmt.Errorf("discord: fetch image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return discordUpload{}, err
	}
	if len(data) == 0 {
		return discordUpload{}, errors.New("discord: fetched empty image")
	}
	if name == "" {
		name = defaultName
	}
	if mime == "" {
		mime = firstNonEmpty(strings.Split(resp.Header.Get("Content-Type"), ";")[0], http.DetectContentType(data))
	}
	if !strings.Contains(name, ".") {
		switch {
		case strings.Contains(mime, "png"):
			name += ".png"
		case strings.Contains(mime, "gif"):
			name += ".gif"
		case strings.Contains(mime, "webp"):
			name += ".webp"
		case strings.Contains(mime, "jpeg"), strings.Contains(mime, "jpg"):
			name += ".jpg"
		case strings.Contains(mime, "pdf"):
			name += ".pdf"
		case strings.Contains(mime, "text/plain"):
			name += ".txt"
		default:
			if isImage {
				name += ".jpg"
			} else {
				name += ".bin"
			}
		}
	}
	return discordUpload{data: data, name: name, mime: mime}, nil
}

func (d *discordConn) sendMultipart(ctx context.Context, channelID string, payload map[string]any, uploads []discordUpload) (json.RawMessage, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	attachments := make([]map[string]any, 0, len(uploads))
	for i, up := range uploads {
		attachments = append(attachments, map[string]any{"id": i, "filename": up.name})
	}
	payload["attachments"] = attachments
	enc, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if err := writer.WriteField("payload_json", string(enc)); err != nil {
		return nil, err
	}
	for i, up := range uploads {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="files[%d]"; filename="%s"`, i, strings.ReplaceAll(up.name, `"`, "")))
		h.Set("Content-Type", firstNonEmpty(up.mime, "application/octet-stream"))
		part, err := writer.CreatePart(h)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(up.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.APIBase+"/channels/"+channelID+"/messages", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bot "+d.cfg.DiscordToken)
	req.Header.Set("User-Agent", discordAPIUA)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return json.RawMessage(data), nil
}

func (d *discordConn) api(ctx context.Context, action string, params map[string]any) (any, error) {
	return nil, fmt.Errorf("%s: action %q %w", adapterName, action, errDiscordNotSupported)
}
