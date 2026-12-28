package main

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

type lineContentProvider struct {
	Type               string `json:"type"`
	OriginalContentURL string `json:"originalContentUrl"`
}

type lineMentionee struct {
	Index  int    `json:"index"`
	Length int    `json:"length"`
	Type   string `json:"type"`
	UserID string `json:"userId"`
}

type lineMention struct {
	Mentionees []lineMentionee `json:"mentionees"`
}

type lineMessage struct {
	ID              string               `json:"id"`
	Type            string               `json:"type"`
	Text            string               `json:"text"`
	Mention         *lineMention         `json:"mention"`
	ContentProvider *lineContentProvider `json:"contentProvider"`
	FileName        string               `json:"fileName"`
}

type lineSource struct {
	Type       string `json:"type"`
	UserID     string `json:"userId"`
	GroupID    string `json:"groupId"`
	RoomID     string `json:"roomId"`
	GroupName  string `json:"groupName"`
	RoomName   string `json:"roomName"`
	PictureURL string `json:"pictureUrl"`
}

type lineEvent struct {
	Type           string       `json:"type"`
	Mode           string       `json:"mode"`
	Timestamp      int64        `json:"timestamp"`
	ReplyToken     string       `json:"replyToken"`
	WebhookEventID string       `json:"webhookEventId"`
	Source         lineSource   `json:"source"`
	Message        *lineMessage `json:"message"`
	Postback       *struct {
		Data string `json:"data"`
	} `json:"postback"`
}

type lineWebhookPayload struct {
	Destination string      `json:"destination"`
	Events      []lineEvent `json:"events"`
}

func parseLineWebhook(body []byte) (*lineWebhookPayload, error) {
	var payload lineWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// convertLineEvent converts a LINE message event to an emit event. Postback,
// standby, follow/unfollow and other non-message events return nil.
func convertLineEvent(ev lineEvent, botID string, now int64) *EventPayload {
	if ev.Type != "message" {
		return nil
	}
	if strings.EqualFold(ev.Mode, "standby") {
		return nil
	}
	if ev.Message == nil {
		return nil
	}
	src := ev.Source
	srcType := strings.ToLower(strings.TrimSpace(src.Type))
	msgType := "private"
	groupID := ""
	groupName := ""
	userID := strings.TrimSpace(src.UserID)
	switch srcType {
	case "group", "room":
		msgType = "group"
		groupID = strings.TrimSpace(src.GroupID)
		if groupID == "" {
			groupID = strings.TrimSpace(src.RoomID)
		}
		groupName = src.GroupName
		if groupName == "" {
			groupName = src.RoomName
		}
		if userID == "" {
			userID = groupID
		}
	case "user":
		msgType = "private"
	default:
		if userID == "" {
			userID = strings.TrimSpace(src.GroupID)
			if userID == "" {
				userID = strings.TrimSpace(src.RoomID)
			}
		}
	}

	segments := parseLineMessageSegments(ev.Message)
	if len(segments) == 0 {
		segments = []Segment{textSegment("")}
	}
	text := flattenTextSegments(segments)
	rawMessage := text
	if ev.Message.Type == "text" {
		rawMessage = ev.Message.Text
	}
	msgID := strings.TrimSpace(ev.Message.ID)
	if msgID == "" {
		msgID = strings.TrimSpace(ev.WebhookEventID)
	}
	ts := ev.Timestamp
	if ts > 1_000_000_000_000 {
		ts /= 1000
	}
	if ts <= 0 {
		ts = now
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
		Time:        normalizeUnixSeconds(ts),
		MessageType: msgType,
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   msgID,
		RawMessage:  rawMessage,
		Text:        text,
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: userID,
			Role:     "member",
		},
		Message: &Message{Segments: segments, Raw: rawMessage},
		At:      at,
	}
}

func parseLineMessageSegments(m *lineMessage) []Segment {
	msgType := strings.ToLower(strings.TrimSpace(m.Type))
	switch msgType {
	case "text":
		text := m.Text
		if m.Mention != nil && len(m.Mention.Mentionees) > 0 {
			return parseLineTextWithMentions(text, m.Mention.Mentionees)
		}
		if text == "" {
			return nil
		}
		return []Segment{textSegment(text)}
	case "image":
		if m.ContentProvider != nil && strings.EqualFold(m.ContentProvider.Type, "external") {
			url := strings.TrimSpace(m.ContentProvider.OriginalContentURL)
			if url != "" {
				return []Segment{{Type: "image", Data: map[string]string{"url": url, "file": url}}}
			}
		}
		return []Segment{textSegment("[image]")}
	case "video":
		return []Segment{textSegment("[video]")}
	case "audio":
		return []Segment{textSegment("[audio]")}
	case "file":
		return []Segment{textSegment("[file]")}
	case "sticker":
		return []Segment{textSegment("[sticker]")}
	case "location":
		return []Segment{textSegment("[location]")}
	default:
		if msgType == "" {
			return nil
		}
		return []Segment{textSegment("[" + msgType + "]")}
	}
}

func parseLineTextWithMentions(text string, mentionees []lineMentionee) []Segment {
	type item struct {
		start, length int
		mention       lineMentionee
	}
	items := make([]item, 0, len(mentionees))
	for _, m := range mentionees {
		if m.Index < 0 || m.Length < 0 {
			continue
		}
		items = append(items, item{start: m.Index, length: m.Length, mention: m})
	}
	if len(items) == 0 {
		if text == "" {
			return nil
		}
		return []Segment{textSegment(text)}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].start < items[j].start })
	units := utf16.Encode([]rune(text))
	var out []Segment
	cursor := 0
	sliceUTF16 := func(start, end int) string {
		if start < 0 {
			start = 0
		}
		if end > len(units) {
			end = len(units)
		}
		if start >= end {
			return ""
		}
		return string(utf16.Decode(units[start:end]))
	}
	appendText := func(s string) {
		if s == "" {
			return
		}
		if len(out) > 0 && out[len(out)-1].Type == "text" {
			out[len(out)-1].Data["text"] += s
			return
		}
		out = append(out, textSegment(s))
	}
	for _, it := range items {
		if it.start > cursor {
			appendText(sliceUTF16(cursor, it.start))
		}
		label := sliceUTF16(it.start, it.start+it.length)
		if label == "" {
			label = "@user"
		}
		if strings.EqualFold(it.mention.Type, "user") {
			name := strings.TrimPrefix(label, "@")
			data := map[string]string{"name": name, "qq": it.mention.UserID, "user_id": it.mention.UserID}
			out = append(out, Segment{Type: "at", Data: data})
		} else {
			appendText(label)
		}
		if end := it.start + it.length; end > cursor {
			cursor = end
		}
	}
	if cursor < len(units) {
		appendText(sliceUTF16(cursor, len(units)))
	}
	return out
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
