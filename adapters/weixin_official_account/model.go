package main

import "strings"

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
	Text        string     `json:"text,omitempty"`
	RawMessage  string     `json:"raw_message,omitempty"`
	Sender      SenderInfo `json:"sender"`
	Message     *Message   `json:"message,omitempty"`
	IsToMe      bool       `json:"is_to_me,omitempty"`
	At          []string   `json:"at,omitempty"`
	QuoteID     string     `json:"quote_id,omitempty"`

	NoticeType  string `json:"notice_type,omitempty"`
	RequestType string `json:"request_type,omitempty"`
	OperatorID  string `json:"operator_id,omitempty"`
	Flag        string `json:"flag,omitempty"`
	Comment     string `json:"comment,omitempty"`
}

type InstanceInfo struct {
	Name     string `json:"name,omitempty"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	URL      string `json:"url,omitempty"`
	Online   bool   `json:"online"`
}
