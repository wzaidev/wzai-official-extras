package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Attachment mirrors the wire shape used by wzai core.Message attachments.
type Attachment struct {
	ID   string `json:"id,omitempty"`
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
	Data []byte `json:"data,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	Name string `json:"name,omitempty"`
}

// Segment mirrors a wzai message segment.
type Segment struct {
	Type   string            `json:"type"`
	Data   map[string]string `json:"data,omitempty"`
	Attach *Attachment       `json:"attachment,omitempty"`
}

// Message mirrors the outgoing message shape sent by the wzai host.
type Message struct {
	Segments []Segment `json:"segments"`
	Raw      string    `json:"raw_message,omitempty"`
}

type MessageTarget struct {
	Type     string `json:"type"`
	UserID   string `json:"user_id,omitempty"`
	GroupID  string `json:"group_id,omitempty"`
	ChatCode string `json:"chat_code,omitempty"`
}

type SentMessage struct {
	MessageID string `json:"message_id,omitempty"`
}

type SenderInfo struct {
	UserID   string `json:"user_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Card     string `json:"card,omitempty"`
	Role     string `json:"role,omitempty"`
}

type InstanceInfo struct {
	Name     string `json:"name,omitempty"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Uin      int64  `json:"uin,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	URL      string `json:"url,omitempty"`
	Online   bool   `json:"online"`
}

// EventPayload is the JSON object carried in adapter.emit's event field.
type EventPayload struct {
	Kind        string     `json:"kind,omitempty"`
	Type        string     `json:"type,omitempty"`
	Adapter     string     `json:"adapter,omitempty"`
	BotID       string     `json:"bot_id,omitempty"`
	Time        int64      `json:"time,omitempty"`
	MessageType string     `json:"message_type,omitempty"`
	SubType     string     `json:"sub_type,omitempty"`
	UserID      string     `json:"user_id,omitempty"`
	GroupID     string     `json:"group_id,omitempty"`
	GroupName   string     `json:"group_name,omitempty"`
	MessageID   string     `json:"message_id,omitempty"`
	RawMessage  string     `json:"raw_message,omitempty"`
	Text        string     `json:"text,omitempty"`
	QuoteID     string     `json:"quote_id,omitempty"`
	Sender      SenderInfo `json:"sender"`
	Message     *Message   `json:"message,omitempty"`
	IsToMe      bool       `json:"is_to_me,omitempty"`
	At          []string   `json:"at,omitempty"`

	NoticeType  string `json:"notice_type,omitempty"`
	RequestType string `json:"request_type,omitempty"`
	OperatorID  string `json:"operator_id,omitempty"`
	Flag        string `json:"flag,omitempty"`
	Comment     string `json:"comment,omitempty"`
	MetaType    string `json:"meta_event_type,omitempty"`
}

type sendRequest struct {
	BotID      string          `json:"bot_id"`
	Target     MessageTarget   `json:"target"`
	Message    json.RawMessage `json:"message"`
	ReplyToken string          `json:"reply_token,omitempty"`
}

type apiRequest struct {
	BotID  string          `json:"bot_id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

func textSegment(text string) Segment {
	return Segment{Type: "text", Data: map[string]string{"text": text}}
}

func containsString(list []string, target string) bool {
	if target == "" {
		return false
	}
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func parseOutgoingMessage(raw json.RawMessage) (*Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("bad message: %w", err)
		}
		return &Message{Segments: []Segment{textSegment(s)}, Raw: s}, nil
	}
	if trimmed[0] == '[' {
		var segs []Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return nil, fmt.Errorf("bad message: %w", err)
		}
		if len(segs) > 0 {
			return &Message{Segments: segs}, nil
		}
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("bad message: %w", err)
	}
	if len(m.Segments) == 0 {
		var alt struct {
			Text    string `json:"text"`
			Content string `json:"content"`
			Raw     string `json:"raw_message"`
		}
		_ = json.Unmarshal(raw, &alt)
		t := alt.Text
		if t == "" {
			t = alt.Content
		}
		if t == "" {
			t = alt.Raw
		}
		if t != "" {
			m.Segments = []Segment{textSegment(t)}
			m.Raw = t
		}
	}
	if len(m.Segments) == 0 {
		return nil, errors.New("message is required")
	}
	return &m, nil
}

// MessageText returns the concatenated plain-text segments of m.
func MessageText(m *Message) string {
	if m == nil {
		return ""
	}
	var b strings.Builder
	for _, s := range m.Segments {
		if s.Type == "text" {
			b.WriteString(s.Data["text"])
		}
	}
	return b.String()
}

// SegmentText returns a segment's text value.
func SegmentText(s Segment) string {
	return s.Data["text"]
}

// SegmentFile resolves the file/url reference of a media segment.
func SegmentFile(s Segment) string {
	if s.Attach != nil {
		if s.Attach.URL != "" {
			return s.Attach.URL
		}
		if s.Attach.File != "" {
			return s.Attach.File
		}
	}
	if s.Data != nil {
		for _, k := range []string{"url", "file", "src", "image"} {
			if v := strings.TrimSpace(s.Data[k]); v != "" {
				return v
			}
		}
	}
	return ""
}

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return fmt.Sprintf("%g", x)
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func asMap(input any) map[string]any {
	if m, ok := input.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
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

func normalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "owner":
		return "owner"
	case "admin", "administrator":
		return "admin"
	default:
		return "member"
	}
}
