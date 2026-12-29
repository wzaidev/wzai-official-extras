package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SenderInfo mirrors core.SenderInfo serialized in adapter events.
type SenderInfo struct {
	UserID   string `json:"user_id"`
	Nickname string `json:"nickname,omitempty"`
	Card     string `json:"card,omitempty"`
	Role     string `json:"role,omitempty"`
}

// Attachment mirrors core.Attachment.
type Attachment struct {
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
	Name string `json:"name,omitempty"`
	Mime string `json:"mime,omitempty"`
}

// Segment mirrors core.Segment.
type Segment struct {
	Type       string            `json:"type"`
	Data       map[string]string `json:"data"`
	Attachment *Attachment       `json:"attachment,omitempty"`
}

// Message mirrors core.Message.
type Message struct {
	Segments []Segment `json:"segments"`
	Raw      string    `json:"raw_message,omitempty"`
}

// EventPayload is carried in adapter.emit action "event".
type EventPayload struct {
	Kind        string           `json:"kind,omitempty"`
	Type        string           `json:"type,omitempty"`
	Adapter     string           `json:"adapter,omitempty"`
	BotID       string           `json:"bot_id,omitempty"`
	Time        int64            `json:"time,omitempty"`
	MessageType string           `json:"message_type,omitempty"`
	SubType     string           `json:"sub_type,omitempty"`
	UserID      string           `json:"user_id,omitempty"`
	GroupID     string           `json:"group_id,omitempty"`
	GroupName   string           `json:"group_name,omitempty"`
	MessageID   string           `json:"message_id,omitempty"`
	RawMessage  string           `json:"raw_message,omitempty"`
	Text        string           `json:"text,omitempty"`
	QuoteID     string           `json:"quote_id,omitempty"`
	Sender      SenderInfo       `json:"sender"`
	Message     *Message         `json:"message,omitempty"`
	IsToMe      bool             `json:"is_to_me,omitempty"`
	At          []string         `json:"at,omitempty"`
	EventID     string           `json:"event_id,omitempty"`
	EventData   map[string]any   `json:"event_data,omitempty"`
	Interaction *InteractionInfo `json:"interaction,omitempty"`
}

// InteractionInfo carries Feishu/Lark card action callback metadata.
type InteractionInfo struct {
	Token       string         `json:"token,omitempty"`
	ActionTag   string         `json:"action_tag,omitempty"`
	ActionName  string         `json:"action_name,omitempty"`
	ActionValue string         `json:"action_value,omitempty"`
	FormValue   map[string]any `json:"form_value,omitempty"`
}

// OutgoingMessage is the parsed host adapter.send message body.
type OutgoingMessage struct {
	Segments []Segment
	Raw      string
}

type SendTarget struct {
	Type    string `json:"type"`
	UserID  string `json:"user_id"`
	GroupID string `json:"group_id"`
}

type sendRequest struct {
	BotID   string          `json:"bot_id"`
	Target  SendTarget      `json:"target"`
	Message json.RawMessage `json:"message"`
}

type apiRequest struct {
	BotID  string          `json:"bot_id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

func parseOutgoingMessage(raw json.RawMessage) (*OutgoingMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("bad message: %w", err)
		}
		return &OutgoingMessage{Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}}, Raw: s}, nil
	}
	if trimmed[0] == '[' {
		var segs []Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return nil, fmt.Errorf("bad message: %w", err)
		}
		return &OutgoingMessage{Segments: segs}, nil
	}
	var m struct {
		Segments   []Segment `json:"segments"`
		RawMessage string    `json:"raw_message"`
		Text       string    `json:"text"`
		Content    string    `json:"content"`
		Message    string    `json:"message"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("bad message: %w", err)
	}
	if len(m.Segments) == 0 {
		t := m.Text
		if t == "" {
			t = m.Content
		}
		if t == "" {
			t = m.Message
		}
		if t != "" {
			m.Segments = []Segment{{Type: "text", Data: map[string]string{"text": t}}}
		}
	}
	return &OutgoingMessage{Segments: m.Segments, Raw: m.RawMessage}, nil
}

// ---- Lark inbound conversion ----

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func strVal(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		switch x := v.(type) {
		case string:
			return x
		case float64:
			return strconv.FormatInt(int64(x), 10)
		case json.Number:
			return x.String()
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func normalizeUnixSeconds(ts int64) int64 {
	if ts <= 0 {
		return ts
	}
	for i := 0; i < 3 && ts > 100_000_000_000; i++ {
		ts /= 1000
	}
	return ts
}

func parseLarkTime(v any) int64 {
	var n int64
	switch x := v.(type) {
	case string:
		n, _ = strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	case float64:
		n = int64(x)
	case int64:
		n = x
	case json.Number:
		n, _ = x.Int64()
	}
	return normalizeUnixSeconds(n)
}

type larkMention struct {
	openID string
	name   string
}

func (m larkMention) display() string {
	if m.name != "" {
		return "@" + m.name
	}
	if m.openID != "" {
		return "@" + m.openID
	}
	return "@"
}

func parseLarkMentions(raw any) (map[string]larkMention, []larkMention) {
	byKey := map[string]larkMention{}
	var list []larkMention
	items, _ := raw.([]any)
	for _, item := range items {
		m := asMap(item)
		if m == nil {
			continue
		}
		key := strVal(m, "key")
		idMap := asMap(m["id"])
		openID := firstNonEmpty(strVal(idMap, "open_id"), strVal(m, "open_id"), strVal(m, "id"))
		info := larkMention{openID: openID, name: strVal(m, "name")}
		if key != "" {
			byKey[key] = info
		}
		list = append(list, info)
	}
	return byKey, list
}

var larkAtTokenRe = regexp.MustCompile(`@_user_\d+`)
var larkAtTagRe = regexp.MustCompile(`<at\s+user_id="([^"]*)"\s*>([^<]*)</at>`)

type larkContentBuilder struct {
	segments       []Segment
	plain          strings.Builder
	atList         []string
	mentionedSelf  bool
	sawNonSelfText bool
}

func (b *larkContentBuilder) appendText(s string) {
	if s == "" {
		return
	}
	b.segments = append(b.segments, Segment{Type: "text", Data: map[string]string{"text": s}})
	b.plain.WriteString(s)
}

func (b *larkContentBuilder) appendMention(info larkMention, botOpenID string, nameFromTag string) {
	if nameFromTag != "" && info.name == "" {
		info.name = nameFromTag
	}
	isSelf := botOpenID != "" && info.openID != "" && info.openID == botOpenID
	if isSelf {
		b.mentionedSelf = true
		// AstrBot omits a leading bot-self mention from the text projection.
		if !b.sawNonSelfText {
			return
		}
	}
	data := map[string]string{"qq": info.openID}
	if info.name != "" {
		data["display"] = "@" + info.name
	}
	b.segments = append(b.segments, Segment{Type: "at", Data: data})
	b.plain.WriteString(info.display())
	if info.openID != "" {
		b.atList = append(b.atList, info.openID)
	}
	b.sawNonSelfText = true
}

func (b *larkContentBuilder) appendTextWithMentions(text string, byKey map[string]larkMention, botOpenID string) {
	cursor := 0
	for _, loc := range larkAtTokenRe.FindAllStringIndex(text, -1) {
		if loc[0] > cursor {
			part := text[cursor:loc[0]]
			b.appendText(part)
			if strings.TrimSpace(part) != "" {
				b.sawNonSelfText = true
			}
		}
		if info, ok := byKey[text[loc[0]:loc[1]]]; ok {
			b.appendMention(info, botOpenID, "")
		} else {
			b.appendText(text[loc[0]:loc[1]])
			b.sawNonSelfText = true
		}
		cursor = loc[1]
	}
	if cursor < len(text) {
		part := text[cursor:]
		b.appendText(part)
		if strings.TrimSpace(part) != "" {
			b.sawNonSelfText = true
		}
	}
}

func (b *larkContentBuilder) appendPostTextWithAtTags(text string, byKey map[string]larkMention, botOpenID string) {
	// Text post elements may carry inline <at user_id="...">name</at> tags.
	cursor := 0
	for _, m := range larkAtTagRe.FindAllStringSubmatchIndex(text, -1) {
		if m[0] > cursor {
			part := text[cursor:m[0]]
			b.appendTextWithMentions(part, byKey, botOpenID)
			if strings.TrimSpace(part) != "" {
				b.sawNonSelfText = true
			}
		}
		openID := text[m[2]:m[3]]
		name := text[m[4]:m[5]]
		b.appendMention(larkMention{openID: openID, name: name}, botOpenID, name)
		cursor = m[1]
	}
	if cursor < len(text) {
		part := text[cursor:]
		b.appendTextWithMentions(part, byKey, botOpenID)
		if strings.TrimSpace(part) != "" {
			b.sawNonSelfText = true
		}
	}
}

func messageDisplay(segments []Segment) string {
	var b strings.Builder
	for _, s := range segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			b.WriteString("[@" + s.Data["qq"] + "]")
		case "image":
			b.WriteString("[图片]")
		case "record":
			b.WriteString("[语音]")
		case "video":
			b.WriteString("[视频]")
		case "file":
			if name := s.Data["name"]; name != "" {
				b.WriteString("[" + name + "]")
			} else {
				b.WriteString("[文件]")
			}
		}
	}
	return b.String()
}

// convertLarkEvent converts a decrypted Lark v2 event payload (with header and
// event) into a wzai EventPayload. Only im.message.receive_v1 is converted.
func convertLarkEvent(payload map[string]any, botID, botOpenID string, now int64) (*EventPayload, bool) {
	if payload == nil {
		return nil, false
	}
	header := asMap(payload["header"])
	eventType := strVal(header, "event_type")
	if eventType != "im.message.receive_v1" {
		return nil, false
	}
	event := asMap(payload["event"])
	if event == nil {
		return nil, false
	}
	message := asMap(event["message"])
	sender := asMap(event["sender"])
	if message == nil || sender == nil {
		return nil, false
	}
	senderIDMap := asMap(sender["sender_id"])
	openID := strVal(senderIDMap, "open_id")
	if openID == "" {
		openID = firstNonEmpty(strVal(senderIDMap, "user_id"), strVal(senderIDMap, "union_id"))
	}
	if openID == "" {
		return nil, false
	}
	senderType := strings.ToLower(strVal(sender, "sender_type"))
	// Drop self messages and bot/app-originated messages to avoid loops.
	if botOpenID != "" && openID == botOpenID {
		return nil, false
	}
	if senderType == "app" {
		return nil, false
	}

	chatType := strings.ToLower(strVal(message, "chat_type"))
	messageType := "private"
	groupID := ""
	if chatType == "group" {
		messageType = "group"
		groupID = strVal(message, "chat_id")
	}
	msgID := strVal(message, "message_id")
	if msgID == "" {
		return nil, false
	}
	contentRaw := strVal(message, "content")
	var content map[string]any
	if contentRaw != "" {
		if err := json.Unmarshal([]byte(contentRaw), &content); err != nil {
			content = nil
		}
	}
	if content == nil {
		content = map[string]any{}
	}
	byKey, mentionList := parseLarkMentions(message["mentions"])

	var b larkContentBuilder
	msgType := strings.ToLower(strVal(message, "message_type"))
	switch msgType {
	case "text":
		text := strVal(content, "text")
		b.appendPostTextWithAtTags(text, byKey, botOpenID)
	case "post":
		if title := strVal(content, "title"); title != "" {
			b.appendTextWithMentions(title, byKey, botOpenID)
			b.sawNonSelfText = true
		}
		paragraphs, _ := content["content"].([]any)
		for i, para := range paragraphs {
			if i > 0 || strVal(content, "title") != "" {
				b.appendText("\n")
			}
			var elems []any
			switch x := para.(type) {
			case []any:
				elems = x
			case map[string]any:
				elems = []any{x}
			}
			for _, el := range elems {
				em := asMap(el)
				if em == nil {
					continue
				}
				switch strings.ToLower(strVal(em, "tag")) {
				case "text":
					text := strVal(em, "text")
					b.appendPostTextWithAtTags(text, byKey, botOpenID)
					if strings.TrimSpace(text) != "" {
						b.sawNonSelfText = true
					}
				case "at":
					uid := strVal(em, "user_id")
					info, ok := byKey[uid]
					if !ok {
						info = larkMention{openID: uid, name: strVal(em, "user_name")}
					}
					b.appendMention(info, botOpenID, "")
				case "a":
					text := strVal(em, "text")
					href := strings.TrimSpace(strVal(em, "href"))
					if text != "" && href != "" {
						b.appendText(text + "(" + href + ")")
					} else if text != "" {
						b.appendText(text)
					}
					b.sawNonSelfText = true
				case "img", "image":
					key := firstNonEmpty(strVal(em, "image_key"), strVal(em, "file_key"))
					if key != "" {
						b.segments = append(b.segments, Segment{Type: "image", Data: map[string]string{"file_key": key}})
					}
				case "media":
					key := strVal(em, "file_key")
					if key != "" {
						b.segments = append(b.segments, Segment{Type: "video", Data: map[string]string{
							"file_key": key,
							"name":     strVal(em, "file_name"),
						}})
					}
				}
			}
		}
	case "image", "sticker":
		if key := firstNonEmpty(strVal(content, "image_key"), strVal(content, "file_key")); key != "" {
			b.segments = append(b.segments, Segment{Type: "image", Data: map[string]string{"file_key": key}})
		}
	case "file":
		b.segments = append(b.segments, Segment{Type: "file", Data: map[string]string{
			"file_key": strVal(content, "file_key"),
			"name":     strVal(content, "file_name"),
		}})
	case "audio":
		b.segments = append(b.segments, Segment{Type: "record", Data: map[string]string{"file_key": strVal(content, "file_key")}})
	case "media":
		b.segments = append(b.segments, Segment{Type: "video", Data: map[string]string{
			"file_key": strVal(content, "file_key"),
			"name":     strVal(content, "file_name"),
		}})
	case "interactive", "share_chat", "share_user":
		// Render an empty text marker; card contents are platform-specific.
		b.segments = append(b.segments, Segment{Type: "text", Data: map[string]string{"text": ""}})
	default:
		if text := strVal(content, "text"); text != "" {
			b.appendTextWithMentions(text, byKey, botOpenID)
		}
	}

	mentionedSelf := b.mentionedSelf
	if botOpenID != "" {
		for _, m := range mentionList {
			if m.openID == botOpenID {
				mentionedSelf = true
			}
		}
	}

	replyID := strings.TrimSpace(strVal(message, "parent_id"))
	if replyID != "" {
		b.segments = append([]Segment{{Type: "reply", Data: map[string]string{"id": replyID}}}, b.segments...)
	}
	if len(b.segments) == 0 {
		b.segments = append(b.segments, Segment{Type: "text", Data: map[string]string{"text": ""}})
	}
	plain := strings.TrimSpace(b.plain.String())
	rawMessage := plain
	if strings.TrimSpace(rawMessage) == "" {
		rawMessage = messageDisplay(b.segments)
	}
	ts := parseLarkTime(message["create_time"])
	if ts <= 0 {
		ts = now
		if ts <= 0 {
			ts = time.Now().Unix()
		}
	}
	nickname := openID
	if len(nickname) > 8 {
		nickname = nickname[:8]
	}
	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        ts,
		MessageType: messageType,
		UserID:      openID,
		GroupID:     groupID,
		MessageID:   msgID,
		RawMessage:  rawMessage,
		Text:        plain,
		QuoteID:     replyID,
		Sender: SenderInfo{
			UserID:   openID,
			Nickname: nickname,
		},
		Message: &Message{Segments: b.segments, Raw: rawMessage},
		IsToMe:  messageType == "private" || mentionedSelf,
		At:      b.atList,
	}
	return ev, true
}

// larkImageRef is one outbound image: either an already-uploaded image_key,
// an http(s) URL, or local/base64 data.
type larkImageRef struct {
	key    string
	url    string
	file   string
	base64 string
	name   string
	mime   string
}

type larkFileRef struct {
	kind   string // file|audio|media
	key    string
	url    string
	file   string
	base64 string
	name   string
	mime   string
}

func larkSegmentField(data map[string]string, keys ...string) string {
	if data == nil {
		return ""
	}
	for _, k := range keys {
		if v := strings.TrimSpace(data[k]); v != "" {
			return v
		}
	}
	return ""
}

// collectLarkOutgoing converts outgoing segments into Lark text content,
// reply id, image refs and file/audio/video refs.
func collectLarkOutgoing(segments []Segment) (text string, replyID string, images []larkImageRef, files []larkFileRef) {
	var b strings.Builder
	for _, s := range segments {
		switch strings.ToLower(strings.TrimSpace(s.Type)) {
		case "text":
			b.WriteString(s.Data["text"])
		case "markdown", "md":
			b.WriteString(s.Data["text"])
			if b.Len() == 0 {
				b.WriteString(s.Data["content"])
			}
		case "at":
			target := firstNonEmpty(s.Data["qq"], s.Data["user_id"], s.Data["id"])
			if target != "" {
				b.WriteString(`<at user_id="` + target + `"></at>`)
			}
		case "reply":
			if id := firstNonEmpty(s.Data["id"], s.Data["message_id"]); id != "" && replyID == "" {
				replyID = id
			}
		case "image", "sticker":
			key := firstNonEmpty(s.Data["image_key"], s.Data["key"])
			if key != "" {
				images = append(images, larkImageRef{key: key})
				continue
			}
			url := firstNonEmpty(s.Data["url"], s.Data["file"])
			file := firstNonEmpty(s.Data["path"], s.Data["local_file"])
			b64 := firstNonEmpty(s.Data["base64"], s.Data["file_base64"], s.Data["data"])
			if url != "" && (strings.HasPrefix(url, "base64://")) {
				if b64 == "" {
					b64 = strings.TrimPrefix(url, "base64://")
				}
				url = ""
			}
			if url != "" && (strings.HasPrefix(url, "file://") || (!strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://"))) {
				if file == "" && !strings.ContainsAny(url, "\r\n") {
					file = strings.TrimPrefix(url, "file://")
				}
				url = ""
			}
			if s.Attachment != nil {
				if url == "" && file == "" && b64 == "" {
					url = strings.TrimSpace(s.Attachment.URL)
					file = strings.TrimSpace(s.Attachment.File)
				}
			}
			name := firstNonEmpty(s.Data["name"], s.Data["file_name"])
			mime := firstNonEmpty(s.Data["mime"], s.Data["content_type"])
			if s.Attachment != nil {
				if name == "" {
					name = strings.TrimSpace(s.Attachment.Name)
				}
				if mime == "" {
					mime = strings.TrimSpace(s.Attachment.Mime)
				}
			}
			if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") || file != "" || b64 != "" {
				images = append(images, larkImageRef{url: url, file: file, base64: b64, name: name, mime: mime})
			}
		case "file", "record", "voice", "audio", "video":
			kind := "file"
			switch strings.ToLower(strings.TrimSpace(s.Type)) {
			case "record", "voice", "audio":
				kind = "audio"
			case "video":
				kind = "media"
			}
			key := firstNonEmpty(s.Data["file_key"], s.Data["key"])
			url := firstNonEmpty(s.Data["url"], s.Data["file"])
			file := firstNonEmpty(s.Data["path"], s.Data["local_file"])
			b64 := firstNonEmpty(s.Data["base64"], s.Data["file_base64"], s.Data["data"])
			if url != "" && strings.HasPrefix(url, "base64://") {
				if b64 == "" {
					b64 = strings.TrimPrefix(url, "base64://")
				}
				url = ""
			}
			if url != "" && (strings.HasPrefix(url, "file://") || (!strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://"))) {
				if file == "" && !strings.ContainsAny(url, "\r\n") {
					file = strings.TrimPrefix(url, "file://")
				}
				url = ""
			}
			if s.Attachment != nil {
				if url == "" && file == "" && b64 == "" {
					url = strings.TrimSpace(s.Attachment.URL)
					file = strings.TrimSpace(s.Attachment.File)
				}
			}
			name := firstNonEmpty(s.Data["name"], s.Data["file_name"], s.Data["filename"])
			mime := firstNonEmpty(s.Data["mime"], s.Data["content_type"])
			if s.Attachment != nil {
				if name == "" {
					name = strings.TrimSpace(s.Attachment.Name)
				}
				if mime == "" {
					mime = strings.TrimSpace(s.Attachment.Mime)
				}
			}
			if key != "" || url != "" || file != "" || b64 != "" {
				files = append(files, larkFileRef{kind: kind, key: key, url: url, file: file, base64: b64, name: name, mime: mime})
			}
		}
	}
	return strings.TrimRight(b.String(), " \t"), replyID, images, files
}

// buildLarkText converts outgoing segments into Lark text message content.
func buildLarkText(segments []Segment) (text string, replyID string, images []larkImageRef) {
	text, replyID, images, _ = collectLarkOutgoing(segments)
	return text, replyID, images
}

// convertLarkCardAction converts a card.action.trigger callback into an
// interaction event.
func convertLarkCardAction(payload map[string]any, botID string, now int64) (*EventPayload, bool) {
	if payload == nil {
		return nil, false
	}
	header := asMap(payload["header"])
	eventType := strings.ToLower(strVal(header, "event_type"))
	if eventType != "card.action.trigger" && eventType != "card.action.trigger_v1" {
		return nil, false
	}
	event := asMap(payload["event"])
	if event == nil {
		return nil, false
	}
	operator := asMap(event["operator"])
	openID := firstNonEmpty(strVal(operator, "open_id"), strVal(operator, "user_id"), strVal(event, "open_id"), strVal(event, "user_id"))
	context := asMap(event["context"])
	chatID := firstNonEmpty(strVal(context, "open_chat_id"), strVal(event, "open_chat_id"), strVal(event, "chat_id"))
	messageID := strVal(context, "open_message_id")
	if messageID == "" {
		messageID = strVal(event, "open_message_id")
	}
	action := asMap(event["action"])
	tag := strVal(action, "tag")
	actionName := strVal(action, "name")
	valueRaw := action["value"]
	valueStr := ""
	switch x := valueRaw.(type) {
	case string:
		valueStr = x
	case nil:
	default:
		if b, err := json.Marshal(x); err == nil {
			valueStr = string(b)
		}
	}
	formValue := asMap(action["form_value"])
	token := firstNonEmpty(strVal(payload, "token"), strVal(event, "token"))
	text := firstNonEmpty(valueStr, strVal(action, "option"), tag, actionName)
	if text == "" {
		text = "card.action"
	}
	eventID := strVal(header, "event_id")
	ts := now
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	rawJSON := ""
	if b, err := json.Marshal(payload); err == nil {
		rawJSON = string(b)
	}
	messageType := "private"
	if chatID != "" {
		messageType = "group"
	}
	segments := []Segment{{Type: "text", Data: map[string]string{"text": text}}}
	if valueStr != "" || tag != "" {
		segments = append(segments, Segment{Type: "button", Data: map[string]string{
			"id":   firstNonEmpty(actionName, tag),
			"data": valueStr,
		}})
	}
	ev := &EventPayload{
		Kind:        "interaction",
		Type:        "interaction.card",
		SubType:     firstNonEmpty(actionName, tag, "button"),
		Adapter:     adapterName,
		BotID:       botID,
		Time:        ts,
		MessageType: messageType,
		UserID:      openID,
		GroupID:     chatID,
		MessageID:   messageID,
		EventID:     eventID,
		RawMessage:  rawJSON,
		Text:        text,
		QuoteID:     messageID,
		Sender:      SenderInfo{UserID: openID, Nickname: firstNonEmpty(strVal(event, "name"), strVal(operator, "name"))},
		Message:     &Message{Segments: segments, Raw: rawJSON},
		IsToMe:      true,
		EventData:   payload,
		Interaction: &InteractionInfo{
			Token:       token,
			ActionTag:   tag,
			ActionName:  actionName,
			ActionValue: valueStr,
			FormValue:   formValue,
		},
	}
	if openID == "" && chatID == "" && messageID == "" && actionName == "" && tag == "" && valueStr == "" {
		return nil, false
	}
	return ev, true
}
