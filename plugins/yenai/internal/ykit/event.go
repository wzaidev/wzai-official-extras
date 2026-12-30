package ykit

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Attachment describes a media payload carried by a message segment.
//
// JSON shape matches core.Attachment / sdk.Attachment: Data is base64 encoded
// by encoding/json, so incoming base64 strings decode into []byte and outgoing
// []byte values encode back to base64 strings.
type Attachment struct {
	ID   string `json:"id,omitempty"`
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
	Data []byte `json:"data,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	Name string `json:"name,omitempty"`
}

// Segment is one typed content unit of an incoming message.
type Segment struct {
	Type   string            `json:"type"`
	Data   map[string]string `json:"data,omitempty"`
	Attach *Attachment       `json:"attachment,omitempty"`
}

// Message is the structured message body of an incoming event.
type Message struct {
	Segments []Segment `json:"segments"`
	Raw      string    `json:"raw_message,omitempty"`
}

// SenderInfo describes the message sender.
type SenderInfo struct {
	UserID   string `json:"user_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Card     string `json:"card,omitempty"`
	Role     string `json:"role,omitempty"` // owner | admin | member
}

// Event is the payload of event.dispatch (see host serializeEvent).
type Event struct {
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
	NoticeType  string     `json:"notice_type,omitempty"`
	RequestType string     `json:"request_type,omitempty"`
	OperatorID  string     `json:"operator_id,omitempty"`
	Flag        string     `json:"flag,omitempty"`
	Comment     string     `json:"comment,omitempty"`
	MetaType    string     `json:"meta_event_type,omitempty"`
	IsToMe      bool       `json:"is_to_me,omitempty"`
	At          []string   `json:"at,omitempty"`
	Sender      SenderInfo `json:"sender"`
	Message     *Message   `json:"message,omitempty"`

	// Raw holds the original JSON for modules that need fields not modelled
	// above.
	Raw json.RawMessage `json:"-"`
}

// ParseEvent decodes an event.dispatch payload. Empty or invalid JSON returns
// an error and a zero event.
func ParseEvent(raw json.RawMessage) (*Event, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return &Event{}, fmt.Errorf("ykit: empty event payload")
	}
	var ev Event
	if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
		return &Event{}, fmt.Errorf("ykit: bad event payload: %w", err)
	}
	ev.Raw = append(json.RawMessage(nil), raw...)
	if ev.Kind == "" {
		switch {
		case ev.NoticeType != "":
			ev.Kind = "notice"
		case ev.RequestType != "":
			ev.Kind = "request"
		case ev.MessageType != "" || ev.Message != nil || ev.Text != "" || ev.RawMessage != "":
			ev.Kind = "message"
		}
	}
	return &ev, nil
}

// IsGroup reports whether the event belongs to a group chat.
func (e *Event) IsGroup() bool {
	if e == nil {
		return false
	}
	if e.GroupID != "" {
		return true
	}
	return e.MessageType == "group" || strings.Contains(e.Type, "group")
}

// IsPrivate reports whether the event is a private chat event.
func (e *Event) IsPrivate() bool {
	if e == nil {
		return false
	}
	if e.IsGroup() {
		return false
	}
	return e.MessageType == "private" || strings.Contains(e.Type, "private") || e.UserID != ""
}

// IsMessage reports whether this is a message event.
func (e *Event) IsMessage() bool {
	if e == nil {
		return false
	}
	return e.Kind == "message" || (e.Kind == "" && (e.MessageType != "" || e.Message != nil))
}

// IsNotice reports whether this is a notice event.
func (e *Event) IsNotice() bool {
	if e == nil {
		return false
	}
	return e.Kind == "notice" || e.NoticeType != ""
}

// IsRequest reports whether this is a request event (friend/group request).
func (e *Event) IsRequest() bool {
	if e == nil {
		return false
	}
	return e.Kind == "request" || e.RequestType != ""
}

// IsMeta reports whether this is a meta event.
func (e *Event) IsMeta() bool {
	if e == nil {
		return false
	}
	return e.Kind == "meta_event" || e.MetaType != ""
}

// PlainText returns the message text: the explicit text field when present,
// otherwise text segments joined together, otherwise RawMessage.
func (e *Event) PlainText() string {
	if e == nil {
		return ""
	}
	if e.Text != "" {
		return e.Text
	}
	if e.Message != nil {
		var b strings.Builder
		for _, seg := range e.Message.Segments {
			if seg.Type == "text" {
				b.WriteString(seg.Data["text"])
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return e.RawMessage
}

// TrimmedText returns strings.TrimSpace(e.PlainText()).
func (e *Event) TrimmedText() string {
	return strings.TrimSpace(e.PlainText())
}

// IsAtMe reports whether the bot was @-mentioned.
func (e *Event) IsAtMe() bool {
	if e == nil {
		return false
	}
	if e.IsToMe {
		return true
	}
	if e.BotID == "" {
		return false
	}
	for _, id := range e.At {
		if id == e.BotID {
			return true
		}
	}
	return false
}

// HasAt reports whether the message mentions qq.
func (e *Event) HasAt(qq string) bool {
	if e == nil || qq == "" {
		return false
	}
	for _, id := range e.At {
		if id == qq {
			return true
		}
	}
	return false
}

// SenderName returns the best display name for the sender.
func (e *Event) SenderName() string {
	if e == nil {
		return ""
	}
	if e.Sender.Card != "" {
		return e.Sender.Card
	}
	if e.Sender.Nickname != "" {
		return e.Sender.Nickname
	}
	if e.Sender.UserID != "" {
		return e.Sender.UserID
	}
	return e.UserID
}

// IsOwnerOrAdmin reports whether the sender has owner/admin role in the group.
func (e *Event) IsOwnerOrAdmin() bool {
	if e == nil {
		return false
	}
	return e.Sender.Role == "owner" || e.Sender.Role == "admin"
}

// SessionKey identifies the chat session for a message event, e.g.
// "onebotv11:123:group:999" or "onebotv11:123:private:200".
func (e *Event) SessionKey() string {
	if e == nil {
		return ""
	}
	adapter := e.Adapter
	bot := e.BotID
	if e.IsGroup() {
		return fmt.Sprintf("%s:%s:group:%s", adapter, bot, e.GroupID)
	}
	uid := e.UserID
	if uid == "" {
		uid = e.Sender.UserID
	}
	return fmt.Sprintf("%s:%s:private:%s", adapter, bot, uid)
}

// Target returns the host.reply / host.send target object.
func (e *Event) Target() map[string]any {
	if e.IsGroup() {
		return map[string]any{"type": "group", "group_id": e.GroupID}
	}
	uid := e.UserID
	if uid == "" {
		uid = e.Sender.UserID
	}
	return map[string]any{"type": "private", "user_id": uid}
}

// OutAttachment is an attachment on an outgoing message. Data is raw bytes and
// is base64 encoded on the wire by encoding/json.
type OutAttachment struct {
	Data []byte `json:"data,omitempty"`
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
	Mime string `json:"mime,omitempty"`
	Name string `json:"name,omitempty"`
}

// OutSegment is one outgoing message segment.
type OutSegment struct {
	Type   string            `json:"type"`
	Data   map[string]string `json:"data,omitempty"`
	Attach *OutAttachment    `json:"attachment,omitempty"`
}

// OutMessage is a message sent through host.reply / host.send. It marshals to
// the core.Message JSON shape {"segments":[...]}.
type OutMessage struct {
	Segments []OutSegment `json:"segments"`
}

// TextSegment builds a text segment.
func TextSegment(text string) OutSegment {
	return OutSegment{Type: "text", Data: map[string]string{"text": text}}
}

// AtSegment builds an @ segment.
func AtSegment(qq string) OutSegment {
	return OutSegment{Type: "at", Data: map[string]string{"qq": qq}}
}

// ReplyRefSegment builds a reply (quote) segment.
func ReplyRefSegment(id string) OutSegment {
	return OutSegment{Type: "reply", Data: map[string]string{"id": id}}
}

// ImageSegment builds an image segment carrying base64-encoded bytes via
// attachment.data (encoded by encoding/json).
func ImageSegment(data []byte, mime, name string) OutSegment {
	if mime == "" {
		mime = "image/jpeg"
	}
	return OutSegment{
		Type: "image",
		Data: map[string]string{},
		Attach: &OutAttachment{
			Data: data,
			Mime: mime,
			Name: name,
		},
	}
}

// ImageURLSegment builds an image segment referencing a URL.
func ImageURLSegment(url string) OutSegment {
	return OutSegment{
		Type:   "image",
		Data:   map[string]string{},
		Attach: &OutAttachment{URL: url},
	}
}

// TextMessage builds a text-only outgoing message.
func TextMessage(text string) *OutMessage {
	return &OutMessage{Segments: []OutSegment{TextSegment(text)}}
}

// ImageMessage builds an image outgoing message.
func ImageMessage(data []byte, mime, name string) *OutMessage {
	return &OutMessage{Segments: []OutSegment{ImageSegment(data, mime, name)}}
}

// TextImageMessage builds a message with a text line followed by an image.
func TextImageMessage(text string, data []byte, mime, name string) *OutMessage {
	segs := make([]OutSegment, 0, 2)
	if text != "" {
		segs = append(segs, TextSegment(text))
	}
	segs = append(segs, ImageSegment(data, mime, name))
	return &OutMessage{Segments: segs}
}

// ReplyPayload builds the host.reply payload for this event and message.
func (e *Event) ReplyPayload(msg *OutMessage) map[string]any {
	if msg == nil {
		msg = TextMessage("")
	}
	return map[string]any{
		"adapter": e.Adapter,
		"bot_id":  e.BotID,
		"target":  e.Target(),
		"message": msg,
	}
}

// TextReplyPayload builds the host.reply payload for a plain text reply.
func (e *Event) TextReplyPayload(text string) map[string]any {
	return e.ReplyPayload(TextMessage(text))
}

// Summary returns a compact single-line description useful for logs.
func (e *Event) Summary() string {
	if e == nil {
		return "<nil>"
	}
	who := e.SenderName()
	if who == "" {
		who = e.UserID
	}
	if e.IsGroup() {
		return fmt.Sprintf("%s %s group=%s user=%s: %s", e.Kind, e.Type, e.GroupID, who, truncate(e.TrimmedText(), 80))
	}
	return fmt.Sprintf("%s %s user=%s: %s", e.Kind, e.Type, who, truncate(e.TrimmedText(), 80))
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
