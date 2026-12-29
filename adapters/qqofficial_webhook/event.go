package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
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
	Size int64  `json:"size,omitempty"`
}

// Segment mirrors core.Segment (text/at/image/reply/file/...).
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
	SelfID      string           `json:"self_id,omitempty"`
	EventID     string           `json:"event_id,omitempty"`
	Interaction *InteractionInfo `json:"interaction,omitempty"`
}

// InteractionInfo carries interaction/button callback metadata.
type InteractionInfo struct {
	ID         string `json:"id,omitempty"`
	Type       string `json:"type,omitempty"`
	ButtonID   string `json:"button_id,omitempty"`
	ButtonData string `json:"button_data,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	ChatType   string `json:"chat_type,omitempty"`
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

// ---- QQ inbound parsing ----

type qqAuthor struct {
	ID             string `json:"id"`
	UserOpenID     string `json:"user_openid"`
	MemberOpenID   string `json:"member_openid"`
	UnionOpenID    string `json:"union_openid"`
	Username       string `json:"username"`
	MemberNickname string `json:"member_nickname"`
	Bot            bool   `json:"bot"`
}

type qqMention struct {
	ID           string `json:"id"`
	UserOpenID   string `json:"user_openid"`
	MemberOpenID string `json:"member_openid"`
	Username     string `json:"username"`
	Nickname     string `json:"nickname"`
	IsYou        bool   `json:"is_you"`
}

type qqAttachment struct {
	ContentType string `json:"content_type"`
	Filename    string `json:"filename"`
	URL         string `json:"url"`
	Size        int64  `json:"size"`
}

type qqEventData struct {
	ID               string          `json:"id"`
	Content          string          `json:"content"`
	Timestamp        json.RawMessage `json:"timestamp"`
	GroupOpenID      string          `json:"group_openid"`
	ChannelID        string          `json:"channel_id"`
	GuildID          string          `json:"guild_id"`
	GroupName        string          `json:"group_name"`
	ChannelName      string          `json:"channel_name"`
	Author           *qqAuthor       `json:"author"`
	Mentions         []qqMention     `json:"mentions"`
	Attachments      []qqAttachment  `json:"attachments"`
	MessageReference *struct {
		MessageID string `json:"message_id"`
		ChannelID string `json:"channel_id"`
		GuildID   string `json:"guild_id"`
	} `json:"message_reference"`
	MsgElements []struct {
		ID        string `json:"id"`
		MessageID string `json:"message_id"`
		Content   string `json:"content"`
	} `json:"msg_elements"`
}

var (
	qqMentionRe = regexp.MustCompile(`(?:<qqbot-at-user\s+id="([^"]*)"\s*/>|<@!?([^>]+)>)`)
	qqFaceRe    = regexp.MustCompile(`<faceType=\d+[^>]*>`)
	qqExtRe     = regexp.MustCompile(`ext="([^"]*)"`)
)

func normalizeUnixSeconds(ts int64) int64 {
	if ts <= 0 {
		return ts
	}
	for i := 0; i < 3 && ts > 100_000_000_000; i++ {
		ts /= 1000
	}
	return ts
}

func parseTimestampRaw(raw json.RawMessage) int64 {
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

func parseQQFace(content string) string {
	return qqFaceRe.ReplaceAllStringFunc(content, func(tag string) string {
		if m := qqExtRe.FindStringSubmatch(tag); len(m) == 2 {
			if raw, err := base64.StdEncoding.DecodeString(m[1]); err == nil {
				var ext struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(raw, &ext) == nil && ext.Text != "" {
					return "[表情:" + ext.Text + "]"
				}
			}
		}
		return "[表情]"
	})
}

type qqMentionInfo struct {
	name  string
	isYou bool
}

func parseQQContent(content string, mentions []qqMention, selfID string) ([]Segment, string, []string, bool) {
	byID := map[string]qqMentionInfo{}
	for _, m := range mentions {
		ids := []string{m.ID, m.UserOpenID, m.MemberOpenID}
		info := qqMentionInfo{name: m.Username, isYou: m.IsYou}
		if info.name == "" {
			info.name = m.Nickname
		}
		for _, id := range ids {
			if id != "" {
				byID[id] = info
			}
		}
	}
	var segments []Segment
	var plain strings.Builder
	var atList []string
	selfMentioned := false

	appendText := func(s string) {
		if s == "" {
			return
		}
		s = parseQQFace(s)
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": s}})
		plain.WriteString(s)
	}

	cursor := 0
	for _, m := range qqMentionRe.FindAllStringSubmatchIndex(content, -1) {
		if m[0] > cursor {
			appendText(content[cursor:m[0]])
		}
		id := ""
		if m[2] >= 0 {
			id = content[m[2]:m[3]]
		} else if m[4] >= 0 {
			id = content[m[4]:m[5]]
		}
		info := byID[id]
		if info.isYou || (selfID != "" && id == selfID) {
			selfMentioned = true
		} else if id != "" {
			data := map[string]string{"qq": id}
			display := ""
			if info.name != "" {
				display = "@" + info.name
				data["display"] = display
				plain.WriteString(display)
			} else {
				display = "@" + id
				plain.WriteString(display)
			}
			segments = append(segments, Segment{Type: "at", Data: data})
			atList = append(atList, id)
		}
		cursor = m[1]
	}
	if cursor < len(content) {
		appendText(content[cursor:])
	}
	if len(segments) == 0 && plain.Len() == 0 {
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": ""}})
	}
	return segments, plain.String(), atList, selfMentioned
}

func normalizeAttachmentURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	return "https://" + u
}

func attachmentSegment(a qqAttachment) *Segment {
	url := normalizeAttachmentURL(a.URL)
	if url == "" {
		return nil
	}
	ct := strings.ToLower(strings.TrimSpace(a.ContentType))
	ext := strings.ToLower(path.Ext(a.Filename))
	att := &Attachment{URL: url, Name: a.Filename, Mime: a.ContentType, Size: a.Size}
	sizeStr := strconv.FormatInt(a.Size, 10)
	if a.Size <= 0 {
		sizeStr = ""
	}
	baseData := func(extra map[string]string) map[string]string {
		d := map[string]string{
			"url":  url,
			"file": url,
			"name": a.Filename,
			"mime": a.ContentType,
		}
		if sizeStr != "" {
			d["size"] = sizeStr
		}
		for k, v := range extra {
			d[k] = v
		}
		return d
	}
	switch {
	case strings.HasPrefix(ct, "image"), isImageExt(ext):
		return &Segment{Type: "image", Data: baseData(nil), Attachment: att}
	case strings.HasPrefix(ct, "voice"), strings.HasPrefix(ct, "audio"), isAudioExt(ext):
		return &Segment{Type: "record", Data: baseData(nil), Attachment: att}
	case strings.HasPrefix(ct, "video"), isVideoExt(ext):
		return &Segment{Type: "video", Data: baseData(nil), Attachment: att}
	default:
		return &Segment{Type: "file", Data: baseData(nil), Attachment: att}
	}
}

func isImageExt(ext string) bool {
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

func isAudioExt(ext string) bool {
	switch ext {
	case ".mp3", ".wav", ".ogg", ".m4a", ".amr", ".silk":
		return true
	}
	return false
}

func isVideoExt(ext string) bool {
	switch ext {
	case ".mp4", ".mov", ".avi", ".mkv", ".webm":
		return true
	}
	return false
}

func messageDisplay(segments []Segment) string {
	var b strings.Builder
	for _, s := range segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			qq := s.Data["qq"]
			b.WriteString("[@" + qq + "]")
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
		case "reply":
			// The quoted content is not mirrored in the display string.
		default:
			b.WriteString("[" + s.Type + "]")
		}
	}
	return b.String()
}

// convertQQEvent converts a QQ dispatch event ("GROUP_AT_MESSAGE_CREATE", ...)
// into a wzai adapter event. It returns the event, the QQ scene
// ("group"|"channel"|"friend"|"guild_dm"), and whether the event is usable.
func convertQQEvent(eventName string, raw json.RawMessage, selfID, botID string, now int64) (*EventPayload, string, bool) {
	var d qqEventData
	if err := json.Unmarshal(raw, &d); err != nil || d.Author == nil {
		return nil, "", false
	}
	var messageType, eventKind string
	switch strings.ToUpper(eventName) {
	case "GROUP_AT_MESSAGE_CREATE", "GROUP_MESSAGE_CREATE":
		eventKind = "group"
		messageType = "group"
	case "AT_MESSAGE_CREATE", "MESSAGE_CREATE":
		eventKind = "channel"
		messageType = "group"
	case "C2C_MESSAGE_CREATE":
		eventKind = "friend"
		messageType = "private"
	case "DIRECT_MESSAGE_CREATE":
		eventKind = "guild_dm"
		messageType = "private"
	default:
		return nil, "", false
	}
	if d.Author.Bot {
		return nil, "", false
	}
	userID := ""
	nickname := ""
	groupID := ""
	groupName := ""
	switch eventKind {
	case "group":
		userID = firstNonEmpty(d.Author.MemberOpenID, d.Author.ID, d.Author.UserOpenID)
		nickname = firstNonEmpty(d.Author.MemberNickname, d.Author.Username)
		groupID = d.GroupOpenID
		groupName = d.GroupName
	case "channel":
		userID = firstNonEmpty(d.Author.ID, d.Author.UserOpenID)
		nickname = d.Author.Username
		groupID = d.ChannelID
		groupName = d.ChannelName
	case "friend":
		userID = firstNonEmpty(d.Author.UserOpenID, d.Author.ID)
		nickname = d.Author.Username
	case "guild_dm":
		userID = firstNonEmpty(d.Author.ID, d.Author.UserOpenID)
		nickname = d.Author.Username
	}
	if userID == "" {
		return nil, "", false
	}
	if selfID != "" && userID == selfID {
		return nil, "", false
	}
	// Filter bot-authored messages (QQ marks them via author.bot in some events).
	if d.Author.ID != "" && selfID != "" && d.Author.ID == selfID && d.Author.Bot {
		return nil, "", false
	}

	segments, plain, atList, selfMentioned := parseQQContent(d.Content, d.Mentions, selfID)

	replyID := ""
	if d.MessageReference != nil {
		replyID = d.MessageReference.MessageID
	}
	if replyID == "" && len(d.MsgElements) > 0 {
		replyID = firstNonEmpty(d.MsgElements[0].ID, d.MsgElements[0].MessageID)
	}
	if replyID != "" {
		segments = append([]Segment{{Type: "reply", Data: map[string]string{"id": replyID}}}, segments...)
	}
	for _, a := range d.Attachments {
		if seg := attachmentSegment(a); seg != nil {
			segments = append(segments, *seg)
		}
	}
	plain = strings.TrimSpace(plain)
	rawMessage := plain
	if strings.TrimSpace(rawMessage) == "" {
		rawMessage = messageDisplay(segments)
	}
	ts := parseTimestampRaw(d.Timestamp)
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
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   d.ID,
		RawMessage:  rawMessage,
		Text:        plain,
		QuoteID:     replyID,
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: nickname,
		},
		Message: &Message{Segments: segments, Raw: rawMessage},
		IsToMe:  selfMentioned || messageType == "private",
		At:      atList,
		SelfID:  selfID,
	}
	return ev, eventKind, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// buildQQText converts outgoing segments into QQ message content.
func buildQQText(segments []Segment) (text string, replyID string, images []string) {
	var b strings.Builder
	for _, s := range segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			target := firstNonEmpty(s.Data["qq"], s.Data["user_id"], s.Data["id"])
			if target == "all" {
				b.WriteString("@全体成员")
			} else if target != "" {
				b.WriteString("<@!" + target + ">")
			}
		case "reply":
			if id := firstNonEmpty(s.Data["id"], s.Data["message_id"]); id != "" && replyID == "" {
				replyID = id
			}
		case "image":
			url := firstNonEmpty(s.Data["url"], s.Data["file"])
			if s.Attachment != nil {
				url = firstNonEmpty(s.Attachment.URL, url)
			}
			if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
				images = append(images, url)
			}
		case "file", "record", "video":
			if s.Attachment != nil {
				url := s.Attachment.URL
				if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
					images = append(images, url)
				}
			}
		}
	}
	return strings.TrimRight(b.String(), " \t"), replyID, images
}

// ---- QQ interaction (button callback) conversion ----

func rawJSONScalarString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			return str
		}
	}
	return strings.Trim(s, `"`)
}

// convertQQInteraction converts an INTERACTION_CREATE dispatch payload into an
// interaction event carrying button/interaction metadata.
func convertQQInteraction(raw json.RawMessage, selfID, botID string, now int64) (*EventPayload, string, bool) {
	var d struct {
		ID                string          `json:"id"`
		Type              json.RawMessage `json:"type"`
		ChatType          json.RawMessage `json:"chat_type"`
		GroupOpenID       string          `json:"group_openid"`
		ChannelID         string          `json:"channel_id"`
		GuildID           string          `json:"guild_id"`
		UserOpenID        string          `json:"user_openid"`
		GroupMemberOpenID string          `json:"group_member_openid"`
		MemberOpenID      string          `json:"member_openid"`
		MessageID         string          `json:"message_id"`
		Username          string          `json:"username"`
		Nickname          string          `json:"nickname"`
		ApplicationID     string          `json:"application_id"`
		Timestamp         json.RawMessage `json:"timestamp"`
		Data              struct {
			Type       json.RawMessage `json:"type"`
			Content    string          `json:"content"`
			ButtonID   string          `json:"button_id"`
			ButtonData string          `json:"button_data"`
			UserID     string          `json:"user_id"`
			Resolved   struct {
				ButtonID   string `json:"button_id"`
				ButtonData string `json:"button_data"`
				UserID     string `json:"user_id"`
			} `json:"resolved"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, "", false
	}
	if d.ID == "" && d.MessageID == "" && d.UserOpenID == "" && d.GroupMemberOpenID == "" {
		return nil, "", false
	}
	userID := firstNonEmpty(d.Data.Resolved.UserID, d.Data.UserID, d.GroupMemberOpenID, d.MemberOpenID, d.UserOpenID)
	if userID == "" {
		return nil, "", false
	}
	if selfID != "" && userID == selfID {
		return nil, "", false
	}
	scene := "friend"
	messageType := "private"
	groupID := ""
	groupName := ""
	if d.GroupOpenID != "" {
		scene = "group"
		messageType = "group"
		groupID = d.GroupOpenID
	} else if d.ChannelID != "" || d.GuildID != "" {
		scene = "channel"
		messageType = "group"
		groupID = firstNonEmpty(d.ChannelID, d.GuildID)
	}
	itypeRaw := firstNonEmpty(rawJSONScalarString(d.Data.Type), rawJSONScalarString(d.Type))
	itypeName := "interaction"
	switch itypeRaw {
	case "11":
		itypeName = "button"
	case "12":
		itypeName = "modal"
	default:
		if itypeRaw != "" {
			itypeName = itypeRaw
		} else if firstNonEmpty(d.Data.Resolved.ButtonData, d.Data.ButtonData) != "" {
			itypeName = "button"
		}
	}
	buttonData := firstNonEmpty(d.Data.Resolved.ButtonData, d.Data.ButtonData, d.Data.Content)
	buttonID := firstNonEmpty(d.Data.Resolved.ButtonID, d.Data.ButtonID)
	text := strings.TrimSpace(firstNonEmpty(buttonData, d.Data.Content, buttonID))
	ts := parseTimestampRaw(d.Timestamp)
	if ts <= 0 {
		ts = now
		if ts <= 0 {
			ts = time.Now().Unix()
		}
	}
	rawText := strings.TrimSpace(string(raw))
	segments := []Segment{{Type: "text", Data: map[string]string{"text": text}}}
	if buttonData != "" {
		segments = append(segments, Segment{Type: "button", Data: map[string]string{
			"id":   buttonID,
			"data": buttonData,
		}})
	}
	ev := &EventPayload{
		Kind:        "interaction",
		Type:        "interaction." + itypeName,
		SubType:     itypeRaw,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        ts,
		MessageType: messageType,
		UserID:      userID,
		GroupID:     groupID,
		GroupName:   groupName,
		MessageID:   d.MessageID,
		EventID:     d.ID,
		RawMessage:  rawText,
		Text:        text,
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: firstNonEmpty(d.Nickname, d.Username),
		},
		Message: &Message{Segments: segments, Raw: rawText},
		IsToMe:  true,
		SelfID:  selfID,
		Interaction: &InteractionInfo{
			ID:         d.ID,
			Type:       itypeRaw,
			ButtonID:   buttonID,
			ButtonData: buttonData,
			MessageID:  d.MessageID,
			ChatType:   rawJSONScalarString(d.ChatType),
		},
	}
	return ev, scene, true
}
