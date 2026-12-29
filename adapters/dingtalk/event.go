package main

import (
	"encoding/json"
	"errors"
	"fmt"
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

// InteractionInfo carries DingTalk card callback metadata.
type InteractionInfo struct {
	CardInstanceID  string         `json:"card_instance_id,omitempty"`
	OutTrackID      string         `json:"out_track_id,omitempty"`
	ActionID        string         `json:"action_id,omitempty"`
	ActionIDs       []string       `json:"action_ids,omitempty"`
	CardData        map[string]any `json:"card_data,omitempty"`
	CardPrivateData map[string]any `json:"card_private_data,omitempty"`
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

// ---- DingTalk inbound conversion ----

const dingtalkIDPrefix = "$:LWCP_v1:$"

func normalizeDingtalkID(id string) string {
	id = strings.TrimSpace(id)
	if strings.HasPrefix(id, dingtalkIDPrefix) {
		return strings.TrimPrefix(id, dingtalkIDPrefix)
	}
	return id
}

type dingtalkData struct {
	MsgID             string          `json:"msgId"`
	CreateAt          json.RawMessage `json:"createAt"`
	ConversationType  string          `json:"conversationType"`
	ConversationID    string          `json:"conversationId"`
	ConversationTitle string          `json:"conversationTitle"`
	SenderID          string          `json:"senderId"`
	SenderNick        string          `json:"senderNick"`
	SenderStaffID     string          `json:"senderStaffId"`
	ChatbotUserID     string          `json:"chatbotUserId"`
	RobotCode         string          `json:"robotCode"`
	MsgType           string          `json:"msgtype"`
	Text              *struct {
		Content string `json:"content"`
	} `json:"text"`
	Content  json.RawMessage `json:"content"`
	RichText json.RawMessage `json:"richText"`
	AtUsers  []struct {
		DingtalkID string `json:"dingtalkId"`
		StaffID    string `json:"staffId"`
	} `json:"atUsers"`
	IsAdmin    bool `json:"isAdmin"`
	IsInAtList bool `json:"isInAtList"`
}

func parseCreateAt(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			v, _ := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
			return normalizeUnixSeconds(v)
		}
		return 0
	}
	v, _ := strconv.ParseInt(s, 10, 64)
	return normalizeUnixSeconds(v)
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

func parseAnyMap(raw json.RawMessage) map[string]any {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			var out map[string]any
			if json.Unmarshal([]byte(s), &out) == nil {
				return out
			}
		}
		return nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) == nil {
		return out
	}
	return nil
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		switch x := v.(type) {
		case string:
			return x
		case float64:
			return fmt.Sprintf("%.0f", x)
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

// convertDingtalkMessage converts a DingTalk Stream bot callback message
// payload into a wzai EventPayload. It returns the senderStaffId so the caller
// can remember the private-reply mapping.
func convertDingtalkMessage(raw json.RawMessage, botID, clientID string, now int64) (*EventPayload, string, bool) {
	var d dingtalkData
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, "", false
	}
	senderID := normalizeDingtalkID(d.SenderID)
	chatbotID := normalizeDingtalkID(d.ChatbotUserID)
	if senderID == "" {
		senderID = strings.TrimSpace(d.SenderStaffID)
	}
	if senderID == "" {
		return nil, "", false
	}
	// Drop self-authored / bot mirror events when the platform exposes them.
	if chatbotID != "" && senderID == chatbotID {
		return nil, "", false
	}
	if clientID != "" && senderID == clientID && chatbotID != "" {
		return nil, "", false
	}

	messageType := "private"
	groupID := ""
	groupName := ""
	role := ""
	if d.ConversationType == "2" {
		messageType = "group"
		groupID = d.ConversationID
		groupName = d.ConversationTitle
		if d.IsAdmin {
			role = "admin"
		} else {
			role = "member"
		}
	}

	var segments []Segment
	var plainParts []string
	var atList []string

	if messageType == "group" && len(d.AtUsers) > 0 {
		for _, u := range d.AtUsers {
			id := normalizeDingtalkID(u.DingtalkID)
			if id == "" {
				continue
			}
			if chatbotID != "" && id == chatbotID {
				continue
			}
			segments = append(segments, Segment{Type: "at", Data: map[string]string{"qq": id}})
			atList = append(atList, id)
		}
	}

	contentMap := parseAnyMap(d.Content)
	msgType := strings.ToLower(strings.TrimSpace(d.MsgType))
	switch msgType {
	case "text":
		text := ""
		if d.Text != nil {
			text = strings.TrimSpace(d.Text.Content)
		}
		if text == "" {
			text = strings.TrimSpace(mapString(contentMap, "text"))
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		plainParts = append(plainParts, text)
	case "richtext", "rich_text":
		items := richTextItems(d, contentMap)
		for _, item := range items {
			if text, ok := item["text"].(string); ok {
				text = strings.TrimSpace(text)
				// HarmonyOS mirrors a leading @bot as text; drop a leading bot mention.
				if len(plainParts) == 0 && strings.HasPrefix(text, "@") && len(d.AtUsers) > 0 {
					firstAt := normalizeDingtalkID(d.AtUsers[0].DingtalkID)
					if chatbotID != "" && firstAt == chatbotID {
						continue
					}
				}
				if text != "" {
					segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
					plainParts = append(plainParts, text)
				}
			}
			typ := mapString(item, "type")
			if typ == "picture" || mapString(item, "downloadCode") != "" {
				code := firstNonEmpty(mapString(item, "downloadCode"), mapString(item, "download_code"))
				if code != "" {
					segments = append(segments, Segment{Type: "image", Data: map[string]string{
						"download_code": code,
						"robot_code":    firstNonEmpty(mapString(item, "robotCode"), d.RobotCode),
					}})
				}
			}
		}
	case "picture":
		code := firstNonEmpty(mapString(contentMap, "downloadCode"), mapString(contentMap, "download_code"), mapString(contentMap, "pictureDownloadCode"))
		segments = append(segments, Segment{Type: "image", Data: map[string]string{
			"download_code": code,
			"robot_code":    d.RobotCode,
		}})
	case "audio", "voice":
		code := firstNonEmpty(mapString(contentMap, "downloadCode"), mapString(contentMap, "download_code"))
		ext := firstNonEmpty(mapString(contentMap, "fileExtension"), "amr")
		segments = append(segments, Segment{Type: "record", Data: map[string]string{
			"download_code":  code,
			"file_extension": ext,
			"robot_code":     d.RobotCode,
		}})
	case "file":
		name := firstNonEmpty(mapString(contentMap, "fileName"), mapString(contentMap, "name"))
		code := firstNonEmpty(mapString(contentMap, "downloadCode"), mapString(contentMap, "download_code"))
		segments = append(segments, Segment{Type: "file", Data: map[string]string{
			"name":          name,
			"download_code": code,
			"robot_code":    d.RobotCode,
		}})
	case "video":
		code := firstNonEmpty(mapString(contentMap, "downloadCode"), mapString(contentMap, "download_code"))
		segments = append(segments, Segment{Type: "video", Data: map[string]string{
			"download_code": code,
			"robot_code":    d.RobotCode,
		}})
	default:
		text := ""
		if d.Text != nil {
			text = strings.TrimSpace(d.Text.Content)
		}
		if text == "" {
			text = strings.TrimSpace(mapString(contentMap, "text"))
		}
		if text != "" {
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
			plainParts = append(plainParts, text)
		}
	}

	plain := strings.TrimSpace(strings.Join(plainParts, ""))
	if len(segments) == 0 {
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": ""}})
	}
	rawMessage := plain
	if rawMessage == "" {
		rawMessage = messageDisplay(segments)
	}
	ts := parseCreateAt(d.CreateAt)
	if ts <= 0 {
		ts = now
		if ts <= 0 {
			ts = time.Now().Unix()
		}
	}
	ev := &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        ts,
		MessageType: messageType,
		UserID:      senderID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   d.MsgID,
		RawMessage:  rawMessage,
		Text:        plain,
		Sender: SenderInfo{
			UserID:   senderID,
			Nickname: d.SenderNick,
			Role:     role,
		},
		Message: &Message{Segments: segments, Raw: rawMessage},
		IsToMe:  messageType == "private" || d.IsInAtList,
		At:      atList,
	}
	return ev, strings.TrimSpace(d.SenderStaffID), true
}

func richTextItems(d dingtalkData, contentMap map[string]any) []map[string]any {
	var raw any
	if len(d.RichText) > 0 && string(d.RichText) != "null" {
		raw = parseRichRaw(d.RichText)
	}
	if raw == nil && contentMap != nil {
		raw = contentMap["richText"]
		if raw == nil {
			raw = contentMap["richTextList"]
		}
		if raw == nil {
			raw = contentMap["rich_text_list"]
		}
		if raw == nil {
			raw = contentMap
		}
	}
	var list []any
	switch x := raw.(type) {
	case []any:
		list = x
	case map[string]any:
		for _, key := range []string{"richText", "richTextList", "rich_text_list", "list", "content"} {
			if v, ok := x[key].([]any); ok {
				list = v
				break
			}
		}
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func parseRichRaw(raw json.RawMessage) any {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			var v any
			if json.Unmarshal([]byte(s), &v) == nil {
				return v
			}
		}
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		return v
	}
	return nil
}

// buildDingtalkText converts outgoing segments into DingTalk message text and
// image URLs. DingTalk robot REST send does not support native @ mentions or
// quotes (matching AstrBot's dingtalk adapter).
func buildDingtalkText(segments []Segment) (text string, images []string) {
	var b strings.Builder
	for _, s := range segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			target := firstNonEmpty(s.Data["display"], s.Data["qq"], s.Data["user_id"], s.Data["id"])
			if target != "" {
				if !strings.HasPrefix(target, "@") {
					target = "@" + target
				}
				if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
					b.WriteString(" ")
				}
				b.WriteString(target)
			}
		case "image":
			url := firstNonEmpty(s.Data["url"], s.Data["file"])
			if s.Attachment != nil {
				url = firstNonEmpty(s.Attachment.URL, url)
			}
			if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
				images = append(images, url)
			}
		}
	}
	return strings.TrimSpace(b.String()), images
}

func dingtalkMapID(m map[string]any) string {
	return firstNonEmpty(mapString(m, "openConversationId"), mapString(m, "conversationId"), mapString(m, "chatId"))
}

func dingtalkNestedString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v := mapString(m, key); v != "" {
			return v
		}
	}
	return ""
}

func dingtalkMapFromAny(v any) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		return x
	case string:
		var out map[string]any
		if json.Unmarshal([]byte(x), &out) == nil {
			return out
		}
	}
	return nil
}

func dingtalkStringList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case string:
		if strings.TrimSpace(x) != "" {
			out = append(out, strings.TrimSpace(x))
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

// convertDingtalkCardEvent converts a DingTalk card callback payload into an
// interaction event.
func convertDingtalkCardEvent(raw []byte, botID string, now int64) (*EventPayload, string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, "", false
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(trimmed), &data); err != nil {
		if strings.HasPrefix(trimmed, "\"") {
			// Double-encoded JSON string.
			var s string
			if json.Unmarshal([]byte(trimmed), &s) == nil {
				if err := json.Unmarshal([]byte(s), &data); err != nil {
					return nil, "", false
				}
				trimmed = s
			} else {
				return nil, "", false
			}
		} else {
			return nil, "", false
		}
	}
	if data == nil {
		return nil, "", false
	}
	cardID := dingtalkNestedString(data, "cardInstanceId", "outTrackId", "cardId", "instanceId")
	userID := dingtalkNestedString(data, "userId", "staffId", "senderStaffId", "operatorId")
	staffID := dingtalkNestedString(data, "staffId", "senderStaffId")
	if op := dingtalkMapFromAny(data["operator"]); op != nil {
		userID = firstNonEmpty(userID, dingtalkNestedString(op, "userId", "staffId", "openId"))
	}
	conversationID := firstNonEmpty(dingtalkNestedString(data, "openConversationId", "conversationId", "chatId"), dingtalkMapID(data))
	if conversationID == "" {
		if ctx := dingtalkMapFromAny(data["context"]); ctx != nil {
			conversationID = firstNonEmpty(dingtalkNestedString(ctx, "openConversationId", "conversationId"), dingtalkMapID(ctx))
			userID = firstNonEmpty(userID, dingtalkNestedString(ctx, "userId", "staffId"))
		}
	}
	actionIDs := dingtalkStringList(data["actionIds"])
	if len(actionIDs) == 0 {
		if id := dingtalkNestedString(data, "actionId", "buttonId", "action"); id != "" {
			actionIDs = append(actionIDs, id)
		}
	}
	if len(actionIDs) == 0 {
		if action := dingtalkMapFromAny(data["action"]); action != nil {
			if id := dingtalkNestedString(action, "actionId", "id", "value", "name"); id != "" {
				actionIDs = append(actionIDs, id)
			}
		}
	}
	if userID == "" && cardID == "" && conversationID == "" && len(actionIDs) == 0 {
		return nil, "", false
	}
	var cardData map[string]any
	for _, key := range []string{"cardData", "cardPrivateData", "content", "data", "params", "cardDataModel"} {
		if m := dingtalkMapFromAny(data[key]); m != nil {
			cardData = m
			break
		}
	}
	text := strings.Join(actionIDs, ",")
	if text == "" {
		for _, key := range []string{"content", "text", "title", "buttonText"} {
			if s := mapString(data, key); strings.TrimSpace(s) != "" {
				text = strings.TrimSpace(s)
				break
			}
		}
	}
	if text == "" && cardData != nil {
		if b, err := json.Marshal(cardData); err == nil {
			text = string(b)
		}
	}
	messageType := "private"
	groupIDValue := ""
	if conversationID != "" {
		messageType = "group"
		groupIDValue = conversationID
	}
	if userID == "" {
		userID = staffID
	}
	ts := now
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	segments := []Segment{{Type: "text", Data: map[string]string{"text": text}}}
	if len(actionIDs) > 0 {
		segments = append(segments, Segment{Type: "button", Data: map[string]string{
			"id":   actionIDs[0],
			"data": text,
		}})
	}
	ev := &EventPayload{
		Kind:        "interaction",
		Type:        "interaction.card",
		SubType:     firstNonEmpty(actionIDs...),
		Adapter:     adapterName,
		BotID:       botID,
		Time:        ts,
		MessageType: messageType,
		UserID:      userID,
		GroupID:     groupIDValue,
		MessageID:   firstNonEmpty(dingtalkNestedString(data, "messageId", "msgId"), cardID),
		EventID:     cardID,
		RawMessage:  trimmed,
		Text:        text,
		Sender:      SenderInfo{UserID: userID, Nickname: dingtalkNestedString(data, "userName", "nick", "senderNick")},
		Message:     &Message{Segments: segments, Raw: trimmed},
		IsToMe:      true,
		EventData:   data,
		Interaction: &InteractionInfo{
			CardInstanceID:  cardID,
			OutTrackID:      dingtalkNestedString(data, "outTrackId"),
			ActionID:        firstNonEmpty(actionIDs...),
			ActionIDs:       actionIDs,
			CardData:        cardData,
			CardPrivateData: dingtalkMapFromAny(data["cardPrivateData"]),
		},
	}
	return ev, firstNonEmpty(staffID, userID), true
}

// convertDingtalkEvent converts generic DingTalk Stream EVENT topic data into
// a host event.
func convertDingtalkEvent(topic string, raw []byte, botID, headerEventID string, now int64) *EventPayload {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	data := map[string]any{}
	if err := json.Unmarshal([]byte(trimmed), &data); err != nil {
		return nil
	}
	if len(data) == 0 {
		return nil
	}
	eventID := firstNonEmpty(headerEventID, dingtalkNestedString(data, "eventId", "event_id", "msgId", "msg_id", "id"))
	userID := dingtalkNestedString(data, "userId", "staffId", "senderStaffId", "operatorId", "senderId")
	if op := dingtalkMapFromAny(data["operator"]); op != nil {
		userID = firstNonEmpty(userID, dingtalkNestedString(op, "userId", "staffId", "openId"))
	}
	groupID := dingtalkNestedString(data, "openConversationId", "conversationId", "chatId", "corpId")
	if data["conversation"] != nil {
		if conv := dingtalkMapFromAny(data["conversation"]); conv != nil {
			groupID = firstNonEmpty(groupID, dingtalkMapID(conv))
		}
	}
	text := ""
	for _, key := range []string{"content", "text", "title", "summary", "msgType", "eventType"} {
		if v := mapString(data, key); strings.TrimSpace(v) != "" {
			text = strings.TrimSpace(v)
			break
		}
	}
	if text == "" {
		text = trimmed
		if len(text) > 1024 {
			text = text[:1024]
		}
	}
	typeSuffix := strings.Trim(strings.ReplaceAll(strings.TrimSpace(topic), "/", "."), ".")
	if typeSuffix == "" {
		typeSuffix = "event"
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	ev := &EventPayload{
		Kind:       "event",
		Type:       "event." + typeSuffix,
		SubType:    topic,
		Adapter:    adapterName,
		BotID:      botID,
		Time:       now,
		UserID:     userID,
		GroupID:    groupID,
		MessageID:  eventID,
		EventID:    eventID,
		RawMessage: trimmed,
		Text:       text,
		Sender:     SenderInfo{UserID: userID, Nickname: dingtalkNestedString(data, "userName", "senderNick", "nick")},
		EventData:  data,
	}
	return ev
}
