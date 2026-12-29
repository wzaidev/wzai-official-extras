package main

import (
	"encoding/json"
	"encoding/xml"
	"html"
	"io"
	"strings"
	"time"
)

type satoriUser struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Nick   string `json:"nick"`
	Avatar string `json:"avatar"`
	IsBot  bool   `json:"is_bot"`
}

type satoriLogin struct {
	Platform string     `json:"platform"`
	User     satoriUser `json:"user"`
	Features []string   `json:"features"`
	SelfID   string     `json:"self_id"`
	Status   any        `json:"status"`
}

type satoriChannel struct {
	ID   string `json:"id"`
	Type int    `json:"type"`
	Name string `json:"name"`
}

type satoriGuild struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
}

type satoriMember struct {
	Role string `json:"role"`
	Nick string `json:"nick"`
}

type satoriQuote struct {
	ID      string     `json:"id"`
	Content string     `json:"content"`
	Author  satoriUser `json:"author"`
	UserID  string     `json:"user_id"`
}

type satoriMessage struct {
	ID      string       `json:"id"`
	Content string       `json:"content"`
	Quote   *satoriQuote `json:"quote"`
}

type satoriEventData struct {
	Type      string         `json:"type"`
	SN        int64          `json:"sn"`
	Timestamp int64          `json:"timestamp"`
	Message   *satoriMessage `json:"message"`
	User      *satoriUser    `json:"user"`
	Channel   *satoriChannel `json:"channel"`
	Guild     *satoriGuild   `json:"guild"`
	Member    *satoriMember  `json:"member"`
	Login     *satoriLogin   `json:"login"`
	Operator  *satoriUser    `json:"operator"`
	Button    map[string]any `json:"button"`
}

func (l satoriLogin) userID() string {
	if l.User.ID != "" {
		return l.User.ID
	}
	return l.SelfID
}

func (l satoriLogin) nickname() string {
	if l.User.Nick != "" {
		return l.User.Nick
	}
	if l.User.Name != "" {
		return l.User.Name
	}
	return l.userID()
}

// convertSatoriEvent converts message-created and interaction/button events.
func convertSatoriEvent(ev satoriEventData, defaultLogin satoriLogin, now int64) *EventPayload {
	switch strings.ToLower(strings.TrimSpace(ev.Type)) {
	case "", "message-created":
		return convertSatoriMessageEvent(ev, defaultLogin, now)
	case "interaction/button", "interaction.button":
		return convertSatoriButtonEvent(ev, defaultLogin, now)
	default:
		return nil
	}
}

func convertSatoriButtonEvent(ev satoriEventData, defaultLogin satoriLogin, now int64) *EventPayload {
	login := defaultLogin
	if ev.Login != nil && (ev.Login.userID() != "" || ev.Login.Platform != "") {
		login = *ev.Login
	}
	botID := login.userID()
	user := ev.Operator
	if user == nil {
		user = ev.User
	}
	userID := ""
	nickname := ""
	if user != nil {
		userID = user.ID
		nickname = user.Nick
		if nickname == "" {
			nickname = user.Name
		}
		if nickname == "" {
			nickname = userID
		}
	}
	button := ev.Button
	if button == nil {
		button = map[string]any{}
	}
	btnID := strings.TrimSpace(toStr(button["id"]))
	argText := ""
	if args, ok := button["arguments"]; ok && args != nil {
		switch x := args.(type) {
		case string:
			argText = strings.TrimSpace(x)
		default:
			if raw, err := json.Marshal(x); err == nil && string(raw) != "null" {
				argText = string(raw)
			}
		}
	}
	text := btnID
	if argText != "" {
		if text != "" {
			text += " " + argText
		} else {
			text = argText
		}
	}
	if text == "" {
		text = "[button]"
	}
	raw, _ := json.Marshal(button)
	msgType := "private"
	groupID := ""
	groupName := ""
	role := "member"
	if ev.Guild != nil && ev.Guild.ID != "" {
		msgType = "group"
		if ev.Channel != nil {
			groupID = ev.Channel.ID
		}
		if groupID == "" {
			groupID = ev.Guild.ID
		}
		groupName = ev.Guild.Name
		if ev.Member != nil {
			role = normalizeRole(ev.Member.Role)
		}
	}
	ts := ev.Timestamp
	if ts <= 0 {
		ts = now
	}
	return &EventPayload{
		Kind:        "notice",
		Type:        "notice.interaction.button",
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(ts, now),
		MessageType: msgType,
		SubType:     "interaction/button",
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   btnID,
		RawMessage:  string(raw),
		Text:        text,
		NoticeType:  "interaction/button",
		OperatorID:  userID,
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: nickname,
			Role:     role,
		},
		Message: &Message{Segments: []Segment{textSegment(text)}, Raw: string(raw)},
	}
}

// convertSatoriMessageEvent converts a Satori "message-created" event to an
// emit event. It returns nil for self messages and other event types.
func convertSatoriMessageEvent(ev satoriEventData, defaultLogin satoriLogin, now int64) *EventPayload {
	if ev.Type != "" && ev.Type != "message-created" {
		return nil
	}
	if ev.Message == nil || ev.User == nil {
		return nil
	}
	login := defaultLogin
	if ev.Login != nil && (ev.Login.userID() != "" || ev.Login.Platform != "") {
		if ev.Login.User.ID != "" || ev.Login.Platform != "" {
			login = *ev.Login
		}
	}
	botID := login.userID()
	user := *ev.User
	if botID != "" && user.ID == botID {
		return nil
	}
	channelID := ""
	if ev.Channel != nil {
		channelID = ev.Channel.ID
	}
	msgType := "private"
	groupID := ""
	groupName := ""
	role := "member"
	if ev.Guild != nil && ev.Guild.ID != "" {
		msgType = "group"
		// Satori sends to channel_id; wzai's group_id is the send target.
		groupID = channelID
		if groupID == "" {
			groupID = ev.Guild.ID
		}
		groupName = ev.Guild.Name
		if ev.Member != nil {
			role = normalizeRole(ev.Member.Role)
		}
	}

	quoteID := ""
	if ev.Message.Quote != nil {
		quoteID = ev.Message.Quote.ID
	}
	segments := parseSatoriContent(ev.Message.Content)
	if quoteID != "" {
		segments = append([]Segment{{Type: "reply", Data: map[string]string{
			"id": quoteID, "message_id": quoteID,
		}}}, segments...)
	}
	if len(segments) == 0 {
		segments = []Segment{textSegment("")}
	}
	text := flattenTextSegments(segments)
	if text == "" {
		// XML parsing produced nothing (or literal text): fall back to the raw
		// content so plain text messages are never lost.
		plain := stripSatoriTags(ev.Message.Content)
		if plain != "" {
			segments = []Segment{textSegment(plain)}
			text = plain
		}
	}
	nickname := user.Nick
	if nickname == "" {
		nickname = user.Name
	}
	if nickname == "" {
		nickname = user.ID
	}
	timestamp := ev.Timestamp
	if timestamp <= 0 {
		timestamp = now
	}
	var at []string
	for _, s := range segments {
		if s.Type == "at" {
			if uid := s.Data["user_id"]; uid != "" {
				at = append(at, uid)
			}
		}
	}
	return &EventPayload{
		Kind:        "message",
		Type:        "message." + msgType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(timestamp, now),
		MessageType: msgType,
		UserID:      user.ID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   ev.Message.ID,
		RawMessage:  ev.Message.Content,
		Text:        text,
		QuoteID:     quoteID,
		Sender: SenderInfo{
			UserID:   user.ID,
			Nickname: nickname,
			Role:     role,
		},
		Message: &Message{Segments: segments, Raw: ev.Message.Content},
		IsToMe:  containsString(at, botID),
		At:      at,
	}
}

func parseSatoriContent(content string) []Segment {
	if content == "" {
		return nil
	}
	// Strip XML-invalid control characters and wrap the fragment.
	wrapped := "<root>" + content + "</root>"
	dec := xml.NewDecoder(strings.NewReader(wrapped))
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	var out []Segment
	skipDepth := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Malformed XML: fall back to a plain-text rendering of the fragment.
			if len(out) == 0 {
				plain := stripSatoriTags(content)
				if plain != "" {
					return []Segment{textSegment(plain)}
				}
			}
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if skipDepth > 0 {
				skipDepth++
				continue
			}
			attr := func(keys ...string) string {
				for _, k := range keys {
					for _, a := range t.Attr {
						if strings.EqualFold(a.Name.Local, k) {
							return a.Value
						}
					}
				}
				return ""
			}
			switch name {
			case "quote":
				id := attr("id")
				if id != "" {
					out = append(out, Segment{Type: "reply", Data: map[string]string{"id": id, "message_id": id}})
				}
				skipDepth = 1
			case "at":
				id := attr("id")
				nameAttr := attr("name")
				data := map[string]string{}
				if id != "" {
					data["user_id"] = id
					data["qq"] = id
				}
				if nameAttr != "" {
					data["name"] = nameAttr
				}
				if len(data) > 0 {
					if data["user_id"] == "all" {
						data["all"] = "true"
					}
					out = append(out, Segment{Type: "at", Data: data})
				}
			case "img", "image":
				src := attr("src")
				if src != "" {
					out = append(out, Segment{Type: "image", Data: map[string]string{"url": src, "file": src}})
				}
			case "file":
				d := map[string]string{}
				if src := attr("src", "url", "file"); src != "" {
					d["url"] = src
					d["file"] = src
				}
				if name := attr("name", "title"); name != "" {
					d["name"] = name
				}
				if size := attr("size"); size != "" {
					d["size"] = size
				}
				if mime := attr("mime", "type"); mime != "" {
					d["mime"] = mime
				}
				if len(d) == 0 {
					d["placeholder"] = "true"
				}
				out = append(out, Segment{Type: "file", Data: d})
				skipDepth = 1
			case "audio", "record":
				d := map[string]string{}
				if src := attr("src", "url", "file"); src != "" {
					d["url"] = src
					d["file"] = src
				}
				if name := attr("name", "title"); name != "" {
					d["name"] = name
				}
				if len(d) == 0 {
					d["placeholder"] = "true"
				}
				out = append(out, Segment{Type: "audio", Data: d})
				skipDepth = 1
			case "video":
				d := map[string]string{}
				if src := attr("src", "url", "file"); src != "" {
					d["url"] = src
					d["file"] = src
				}
				if name := attr("name", "title"); name != "" {
					d["name"] = name
				}
				if len(d) == 0 {
					d["placeholder"] = "true"
				}
				out = append(out, Segment{Type: "video", Data: d})
				skipDepth = 1
			case "face":
				d := map[string]string{}
				if id := attr("id"); id != "" {
					d["id"] = id
				}
				if nameAttr := attr("name"); nameAttr != "" {
					d["name"] = nameAttr
				}
				if len(d) == 0 {
					d["placeholder"] = "true"
				}
				out = append(out, Segment{Type: "face", Data: d})
			case "br":
				out = appendTextSegment(out, "\n")
			case "p":
				// paragraph wrapper, text children are preserved
			case "message":
				// forward wrapper
			}
		case xml.EndElement:
			if skipDepth > 0 {
				skipDepth--
			}
		case xml.CharData:
			if skipDepth == 0 {
				s := string(t)
				if s != "" {
					out = appendTextSegment(out, html.UnescapeString(s))
				}
			}
		}
	}
	return out
}

func appendTextSegment(out []Segment, s string) []Segment {
	if s == "" {
		return out
	}
	if len(out) > 0 && out[len(out)-1].Type == "text" {
		out[len(out)-1].Data["text"] += s
		return out
	}
	return append(out, textSegment(s))
}

func stripSatoriTags(content string) string {
	var b strings.Builder
	inTag := false
	for _, r := range content {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return html.UnescapeString(strings.TrimSpace(b.String()))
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
		case "file":
			b.WriteString("[file]")
		case "audio", "record":
			b.WriteString("[audio]")
		case "video":
			b.WriteString("[video]")
		case "face":
			if name := s.Data["name"]; name != "" {
				b.WriteString("[face:" + name + "]")
			} else if id := s.Data["id"]; id != "" {
				b.WriteString("[face:" + id + "]")
			} else {
				b.WriteString("[face]")
			}
		}
	}
	return b.String()
}

func buildSatoriContent(m *Message) string {
	var b strings.Builder
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			b.WriteString(xmlEscape(s.Data["text"]))
		case "at":
			id := strings.TrimSpace(s.Data["user_id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["qq"])
			}
			if id != "" {
				b.WriteString(`<at id="` + xmlAttrEscape(id) + `"/>`)
			} else if name := strings.TrimSpace(s.Data["name"]); name != "" {
				b.WriteString(`<at name="` + xmlAttrEscape(name) + `"/>`)
			}
		case "image":
			src := SegmentImageSource(s)
			if src != "" {
				b.WriteString(`<img src="` + xmlAttrEscape(src) + `"/>`)
			}
		case "reply":
			id := strings.TrimSpace(s.Data["id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["message_id"])
			}
			if id != "" {
				b.WriteString(`<reply id="` + xmlAttrEscape(id) + `"/>`)
			}
		default:
			if s.Type != "" {
				b.WriteString(xmlEscape("[" + s.Type + "]"))
			}
		}
	}
	return b.String()
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

func xmlAttrEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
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

// jsonRawString is a small helper for extracting nested JSON strings.
func jsonRawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}
