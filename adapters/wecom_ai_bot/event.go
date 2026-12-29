package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func toStrAny(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func getStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := toStrAny(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func getInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				return n
			}
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n
			}
		case float64:
			return int64(x)
		case int64:
			return x
		case int:
			return int64(x)
		}
	}
	return 0
}

// convertAIEvent converts an aibot_msg_callback / aibot_event_callback body
// into a host EventPayload.
func convertAIEvent(body map[string]any, botID string, botName string, now time.Time) *EventPayload {
	msgType := strings.ToLower(strings.TrimSpace(getStr(body, "msgtype")))
	eventObj := asMap(body["event"])
	if msgType == "" && len(eventObj) > 0 {
		msgType = "event"
	}
	from := asMap(body["from"])
	fromUser := strings.TrimSpace(getStr(from, "userid"))
	if fromUser == "" {
		fromUser = strings.TrimSpace(getStr(body, "from_userid", "userid"))
	}
	if fromUser == "" {
		return nil
	}
	if botID != "" && fromUser == botID {
		return nil
	}
	if botName != "" && fromUser == botName {
		return nil
	}
	messageType := "private"
	groupID := ""
	if strings.EqualFold(getStr(body, "chattype"), "group") {
		messageType = "group"
		groupID = strings.TrimSpace(getStr(body, "chatid"))
	}
	segments := make([]Segment, 0, 2)
	var textParts []string
	var ats []string
	switch msgType {
	case "text":
		content := getStr(asMap(body["text"]), "content")
		if botName != "" && strings.Contains(content, "@"+botName) {
			content = strings.TrimSpace(strings.ReplaceAll(content, "@"+botName, ""))
			segments = append(segments, Segment{Type: "at", Data: map[string]string{"qq": botName, "name": botName}})
			ats = append(ats, botName)
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": content}})
		textParts = append(textParts, content)
	case "image":
		img := asMap(body["image"])
		url := getStr(img, "url")
		seg := Segment{Type: "image", Data: map[string]string{"url": url, "aeskey": getStr(img, "aeskey")}}
		if url != "" {
			seg.Attach = &Attachment{URL: url}
		}
		segments = append(segments, seg)
		textParts = append(textParts, "[图片]")
	case "file":
		file := asMap(body["file"])
		url := getStr(file, "url")
		name := getStr(file, "name", "file_name")
		seg := Segment{Type: "file", Data: map[string]string{"url": url, "aeskey": getStr(file, "aeskey"), "name": name}}
		if url != "" {
			seg.Attach = &Attachment{URL: url, Name: name}
		}
		segments = append(segments, seg)
		textParts = append(textParts, "[文件]")
	case "voice":
		v := asMap(body["voice"])
		seg := Segment{Type: "voice", Data: map[string]string{"url": getStr(v, "url"), "aeskey": getStr(v, "aeskey"), "media_id": getStr(v, "media_id")}}
		segments = append(segments, seg)
		textParts = append(textParts, "[语音]")
	case "video":
		v := asMap(body["video"])
		seg := Segment{Type: "video", Data: map[string]string{"url": getStr(v, "url"), "aeskey": getStr(v, "aeskey"), "media_id": getStr(v, "media_id"), "name": getStr(v, "name")}}
		segments = append(segments, seg)
		textParts = append(textParts, "[视频]")
	case "mixed":
		items, _ := asMap(body["mixed"])["msg_item"].([]any)
		var imageSegs []Segment
		for _, raw := range items {
			item := asMap(raw)
			switch strings.ToLower(getStr(item, "msgtype")) {
			case "text":
				if content := getStr(asMap(item["text"]), "content"); content != "" {
					textParts = append(textParts, content)
				}
			case "image":
				img := asMap(item["image"])
				url := getStr(img, "url")
				seg := Segment{Type: "image", Data: map[string]string{"url": url, "aeskey": getStr(img, "aeskey")}}
				if url != "" {
					seg.Attach = &Attachment{URL: url}
				}
				imageSegs = append(imageSegs, seg)
			}
		}
		joined := strings.Join(textParts, " ")
		textParts = nil
		if joined != "" {
			textParts = append(textParts, joined)
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": joined}})
		} else if len(imageSegs) > 0 {
			textParts = append(textParts, "[图片]")
		}
		segments = append(segments, imageSegs...)
	case "event":
		eventType := getStr(eventObj, "eventtype", "type")
		if eventType == "" {
			eventType = "event"
		}
		text := ""
		data := map[string]string{"event": eventType}
		switch strings.ToLower(eventType) {
		case "template_card_event":
			tc := asMap(eventObj["template_card_event"])
			if len(tc) == 0 {
				tc = asMap(body["template_card_event"])
			}
			key := getStr(tc, "event_key")
			if key == "" {
				key = getStr(eventObj, "event_key")
			}
			taskID := getStr(tc, "task_id")
			if taskID == "" {
				taskID = getStr(eventObj, "task_id")
			}
			cardType := getStr(tc, "card_type")
			if cardType == "" {
				cardType = getStr(eventObj, "card_type")
			}
			buttonKey := getStr(tc, "button_key", "selected_type")
			if buttonKey == "" {
				buttonKey = getStr(eventObj, "button_key", "selected_type")
			}
			payload := getStr(tc, "option_ids", "response_code")
			data["event_key"] = key
			data["task_id"] = taskID
			data["card_type"] = cardType
			data["button_key"] = buttonKey
			if key != "" {
				text = key
			}
			if cb, ok := decodeButtonCallback(key); ok {
				data["callback_key"] = cb.Key
				data["callback_value"] = cb.Value
				if cb.Value != "" {
					text = cb.Value
				}
			}
			if payload != "" {
				data["callback_value"] = payload
			}
		case "button_callback", "button_event", "click":
			rawKey := getStr(eventObj, "button_key", "event_key")
			if rawKey == "" {
				rawKey = getStr(body, "button_key", "event_key")
			}
			if cb, ok := decodeButtonCallback(rawKey); ok {
				data["callback_key"] = cb.Key
				data["callback_value"] = cb.Value
				if cb.Value != "" {
					text = cb.Value
				} else {
					text = cb.Key
				}
			} else if rawKey != "" {
				text = rawKey
			}
		case "welcome_msg", "enter_chat", "welcome":
			wm := asMap(eventObj["welcome_msg"])
			if len(wm) == 0 {
				wm = asMap(body["welcome_msg"])
			}
			if content := getStr(asMap(wm["text"]), "content"); content != "" {
				text = content
			}
			if text == "" {
				text = "[" + eventType + "事件]"
			}
		}
		if text == "" {
			text = "[" + eventType + "事件]"
		}
		if len(data) == 1 && data["event"] == "event" {
			data = nil
		}
		segments = append(segments, Segment{Type: "text", Data: dataOrText(data, text)})
		textParts = append(textParts, text)
	default:
		if msgType == "" {
			msgType = "unknown"
		}
		text := "[" + msgType + "消息]"
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		textParts = append(textParts, text)
	}
	text := strings.Join(textParts, "\n")
	if text == "" {
		text = "[未知消息]"
		if len(segments) == 0 {
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		}
	}
	messageID := strings.TrimSpace(getStr(body, "msgid"))
	if messageID == "" {
		messageID = fmt.Sprintf("wecomai-%s-%d", fromUser, now.UnixNano())
	}
	ts := getInt64(body, "create_time")
	if ts <= 0 {
		ts = now.Unix()
	} else if ts > 1_000_000_000_000 {
		ts /= 1000
	}
	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        ts,
		MessageType: messageType,
		UserID:      fromUser,
		GroupID:     groupID,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  text,
		Sender: SenderInfo{
			UserID:   fromUser,
			Nickname: fromUser,
		},
		Message: &Message{Segments: segments, Raw: text},
		IsToMe:  true,
		At:      ats,
	}
	if msgType == "event" {
		ev.SubType = strings.ToLower(getStr(eventObj, "eventtype", "type"))
	}
	return ev
}

func dataOrText(data map[string]string, text string) map[string]string {
	if len(data) == 0 {
		return map[string]string{"text": text}
	}
	data["text"] = text
	return data
}

// ButtonCallback is the decoded form of an encoded button callback key.
type ButtonCallback struct {
	Key   string
	Value string
}

// decodeButtonCallback decodes AI Bot button callback keys. It accepts plain
// keys, "button:" / "button_" prefixes, and base64/base64url encoded payloads
// containing either JSON {"key","value"} or "key|value" / "key:value".
func decodeButtonCallback(raw string) (ButtonCallback, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ButtonCallback{}, false
	}
	tryDecode := func(s string) (ButtonCallback, bool) {
		for _, dec := range []func(string) ([]byte, error){
			func(v string) ([]byte, error) { return base64.StdEncoding.DecodeString(padBase64(v)) },
			func(v string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(v) },
			func(v string) ([]byte, error) { return base64.URLEncoding.DecodeString(v) },
		} {
			b, err := dec(s)
			if err != nil || len(b) == 0 {
				continue
			}
			var obj map[string]any
			if json.Unmarshal(b, &obj) == nil {
				key := getStr(obj, "key", "event_key", "button_key", "action")
				value := getStr(obj, "value", "data", "payload")
				if key == "" && value == "" {
					continue
				}
				return ButtonCallback{Key: key, Value: value}, true
			}
			txt := string(b)
			for _, sep := range []string{"|", ":", "="} {
				if i := strings.Index(txt, sep); i > 0 {
					return ButtonCallback{Key: strings.TrimSpace(txt[:i]), Value: strings.TrimSpace(txt[i+1:])}, true
				}
			}
			return ButtonCallback{Key: txt}, true
		}
		return ButtonCallback{}, false
	}
	for _, prefix := range []string{"button:", "button_", "btn:"} {
		if strings.HasPrefix(strings.ToLower(raw), prefix) {
			rest := raw[len(prefix):]
			if cb, ok := tryDecode(rest); ok {
				return cb, true
			}
			return ButtonCallback{Key: rest}, true
		}
	}
	if cb, ok := tryDecode(raw); ok {
		return cb, true
	}
	return ButtonCallback{Key: raw}, true
}

func padBase64(s string) string {
	if m := len(s) % 4; m != 0 {
		return s + strings.Repeat("=", 4-m)
	}
	return s
}
