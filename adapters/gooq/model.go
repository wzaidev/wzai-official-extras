package main

import "strings"

// The plugin deliberately does not import github.com/wzai/wzai/core: it is an
// independent Go module. These JSON-compatible types mirror the wire shape
// the wzai host uses for messages, segments, targets and instances.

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
		if s.Type == "text" {
			b.WriteString(s.Data["text"])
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
			if qq := s.Data["qq"]; qq != "" {
				out = append(out, qq)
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
			return s.Data["id"]
		}
	}
	return ""
}

type MessageTarget struct {
	Type    string `json:"type"`
	UserID  string `json:"user_id,omitempty"`
	GroupID string `json:"group_id,omitempty"`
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
