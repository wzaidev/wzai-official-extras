package main

import "strings"

// The plugin deliberately does not import github.com/wzai/wzai/core: it is an
// independent Go module. These JSON-compatible types mirror the wire shape the
// wzai host uses for messages, segments, targets and instances.

type Attachment struct {
	ID   string `json:"id,omitempty"`
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
	Data []byte `json:"data,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	Name string `json:"name,omitempty"`
}

type Segment struct {
	Type   string            `json:"type"`
	Data   map[string]string `json:"data"`
	Attach *Attachment       `json:"attachment,omitempty"`
}

func (s Segment) Text() string {
	if s.Type == "text" {
		return s.Data["text"]
	}
	return ""
}

func (s Segment) AtTarget() string {
	if s.Type != "at" {
		return ""
	}
	for _, k := range []string{"qq", "user_id", "id", "target"} {
		if v := strings.TrimSpace(s.Data[k]); v != "" {
			return v
		}
	}
	return ""
}

func (s Segment) AtName() string {
	if s.Type != "at" {
		return ""
	}
	for _, k := range []string{"name", "username", "display", "nickname"} {
		if v := strings.TrimSpace(s.Data[k]); v != "" {
			return v
		}
	}
	return ""
}

type Message struct {
	Segments []Segment `json:"segments"`
	Raw      string    `json:"raw_message,omitempty"`
}

func (m *Message) Text() string {
	if m == nil {
		return ""
	}
	var b strings.Builder
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			if t := s.AtTarget(); t != "" {
				b.WriteString("@" + t)
			}
		}
	}
	return b.String()
}

func (m *Message) AtOf() []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, s := range m.Segments {
		if s.Type == "at" {
			if t := s.AtTarget(); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func (m *Message) QuoteID() string {
	if m == nil {
		return ""
	}
	for _, s := range m.Segments {
		if s.Type == "reply" {
			for _, k := range []string{"id", "message_id", "seq"} {
				if v := strings.TrimSpace(s.Data[k]); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

type MessageTarget struct {
	Type    string `json:"type"`
	UserID  string `json:"user_id,omitempty"`
	GroupID string `json:"group_id,omitempty"`
	Adapter string `json:"adapter,omitempty"`
	BotID   string `json:"bot_id,omitempty"`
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

// EventPayload is the JSON object carried in adapter.emit's event field. It
// mirrors the fields parsed by wzai's externalAdapter.dispatchEvent.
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

	CW        string `json:"cw,omitempty"`
	Sensitive bool   `json:"sensitive,omitempty"`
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

func eventTime(unixSeconds, now int64) int64 {
	if ts := normalizeUnixSeconds(unixSeconds); ts > 0 {
		return ts
	}
	if ts := normalizeUnixSeconds(now); ts > 0 {
		return ts
	}
	return 0
}
