package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

var kookMentionRe = regexp.MustCompile(`\((met|rol)\)([^()]+)\((?:met|rol)\)`)

type kookExtra struct {
	Type        json.RawMessage `json:"type"`
	Body        json.RawMessage `json:"body"`
	GuildID     string          `json:"guild_id"`
	ChannelName string          `json:"channel_name"`
	Role        string          `json:"role"`
	Author      *struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Nickname string `json:"nickname"`
		Bot      bool   `json:"bot"`
	} `json:"author"`
	KMarkdown *struct {
		RawContent  string `json:"raw_content"`
		MentionPart []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			FullName string `json:"full_name"`
		} `json:"mention_part"`
		MentionRolePart []struct {
			Name   string `json:"name"`
			RoleID int64  `json:"role_id"`
		} `json:"mention_role_part"`
	} `json:"kmarkdown"`
}

type kookMessageData struct {
	ChannelType  string          `json:"channel_type"`
	Type         int             `json:"type"`
	TargetID     string          `json:"target_id"`
	AuthorID     string          `json:"author_id"`
	Content      json.RawMessage `json:"content"`
	MsgID        string          `json:"msg_id"`
	MsgTimestamp int64           `json:"msg_timestamp"`
	Nonce        string          `json:"nonce"`
	Extra        kookExtra       `json:"extra"`
	Quote        json.RawMessage `json:"quote"`
}

// parseKookEnvelope decodes a KOOK websocket frame. Binary frames are
// zlib-compressed by KOOK; the caller decompresses before calling this.
func parseKookEnvelope(raw []byte) (signal int, data json.RawMessage, sn *int64, err error) {
	var env struct {
		S  int             `json:"s"`
		D  json.RawMessage `json:"d"`
		SN *int64          `json:"sn"`
	}
	if err = json.Unmarshal(raw, &env); err != nil {
		return 0, nil, nil, err
	}
	return env.S, env.D, env.SN, nil
}

// convertKookMessage converts a KOOK signal-0 message event to an emit event.
// It returns nil for self messages, system messages and unsupported types.
func convertKookMessage(d kookMessageData, botID string, now int64) *EventPayload {
	if d.AuthorID != "" && botID != "" && d.AuthorID == botID {
		return nil
	}
	if d.AuthorID == "" && d.Extra.Author != nil && d.Extra.Author.Bot && d.AuthorID == botID {
		return nil
	}
	if d.Type == 255 { // SYSTEM
		return convertKookSystemEvent(d, botID, now)
	}

	msgType := "group"
	groupID := d.TargetID
	groupName := d.Extra.ChannelName
	switch strings.ToUpper(d.ChannelType) {
	case "PERSON":
		msgType = "private"
		groupID = ""
	case "GROUP":
		msgType = "group"
	case "BROADCAST":
		msgType = "group"
		if groupID == "" {
			groupID = d.TargetID
		}
	default:
		if strings.ToUpper(d.ChannelType) == "" {
			msgType = "private"
			groupID = ""
		}
	}

	var segments []Segment
	if d.Type == 1 || d.Type == 9 || d.Type == 0 {
		raw := rawContentString(d.Content)
		if d.Type == 9 && d.Extra.KMarkdown != nil && d.Extra.KMarkdown.RawContent != "" {
			raw = d.Extra.KMarkdown.RawContent
		}
		names := map[string]string{}
		if d.Extra.KMarkdown != nil {
			for _, m := range d.Extra.KMarkdown.MentionPart {
				name := m.Username
				if name == "" {
					name = m.FullName
				}
				if m.ID != "" && name != "" {
					names[m.ID] = name
				}
			}
		}
		roleNames := map[string]string{}
		if d.Extra.KMarkdown != nil {
			for _, r := range d.Extra.KMarkdown.MentionRolePart {
				if r.RoleID != 0 && r.Name != "" {
					roleNames[itoa64(r.RoleID)] = r.Name
				}
			}
		}
		segments = append(segments, parseKookKMarkdown(raw, names, roleNames)...)
	} else if d.Type == 10 { // CARD
		segments = parseKookCard(rawContentString(d.Content), d.Content)
		if len(segments) == 0 {
			segments = []Segment{textSegment("[card]")}
		}
	} else if d.Type == 2 { // IMAGE
		url := rawContentString(d.Content)
		if url != "" {
			segments = append(segments, Segment{Type: "image", Data: map[string]string{"url": url, "file": url}})
		} else {
			segments = append(segments, textSegment("[image]"))
		}
	} else if d.Type == 3 { // VIDEO
		segments = append(segments, textSegment("[video]"))
	} else if d.Type == 4 { // FILE
		segments = append(segments, textSegment("[file]"))
	} else if d.Type == 8 { // AUDIO
		segments = append(segments, textSegment("[audio]"))
	} else {
		return nil
	}

	quoteID := parseKookQuoteID(d.Quote)
	if quoteID != "" {
		segments = append([]Segment{{Type: "reply", Data: map[string]string{"id": quoteID, "message_id": quoteID}}}, segments...)
	}
	if len(segments) == 0 {
		return nil
	}

	text := flattenTextSegments(segments)
	rawMessage := flattenTextSegments(segments)
	if d.Type == 1 || d.Type == 9 || d.Type == 0 {
		raw := rawContentString(d.Content)
		if d.Type == 9 && d.Extra.KMarkdown != nil && d.Extra.KMarkdown.RawContent != "" {
			raw = d.Extra.KMarkdown.RawContent
		}
		if raw != "" {
			rawMessage = raw
		}
	}

	nickname := d.AuthorID
	if d.Extra.Author != nil {
		if d.Extra.Author.Username != "" {
			nickname = d.Extra.Author.Username
		} else if d.Extra.Author.Nickname != "" {
			nickname = d.Extra.Author.Nickname
		}
	}
	role := normalizeRole(d.Extra.Role)
	uid := d.AuthorID
	if uid == "" && d.Extra.Author != nil {
		uid = d.Extra.Author.ID
	}
	var at []string
	for _, s := range segments {
		if s.Type == "at" {
			if id := s.Data["user_id"]; id != "" {
				at = append(at, id)
			}
		}
	}

	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + msgType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(d.MsgTimestamp/1000, now),
		MessageType: msgType,
		UserID:      uid,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   d.MsgID,
		RawMessage:  rawMessage,
		Text:        text,
		QuoteID:     quoteID,
		Sender: SenderInfo{
			UserID:   uid,
			Nickname: nickname,
			Role:     role,
		},
		Message: &Message{Segments: segments, Raw: rawMessage},
		IsToMe:  containsString(at, botID),
		At:      at,
	}
	if d.MsgTimestamp > 0 && d.MsgTimestamp < 100_000_000_000 {
		ev.Time = d.MsgTimestamp
	}
	return ev
}

// convertKookSystemEvent parses KOOK system messages (type 255), notably
// button click callbacks (extra.type=message_btn_click with extra.body / content
// carrying msg_id, user_id and value) into a notice event.
func convertKookSystemEvent(d kookMessageData, botID string, now int64) *EventPayload {
	eventType := ""
	if strings.TrimSpace(string(d.Extra.Type)) != "" {
		eventType = strings.TrimSpace(rawContentString(d.Extra.Type))
	}
	body := map[string]any{}
	mergeRawObject := func(raw json.RawMessage) {
		if len(raw) == 0 || string(raw) == "null" {
			return
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			for k, v := range obj {
				if _, exists := body[k]; !exists {
					body[k] = v
				}
			}
			return
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(strings.TrimSpace(s), "{") {
			if json.Unmarshal([]byte(s), &obj) == nil && obj != nil {
				for k, v := range obj {
					if _, exists := body[k]; !exists {
						body[k] = v
					}
				}
			}
		}
	}
	mergeRawObject(d.Extra.Body)
	mergeRawObject(d.Content)
	if eventType == "" {
		eventType = strings.TrimSpace(toStr(body["type"]))
	}
	if eventType == "" {
		eventType = "system"
	}
	if eventType == "system" && d.Extra.Body == nil && len(body) == 0 {
		return nil
	}
	userID := firstNonEmptyKook(toStr(body["user_id"]), toStr(body["author_id"]), d.AuthorID)
	msgID := firstNonEmptyKook(toStr(body["msg_id"]), d.MsgID)
	value := firstNonEmptyKook(toStr(body["value"]), toStr(body["data"]), toStr(body["content"]))
	groupID := d.TargetID
	msgType := "group"
	switch strings.ToUpper(strings.TrimSpace(d.ChannelType)) {
	case "PERSON":
		msgType = "private"
		groupID = ""
	case "GROUP", "BROADCAST":
		if groupID == "" {
			groupID = firstNonEmptyKook(toStr(body["channel_id"]), toStr(body["target_id"]))
		}
	default:
		if d.ChannelType == "" {
			msgType = "private"
			groupID = ""
		}
	}
	guildID := firstNonEmptyKook(d.Extra.GuildID, toStr(body["guild_id"]))
	rawBody := ""
	if len(d.Extra.Body) > 0 {
		rawBody = strings.TrimSpace(string(d.Extra.Body))
	}
	if rawBody == "" && value != "" {
		rawBody = value
	}
	segments := []Segment{textSegment(value)}
	nickname := userID
	if d.Extra.Author != nil {
		nickname = firstNonEmptyKook(d.Extra.Author.Username, d.Extra.Author.Nickname, userID)
	}
	ev := &EventPayload{
		Kind:        "notice",
		Type:        "notice." + eventType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(d.MsgTimestamp/1000, now),
		MessageType: msgType,
		SubType:     eventType,
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   firstNonEmptyKook(d.Extra.ChannelName, guildID),
		MessageID:   msgID,
		RawMessage:  rawBody,
		Text:        value,
		NoticeType:  eventType,
		OperatorID:  userID,
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: nickname,
			Role:     normalizeRole(d.Extra.Role),
		},
		Message: &Message{Segments: segments, Raw: rawBody},
	}
	if d.MsgTimestamp > 0 && d.MsgTimestamp < 100_000_000_000 {
		ev.Time = d.MsgTimestamp
	}
	return ev
}

func firstNonEmptyKook(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseKookKMarkdown(raw string, names, roleNames map[string]string) []Segment {
	var out []Segment
	cursor := 0
	for _, loc := range kookMentionRe.FindAllStringSubmatchIndex(raw, -1) {
		if loc[0] > cursor {
			plain := raw[cursor:loc[0]]
			if plain != "" {
				out = append(out, textSegment(plain))
			}
		}
		tag := raw[loc[2]:loc[3]]
		target := strings.TrimSpace(raw[loc[4]:loc[5]])
		if tag == "met" {
			name := names[target]
			if target == "all" {
				name = "all"
			}
			data := map[string]string{"user_id": target, "qq": target}
			if name != "" {
				data["name"] = name
			}
			out = append(out, Segment{Type: "at", Data: data})
		} else if tag == "rol" {
			name := roleNames[target]
			data := map[string]string{"role_id": target, "user_id": target, "qq": target, "role": "true"}
			if name != "" {
				data["name"] = name
			}
			out = append(out, Segment{Type: "at", Data: data})
		}
		cursor = loc[1]
	}
	if cursor < len(raw) {
		tail := raw[cursor:]
		if tail != "" {
			out = append(out, textSegment(tail))
		}
	}
	if len(out) == 0 && raw != "" {
		out = append(out, textSegment(raw))
	}
	return out
}

func parseKookCard(contentStr string, raw json.RawMessage) []Segment {
	var root any
	if len(raw) > 0 && string(raw) != `""` {
		if err := json.Unmarshal(raw, &root); err != nil {
			// content is often a JSON-encoded string containing card JSON.
			root = nil
		}
	}
	if s, ok := root.(string); ok {
		_ = json.Unmarshal([]byte(s), &root)
	}
	if root == nil && contentStr != "" {
		_ = json.Unmarshal([]byte(contentStr), &root)
	}
	var out []Segment
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[string]any:
			typ := strings.ToLower(toStr(x["type"]))
			if typ == "image" || typ == "img" {
				if src := toStr(x["src"]); src != "" {
					out = append(out, Segment{Type: "image", Data: map[string]string{"url": src, "file": src}})
				}
				return
			}
			if typ == "file" || typ == "audio" || typ == "video" {
				out = append(out, textSegment("["+typ+"]"))
				return
			}
			if typ == "plain-text" || typ == "kmarkdown" || typ == "header" || typ == "section" {
				if content := toStr(x["content"]); content != "" {
					out = append(out, textSegment(content))
					return
				}
			}
			for _, key := range []string{"text", "content", "title"} {
				if val, ok := x[key]; ok {
					switch val.(type) {
					case string:
						if s := strings.TrimSpace(toStr(val)); s != "" {
							out = append(out, textSegment(s))
						}
					case map[string]any, []any:
						walk(val)
					}
				}
			}
			for _, key := range []string{"elements", "modules", "fields"} {
				if val, ok := x[key]; ok {
					walk(val)
				}
			}
			for _, key := range []string{"src", "url"} {
				if s := toStr(x[key]); s != "" && (typ == "image" || typ == "img") {
					out = append(out, Segment{Type: "image", Data: map[string]string{"url": s, "file": s}})
				}
			}
		case string:
			if s := strings.TrimSpace(x); s != "" {
				out = append(out, textSegment(s))
			}
		}
	}
	walk(root)
	return out
}

func rawContentString(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

func parseKookQuoteID(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		ID    string `json:"id"`
		MsgID string `json:"msg_id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.ID != "" {
			return obj.ID
		}
		return obj.MsgID
	}
	return ""
}

func flattenTextSegments(segments []Segment) string {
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
			if name != "" {
				b.WriteString("@" + name)
			}
		case "image":
			b.WriteString("[image]")
		}
	}
	return b.String()
}

func eventTime(seconds, now int64) int64 {
	if ts := normalizeUnixSeconds(seconds); ts > 0 {
		return ts
	}
	if now > 0 {
		return normalizeUnixSeconds(now)
	}
	return time.Now().Unix()
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
