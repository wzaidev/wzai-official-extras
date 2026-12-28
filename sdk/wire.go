package sdk

import "encoding/json"

// Info is the plugin.register response. The host unmarshals it into
// pluginhost.PluginInfo. Adapters must set Kind to "adapter", include a config
// Schema for the WebUI, and declare their Permissions.
type Info struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description,omitempty"`
	Kind        string          `json:"kind,omitempty"` // "adapter" for external protocol adapters
	Events      []string        `json:"events,omitempty"`
	Permissions []string        `json:"permissions,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}

// AdapterField describes one editable config field (mirrors core.AdapterField).
type AdapterField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"` // text|secret|number|switch|select|textarea
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// AdapterSchema is the WebUI-editable shape of an adapter's config
// (mirrors core.AdapterSchema). It is returned in plugin.register.
type AdapterSchema struct {
	AdapterFields   []AdapterField `json:"adapter_fields,omitempty"`
	InstanceFields  []AdapterField `json:"instance_fields"`
	InstanceDefault map[string]any `json:"instance_default,omitempty"`
}

// InstanceInfo is one entry returned by adapter.instances
// (mirrors core.AdapterInstanceInfo).
type InstanceInfo struct {
	Name     string `json:"name,omitempty"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Uin      int64  `json:"uin,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	URL      string `json:"url,omitempty"`
	Online   bool   `json:"online"`
}

// SendRequest is the adapter.send payload.
type SendRequest struct {
	BotID   string          `json:"bot_id"`
	Target  MessageTarget   `json:"target"`
	Message json.RawMessage `json:"message"`
}

// APIRequest is the adapter.api payload.
type APIRequest struct {
	BotID  string          `json:"bot_id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params,omitempty"`
}

// MessageTarget identifies where to send a message.
type MessageTarget struct {
	Type    string `json:"type"` // private | group
	UserID  string `json:"user_id,omitempty"`
	GroupID string `json:"group_id,omitempty"`
}

// SentMessage is returned as the adapter.send result.
type SentMessage struct {
	MessageID string `json:"message_id,omitempty"`
}

// Attachment describes a media payload carried by a segment.
type Attachment struct {
	ID   string `json:"id,omitempty"`
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
	Data []byte `json:"data,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
	Name string `json:"name,omitempty"`
}

// Segment is a typed content unit of a Message.
type Segment struct {
	Type   string            `json:"type"`
	Data   map[string]string `json:"data"`
	Attach *Attachment       `json:"attachment,omitempty"`
}

// Message is an ordered list of segments (mirrors core.Message).
type Message struct {
	Segments []Segment `json:"segments"`
	Raw      string    `json:"raw_message,omitempty"`
}

// SenderInfo describes a message sender.
type SenderInfo struct {
	UserID   string `json:"user_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Card     string `json:"card,omitempty"`
	Role     string `json:"role,omitempty"` // owner | admin | member
}

// EventPayload is the object carried in EmitPayload.Event for action "event".
// The host (externalAdapter.dispatchEvent) reads these fields to build a
// core.Event. Only common fields are listed; unknown fields are ignored.
type EventPayload struct {
	Kind        string     `json:"kind,omitempty"` // message (default) | notice | request | meta_event
	Type        string     `json:"type,omitempty"` // e.g. message.group
	Adapter     string     `json:"adapter,omitempty"`
	BotID       string     `json:"bot_id,omitempty"`
	Time        int64      `json:"time,omitempty"` // Unix seconds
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

// EmitPayload is the adapter.emit payload.
//
//	action "bot_connected":    BotID, Nickname, Uin
//	action "bot_disconnected": BotID, Reason
//	action "event":            Event (an EventPayload)
//	action "log":              Msg (host.log-style log line at info level)
type EmitPayload struct {
	Action   string `json:"action"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Uin      any    `json:"uin,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Msg      string `json:"msg,omitempty"`
	Level    string `json:"level,omitempty"` // log action: debug|info|warn|error
	Event    any    `json:"event,omitempty"`
}

// HostCall is one plugin -> host request. It is delivered to the host in the
// "host" array of a response envelope, or drained from adapter.poll.
type HostCall struct {
	ID      string `json:"id,omitempty"`
	Method  string `json:"method"`
	Payload any    `json:"payload,omitempty"`
}
