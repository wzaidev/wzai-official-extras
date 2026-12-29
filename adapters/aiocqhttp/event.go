package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

type onebotEvent struct {
	PostType    string          `json:"post_type"`
	MessageType string          `json:"message_type"`
	SubType     string          `json:"sub_type"`
	NoticeType  string          `json:"notice_type"`
	RequestType string          `json:"request_type"`
	MetaType    string          `json:"meta_event_type"`
	Time        int64           `json:"time"`
	SelfID      int64           `json:"self_id"`
	UserID      int64           `json:"user_id"`
	GroupID     int64           `json:"group_id"`
	MessageID   int64           `json:"message_id"`
	MessageSeq  int64           `json:"message_seq"`
	RawMessage  string          `json:"raw_message"`
	Message     json.RawMessage `json:"message"`
	TargetID    int64           `json:"target_id"`
	OperatorID  int64           `json:"operator_id"`
	GroupName   string          `json:"group_name"`
	Flag        string          `json:"flag"`
	Comment     string          `json:"comment"`
	Sender      struct {
		UserID   int64  `json:"user_id"`
		Nickname string `json:"nickname"`
		Card     string `json:"card"`
		Role     string `json:"role"`
	} `json:"sender"`
}

// convertOnebotEvent converts an OneBot v11 event into an adapter.emit event
// payload. It returns nil for self messages, meta events and unsupported
// post types.
func convertOnebotEvent(raw []byte, defaultBotID string, now int64) *EventPayload {
	var ob onebotEvent
	if err := json.Unmarshal(raw, &ob); err != nil {
		return nil
	}
	selfID := ""
	if ob.SelfID != 0 {
		selfID = strconv.FormatInt(ob.SelfID, 10)
	} else {
		selfID = defaultBotID
	}
	switch ob.PostType {
	case "message", "message_sent":
		if ob.PostType == "message_sent" {
			return nil
		}
		userID := formatOnebotID(ob.UserID)
		if ob.SelfID != 0 && ob.UserID == ob.SelfID {
			return nil
		}
		if defaultBotID != "" && userID == defaultBotID {
			return nil
		}
		msgType := strings.ToLower(strings.TrimSpace(ob.MessageType))
		if msgType == "" {
			if ob.GroupID != 0 {
				msgType = "group"
			} else {
				msgType = "private"
			}
		}
		groupID := ""
		if ob.GroupID != 0 {
			groupID = formatOnebotID(ob.GroupID)
		}
		senderUserID := formatOnebotID(ob.Sender.UserID)
		if senderUserID == "" {
			senderUserID = userID
		}
		role := "member"
		if msgType == "group" {
			role = normalizeRole(ob.Sender.Role)
		}
		segments, parsedText, ok := parseOnebotMessage(ob.Message)
		if !ok || len(segments) == 0 {
			if ob.RawMessage == "" {
				return nil
			}
			segments = []Segment{textSegment(ob.RawMessage)}
			parsedText = ob.RawMessage
		}
		text := flattenEventSegments(segments)
		if text == "" {
			text = parsedText
		}
		rawMessage := ob.RawMessage
		if rawMessage == "" {
			rawMessage = text
		}
		msgID := formatOnebotID(ob.MessageID)
		if msgID == "" && ob.MessageSeq != 0 {
			msgID = formatOnebotID(ob.MessageSeq)
		}
		var at []string
		quoteID := ""
		for _, seg := range segments {
			switch seg.Type {
			case "at":
				if qq := nonEmpty(seg.Data["qq"], seg.Data["user_id"]); qq != "" {
					at = append(at, qq)
				}
			case "reply":
				quoteID = nonEmpty(seg.Data["id"], seg.Data["message_id"])
			}
		}
		return &EventPayload{
			Kind:        "message",
			Type:        "message." + msgType,
			Adapter:     adapterName,
			BotID:       selfID,
			Time:        eventTime(ob.Time, now),
			MessageType: msgType,
			SubType:     ob.SubType,
			UserID:      userID,
			GroupID:     groupID,
			GroupName:   ob.GroupName,
			MessageID:   msgID,
			RawMessage:  rawMessage,
			Text:        text,
			QuoteID:     quoteID,
			Sender: SenderInfo{
				UserID:   senderUserID,
				Nickname: ob.Sender.Nickname,
				Card:     ob.Sender.Card,
				Role:     role,
			},
			Message: &Message{Segments: segments, Raw: rawMessage},
			IsToMe:  containsString(at, selfID),
			At:      at,
		}

	case "notice":
		typ := "notice"
		if ob.NoticeType != "" {
			typ += "." + ob.NoticeType
		}
		if ob.SubType != "" {
			typ += "." + ob.SubType
		}
		ev := &EventPayload{
			Kind:       "notice",
			Type:       typ,
			Adapter:    adapterName,
			BotID:      selfID,
			Time:       eventTime(ob.Time, now),
			SubType:    ob.SubType,
			UserID:     formatOnebotID(ob.UserID),
			GroupID:    formatOnebotID(ob.GroupID),
			OperatorID: formatOnebotID(ob.OperatorID),
			NoticeType: ob.NoticeType,
			MessageID:  formatOnebotID(ob.MessageID),
			Sender: SenderInfo{
				UserID:   nonEmpty(formatOnebotID(ob.Sender.UserID), formatOnebotID(ob.UserID)),
				Nickname: ob.Sender.Nickname,
				Card:     ob.Sender.Card,
				Role:     normalizeRole(ob.Sender.Role),
			},
		}
		return ev

	case "request":
		typ := "request"
		if ob.RequestType != "" {
			typ += "." + ob.RequestType
		}
		if ob.SubType != "" {
			typ += "." + ob.SubType
		}
		return &EventPayload{
			Kind:        "request",
			Type:        typ,
			Adapter:     adapterName,
			BotID:       selfID,
			Time:        eventTime(ob.Time, now),
			SubType:     ob.SubType,
			UserID:      formatOnebotID(ob.UserID),
			GroupID:     formatOnebotID(ob.GroupID),
			RequestType: ob.RequestType,
			Flag:        ob.Flag,
			Comment:     ob.Comment,
			Sender: SenderInfo{
				UserID: formatOnebotID(ob.UserID),
				Role:   "member",
			},
		}

	case "meta_event":
		if ob.MetaType == "" || ob.MetaType == "lifecycle" || ob.MetaType == "heartbeat" {
			return nil
		}
		return &EventPayload{
			Kind:     "meta_event",
			Type:     "meta_event." + ob.MetaType,
			Adapter:  adapterName,
			BotID:    selfID,
			Time:     eventTime(ob.Time, now),
			SubType:  ob.SubType,
			MetaType: ob.MetaType,
			Sender:   SenderInfo{},
		}
	}
	return nil
}

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func formatOnebotID(n int64) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

func parseOnebotMessage(raw json.RawMessage) ([]Segment, string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, "", false
	}
	if trimmed[0] == '[' {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		var arr []struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if err := dec.Decode(&arr); err != nil {
			return nil, "", false
		}
		segments := make([]Segment, 0, len(arr))
		var text strings.Builder
		for _, item := range arr {
			data := map[string]string{}
			for k, v := range item.Data {
				data[k] = toStr(v)
			}
			seg := convertOnebotSegment(item.Type, data)
			if seg.Type == "text" {
				text.WriteString(seg.Data["text"])
			}
			segments = append(segments, seg)
		}
		return segments, text.String(), true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, "", false
	}
	return parseCQString(s)
}

func convertOnebotSegment(segType string, data map[string]string) Segment {
	switch strings.ToLower(strings.TrimSpace(segType)) {
	case "text":
		return Segment{Type: "text", Data: map[string]string{"text": data["text"]}}
	case "at":
		qq := strings.TrimSpace(data["qq"])
		if qq == "" {
			qq = strings.TrimSpace(data["user_id"])
		}
		d := map[string]string{"qq": qq, "user_id": qq}
		if name := strings.TrimSpace(data["name"]); name != "" {
			d["name"] = name
		}
		return Segment{Type: "at", Data: d}
	case "image":
		file := strings.TrimSpace(data["file"])
		url := strings.TrimSpace(data["url"])
		if file == "" {
			file = url
		}
		if url == "" && (strings.HasPrefix(file, "http://") || strings.HasPrefix(file, "https://")) {
			url = file
		}
		d := map[string]string{}
		if file != "" {
			d["file"] = file
		}
		if url != "" {
			d["url"] = url
		}
		return Segment{Type: "image", Data: d}
	case "reply":
		id := strings.TrimSpace(data["id"])
		if id == "" {
			id = strings.TrimSpace(data["message_id"])
		}
		return Segment{Type: "reply", Data: map[string]string{"id": id, "message_id": id}}
	case "face":
		d := map[string]string{}
		if id := strings.TrimSpace(data["id"]); id != "" {
			d["id"] = id
		}
		return Segment{Type: "face", Data: d}
	case "record", "audio":
		return onebotMediaSegment("record", data)
	case "video":
		return onebotMediaSegment("video", data)
	case "file":
		seg := onebotMediaSegment("file", data)
		if name := strings.TrimSpace(data["name"]); name != "" {
			seg.Data["name"] = name
		}
		return seg
	case "forward":
		d := map[string]string{}
		if id := strings.TrimSpace(nonEmpty(data["id"], data["forward_id"])); id != "" {
			d["id"] = id
		}
		return Segment{Type: "forward", Data: d}
	default:
		t := strings.TrimSpace(segType)
		if t == "" {
			t = "unknown"
		}
		return Segment{Type: "text", Data: map[string]string{"text": "[" + t + "]"}}
	}
}

func onebotMediaSegment(segType string, data map[string]string) Segment {
	d := map[string]string{}
	file := strings.TrimSpace(data["file"])
	url := strings.TrimSpace(data["url"])
	if url == "" && (strings.HasPrefix(file, "http://") || strings.HasPrefix(file, "https://")) {
		url = file
	}
	if file == "" {
		file = url
	}
	if file != "" {
		d["file"] = file
	}
	if url != "" {
		d["url"] = url
	}
	if p := strings.TrimSpace(data["path"]); p != "" {
		d["path"] = p
	}
	return Segment{Type: segType, Data: d}
}

var cqUnescape = strings.NewReplacer("&#91;", "[", "&#93;", "]", "&#44;", ",", "&amp;", "&")

func parseCQString(s string) ([]Segment, string, bool) {
	var segments []Segment
	var text strings.Builder
	rest := s
	for {
		idx := strings.Index(rest, "[CQ:")
		if idx < 0 {
			if rest != "" {
				plain := cqUnescape.Replace(rest)
				text.WriteString(plain)
				segments = append(segments, textSegment(plain))
			}
			break
		}
		if idx > 0 {
			plain := cqUnescape.Replace(rest[:idx])
			text.WriteString(plain)
			segments = append(segments, textSegment(plain))
		}
		end := strings.Index(rest[idx:], "]")
		if end < 0 {
			break
		}
		body := rest[idx+len("[CQ:") : idx+end]
		rest = rest[idx+end+1:]
		parts := strings.Split(body, ",")
		if len(parts) == 0 {
			continue
		}
		segType := strings.TrimSpace(parts[0])
		data := map[string]string{}
		for _, kv := range parts[1:] {
			if i := strings.Index(kv, "="); i > 0 {
				data[strings.TrimSpace(kv[:i])] = cqUnescape.Replace(kv[i+1:])
			}
		}
		segments = append(segments, convertOnebotSegment(segType, data))
	}
	return segments, text.String(), true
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
				name = s.Data["qq"]
			}
			if name == "" {
				name = s.Data["user_id"]
			}
			if name != "" {
				b.WriteString("@" + name)
			}
		case "image":
			b.WriteString("[image]")
		case "face":
			b.WriteString("[face]")
		case "record", "audio":
			b.WriteString("[record]")
		case "video":
			b.WriteString("[video]")
		case "file":
			b.WriteString("[file]")
		case "forward":
			b.WriteString("[forward]")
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
