package ycommon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// APITimeout is used for feature-module host.api calls.
const APITimeout = 6 * time.Second

// CallAPI invokes a OneBot / adapter action through host.api.
func CallAPI(ctx *ykit.Context, ev *ykit.Event, action string, params map[string]any) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	adapter, botID := "", ""
	if ev != nil {
		adapter, botID = ev.Adapter, ev.BotID
	}
	if ctx != nil && ctx.Host != nil {
		return ctx.Host.APICallTimeout(adapter, botID, action, params, APITimeout)
	}
	return nil, errors.New("ykit: no host client")
}

// CallAPIHost invokes a host.api action directly on rt.Host (for timers without
// an event context).
func CallAPIHost(host *ykit.HostClient, adapter, botID, action string, params map[string]any) (json.RawMessage, error) {
	if host == nil {
		return nil, errors.New("ykit: no host client")
	}
	if params == nil {
		params = map[string]any{}
	}
	return host.APICallTimeout(adapter, botID, action, params, APITimeout)
}

// CallAPIAny tries actions in order until one succeeds; returns the first
// successful result and the action name.
func CallAPIAny(ctx *ykit.Context, ev *ykit.Event, actions []string, params map[string]any) (json.RawMessage, string, error) {
	var lastErr error
	for _, action := range actions {
		raw, err := CallAPI(ctx, ev, action, params)
		if err == nil {
			return raw, action, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no supported action")
	}
	return nil, "", lastErr
}

// EventRawMap decodes the event's original JSON object.
func EventRawMap(ev *ykit.Event) map[string]any {
	if ev == nil || len(ev.Raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(ev.Raw, &m); err != nil {
		return nil
	}
	return m
}

// RawValue reads a top-level field from the original event JSON.
func RawValue(ev *ykit.Event, keys ...string) (any, bool) {
	m := EventRawMap(ev)
	if m == nil {
		return nil, false
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	return nil, false
}

// RawInt reads an int field from the original event JSON.
func RawInt(ev *ykit.Event, keys ...string) int {
	v, ok := RawValue(ev, keys...)
	if !ok {
		return 0
	}
	n, _ := AnyToInt(v)
	return n
}

// RawString reads a string field from the original event JSON.
func RawString(ev *ykit.Event, keys ...string) string {
	v, ok := RawValue(ev, keys...)
	if !ok {
		return ""
	}
	return AnyToString(v)
}

// RawBool reads a bool field from the original event JSON.
func RawBool(ev *ykit.Event, keys ...string) bool {
	v, ok := RawValue(ev, keys...)
	if !ok {
		return false
	}
	b, _ := anyToBool(v)
	return b
}

// MemberInfo is a normalized group member record from OneBot.
type MemberInfo struct {
	UserID          string
	Nickname        string
	Card            string
	Role            string
	JoinTime        int64
	LastSentTime    int64
	ShutUpTimestamp int64
	Raw             map[string]any
}

// Name returns card, nickname or user id.
func (m MemberInfo) Name() string {
	if m.Card != "" {
		return m.Card
	}
	if m.Nickname != "" {
		return m.Nickname
	}
	return m.UserID
}

func mapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := AnyToString(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func mapHasAny(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func mapInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if n, ok2 := AnyToInt(v); ok2 {
				return int64(n)
			}
		}
	}
	return 0
}

// ParseMember parses one member map.
func ParseMember(m map[string]any) MemberInfo {
	if m == nil {
		return MemberInfo{}
	}
	mi := MemberInfo{
		UserID:   mapString(m, "user_id", "userId", "uin", "qq"),
		Nickname: mapString(m, "nickname", "nick", "nickName"),
		Card:     mapString(m, "card", "cardName"),
		Role:     strings.ToLower(mapString(m, "role")),
		Raw:      m,
	}
	mi.JoinTime = mapInt64(m, "join_time", "joinTime")
	mi.LastSentTime = mapInt64(m, "last_sent_time", "lastSentTime")
	if v, ok := m["shut_up_timestamp"]; ok {
		if n, ok2 := AnyToInt(v); ok2 {
			mi.ShutUpTimestamp = int64(n)
		}
	} else if v, ok := m["shutup_time"]; ok {
		if n, ok2 := AnyToInt(v); ok2 {
			mi.ShutUpTimestamp = int64(n)
		}
	} else if v, ok := m["shutdown_time"]; ok {
		if n, ok2 := AnyToInt(v); ok2 {
			mi.ShutUpTimestamp = int64(n)
		}
	}
	if mi.ShutUpTimestamp > 10000000000 { // milliseconds
		mi.ShutUpTimestamp /= 1000
	}
	return mi
}

// GetMemberInfo calls get_group_member_info; an error means the adapter did
// not return member information.
func GetMemberInfo(ctx *ykit.Context, ev *ykit.Event, groupID, userID string) (MemberInfo, error) {
	raw, err := CallAPI(ctx, ev, "get_group_member_info", map[string]any{
		"group_id": groupID,
		"user_id":  userID,
		"no_cache": true,
	})
	if err != nil {
		return MemberInfo{}, err
	}
	m := extractObject(raw)
	if m == nil {
		return MemberInfo{}, errors.New("empty member info")
	}
	mi := ParseMember(m)
	if mi.UserID == "" {
		mi.UserID = userID
	}
	return mi, nil
}

// GetMemberList calls get_group_member_list.
func GetMemberList(ctx *ykit.Context, ev *ykit.Event, groupID string, noCache bool) ([]MemberInfo, error) {
	params := map[string]any{"group_id": groupID}
	if noCache {
		params["no_cache"] = true
	}
	raw, err := CallAPI(ctx, ev, "get_group_member_list", params)
	if err != nil {
		return nil, err
	}
	items := extractArray(raw)
	out := make([]MemberInfo, 0, len(items))
	for _, item := range items {
		if m := AnyToMap(item); m != nil {
			out = append(out, ParseMember(m))
		}
	}
	return out, nil
}

// GetGroupList calls get_group_list and returns normalized group objects.
func GetGroupList(ctx *ykit.Context, ev *ykit.Event) ([]map[string]any, error) {
	raw, err := CallAPI(ctx, ev, "get_group_list", map[string]any{})
	if err != nil {
		return nil, err
	}
	return mapsFromArray(raw), nil
}

// GetFriendList calls get_friend_list.
func GetFriendList(ctx *ykit.Context, ev *ykit.Event) ([]map[string]any, error) {
	raw, err := CallAPI(ctx, ev, "get_friend_list", map[string]any{})
	if err != nil {
		return nil, err
	}
	return mapsFromArray(raw), nil
}

// GetGroupInfo calls get_group_info.
func GetGroupInfo(ctx *ykit.Context, ev *ykit.Event, groupID string) (map[string]any, error) {
	raw, err := CallAPI(ctx, ev, "get_group_info", map[string]any{"group_id": groupID, "no_cache": true})
	if err != nil {
		return nil, err
	}
	m := extractObject(raw)
	if m == nil {
		return nil, errors.New("empty group info")
	}
	return m, nil
}

func extractObject(raw json.RawMessage) map[string]any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	cur := v
	for i := 0; i < 4; i++ {
		m := AnyToMap(cur)
		if m == nil {
			return nil
		}
		// Unwrap common OneBot envelopes if they do not directly carry the
		// fields the caller looks for.
		if data, ok := m["data"]; ok {
			if dm := AnyToMap(data); dm != nil && (len(dm) > 0) && !looksLikeRecord(m) {
				cur = dm
				continue
			}
		}
		if res, ok := m["result"]; ok {
			if rm := AnyToMap(res); rm != nil && !looksLikeRecord(m) {
				cur = rm
				continue
			}
		}
		return m
	}
	return AnyToMap(cur)
}

func looksLikeRecord(m map[string]any) bool {
	for _, k := range []string{"user_id", "userId", "group_id", "groupId", "message_id", "messageId", "role", "nickname", "message", "sender"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func extractArray(raw json.RawMessage) []any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	for i := 0; i < 4; i++ {
		if arr, ok := v.([]any); ok {
			return arr
		}
		m := AnyToMap(v)
		if m == nil {
			return nil
		}
		if data, ok := m["data"]; ok {
			if _, isArr := data.([]any); isArr {
				v = data
				continue
			}
			if dm := AnyToMap(data); dm != nil {
				v = dm
				continue
			}
		}
		if res, ok := m["result"]; ok {
			v = res
			continue
		}
		if list, ok := m["list"]; ok {
			v = list
			continue
		}
		if items, ok := m["items"]; ok {
			v = items
			continue
		}
		return nil
	}
	return nil
}

func mapsFromArray(raw json.RawMessage) []map[string]any {
	arr := extractArray(raw)
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m := AnyToMap(item); m != nil {
			out = append(out, m)
		}
	}
	return out
}

func findValueRecursive(v any, keys ...string) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range keys {
			if val, ok := x[k]; ok {
				return val, true
			}
		}
		for _, val := range x {
			if found, ok := findValueRecursive(val, keys...); ok {
				return found, true
			}
		}
	case []any:
		for _, val := range x {
			if found, ok := findValueRecursive(val, keys...); ok {
				return found, true
			}
		}
	}
	return nil, false
}

// ImageRef describes an image from a message or quoted message.
type ImageRef struct {
	URL  string
	File string
	Mime string
	Name string
	Data []byte
}

// Value returns a URL/data-URL/file reference suitable for host.api params.
func (r ImageRef) Value() string {
	if r.URL != "" {
		return r.URL
	}
	if len(r.Data) > 0 {
		mime := r.Mime
		if mime == "" {
			mime = "image/jpeg"
		}
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(r.Data)
	}
	if strings.HasPrefix(r.File, "base64://") {
		return r.File
	}
	return r.File
}

// Empty reports whether the image has no usable reference.
func (r ImageRef) Empty() bool {
	return r.URL == "" && r.File == "" && len(r.Data) == 0
}

// ExtractImages returns image references from message segments.
func ExtractImages(segs []ykit.Segment) []ImageRef {
	var out []ImageRef
	for _, seg := range segs {
		if seg.Type != "image" {
			continue
		}
		ref := ImageRef{File: seg.Data["file"], URL: seg.Data["url"], Mime: seg.Data["mime"]}
		if seg.Attach != nil {
			if seg.Attach.URL != "" {
				ref.URL = seg.Attach.URL
			}
			if seg.Attach.File != "" {
				ref.File = seg.Attach.File
			}
			if seg.Attach.Mime != "" {
				ref.Mime = seg.Attach.Mime
			}
			if seg.Attach.Name != "" {
				ref.Name = seg.Attach.Name
			}
			if len(seg.Attach.Data) > 0 {
				ref.Data = append([]byte(nil), seg.Attach.Data...)
			}
		}
		if ref.URL == "" && strings.HasPrefix(ref.File, "http") {
			ref.URL = ref.File
		}
		if len(ref.Data) == 0 && strings.HasPrefix(ref.File, "base64://") {
			if b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ref.File, "base64://")); err == nil {
				ref.Data = b
			}
		}
		if ref.URL == "" && len(ref.Data) == 0 && ref.File == "" {
			continue
		}
		out = append(out, ref)
	}
	return out
}

// FileRef describes a file segment.
type FileRef struct {
	URL  string
	File string
	Name string
	ID   string
	Size int64
}

// ExtractFiles returns file references from message segments.
func ExtractFiles(segs []ykit.Segment) []FileRef {
	var out []FileRef
	for _, seg := range segs {
		if seg.Type != "file" {
			continue
		}
		ref := FileRef{
			URL:  seg.Data["url"],
			File: seg.Data["file"],
			Name: seg.Data["name"],
			ID:   seg.Data["file_id"],
		}
		if ref.ID == "" {
			ref.ID = seg.Data["fid"]
		}
		if seg.Attach != nil {
			if seg.Attach.URL != "" {
				ref.URL = seg.Attach.URL
			}
			if seg.Attach.File != "" {
				ref.File = seg.Attach.File
			}
			if seg.Attach.Name != "" {
				ref.Name = seg.Attach.Name
			}
			if seg.Attach.ID != "" {
				ref.ID = seg.Attach.ID
			}
			ref.Size = seg.Attach.Size
		}
		if ref.URL == "" && strings.HasPrefix(ref.File, "http") {
			ref.URL = ref.File
		}
		out = append(out, ref)
	}
	return out
}

// FaceInfo describes a face segment.
type FaceInfo struct {
	ID   string
	Text string
}

// ExtractFaces returns deduplicated face segments.
func ExtractFaces(segs []ykit.Segment) []FaceInfo {
	var out []FaceInfo
	seen := map[string]bool{}
	for _, seg := range segs {
		if seg.Type != "face" {
			continue
		}
		id := seg.Data["id"]
		if id == "" && seg.Attach != nil {
			id = seg.Attach.ID
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		text := seg.Data["text"]
		if text == "" {
			text = seg.Data["raw"] // fallback
		}
		out = append(out, FaceInfo{ID: id, Text: text})
	}
	return out
}

// CQ code parser for string-encoded OneBot messages.
var cqRe = regexp.MustCompile(`\[CQ:([a-zA-Z0-9_]+)((?:,[^\]]*)?)\]`)

func parseCQString(s string) []ykit.Segment {
	var out []ykit.Segment
	last := 0
	for _, loc := range cqRe.FindAllStringSubmatchIndex(s, -1) {
		if loc[0] > last {
			out = append(out, ykit.Segment{Type: "text", Data: map[string]string{"text": unescapeCQ(s[last:loc[0]])}})
		}
		typ := s[loc[2]:loc[3]]
		paramsRaw := s[loc[4]:loc[5]]
		data := map[string]string{}
		if strings.HasPrefix(paramsRaw, ",") {
			paramsRaw = paramsRaw[1:]
		}
		for _, pair := range strings.Split(paramsRaw, ",") {
			if pair == "" {
				continue
			}
			kv := strings.SplitN(pair, "=", 2)
			if len(kv) == 2 {
				data[kv[0]] = unescapeCQ(kv[1])
			} else if len(kv) == 1 {
				data[kv[0]] = ""
			}
		}
		seg := ykit.Segment{Type: typ, Data: data}
		if typ == "image" || typ == "file" {
			if u := data["url"]; u != "" {
				seg.Attach = &ykit.Attachment{URL: u, File: data["file"], Name: data["name"]}
			} else if strings.HasPrefix(data["file"], "http") {
				seg.Attach = &ykit.Attachment{URL: data["file"], File: data["file"]}
			}
		}
		out = append(out, seg)
		last = loc[1]
	}
	if last < len(s) {
		out = append(out, ykit.Segment{Type: "text", Data: map[string]string{"text": unescapeCQ(s[last:])}})
	}
	return out
}

func unescapeCQ(s string) string {
	s = strings.ReplaceAll(s, "&#91;", "[")
	s = strings.ReplaceAll(s, "&#93;", "]")
	s = strings.ReplaceAll(s, "&#44;", ",")
	s = html.UnescapeString(s)
	return s
}

func parseSegmentMap(m map[string]any) (ykit.Segment, bool) {
	typ := mapString(m, "type")
	if typ == "" {
		return ykit.Segment{}, false
	}
	seg := ykit.Segment{Type: typ, Data: map[string]string{}}
	if data := AnyToMap(m["data"]); data != nil {
		for k, v := range data {
			seg.Data[k] = AnyToString(v)
		}
	}
	if att := AnyToMap(m["attachment"]); att != nil {
		a := &ykit.Attachment{
			ID:   mapString(att, "id"),
			URL:  mapString(att, "url"),
			File: mapString(att, "file"),
			Mime: mapString(att, "mime"),
			Name: mapString(att, "name"),
		}
		if v, ok := att["size"]; ok {
			if n, ok2 := AnyToInt(v); ok2 {
				a.Size = int64(n)
			}
		}
		if ds := mapString(att, "data"); ds != "" {
			if b, err := base64.StdEncoding.DecodeString(ds); err == nil {
				a.Data = b
			}
		}
		seg.Attach = a
	}
	return seg, true
}

func parseSegmentsValue(v any) []ykit.Segment {
	switch x := v.(type) {
	case string:
		return parseCQString(x)
	case []any:
		var out []ykit.Segment
		for _, item := range x {
			if m := AnyToMap(item); m != nil {
				if seg, ok := parseSegmentMap(m); ok {
					out = append(out, seg)
				}
			}
		}
		return out
	case map[string]any:
		if arr, ok := x["segments"]; ok {
			return parseSegmentsValue(arr)
		}
		if seg, ok := parseSegmentMap(x); ok {
			return []ykit.Segment{seg}
		}
	}
	return nil
}

// QuotedMessage is the result of fetching a referenced message via get_msg.
type QuotedMessage struct {
	MessageID string
	SenderID  string
	Segments  []ykit.Segment
	Raw       map[string]any
}

// FetchQuotedMessage calls get_msg for a quoted/recalled message id.
func FetchQuotedMessage(ctx *ykit.Context, ev *ykit.Event, messageID string) (QuotedMessage, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return QuotedMessage{}, errors.New("empty message id")
	}
	raw, err := CallAPI(ctx, ev, "get_msg", map[string]any{"message_id": messageID})
	if err != nil {
		return QuotedMessage{}, err
	}
	return ParseQuotedMessage(raw, messageID), nil
}

// ParseQuotedMessage decodes a get_msg result. The message may be an array of
// OneBot segments or a CQ-code string; sender may be an object or scalar.
func ParseQuotedMessage(raw json.RawMessage, fallbackID string) QuotedMessage {
	qm := QuotedMessage{MessageID: fallbackID}
	if len(bytes.TrimSpace(raw)) == 0 {
		return qm
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return qm
	}
	// Unwrap envelope layers when they don't carry message fields.
	for i := 0; i < 4; i++ {
		m := AnyToMap(v)
		if m == nil {
			break
		}
		if _, hasMsg := m["message"]; hasMsg || m["sender"] != nil || m["message_id"] != nil || m["raw_message"] != nil {
			qm.Raw = m
			break
		}
		if data, ok := m["data"]; ok {
			v = data
			continue
		}
		if res, ok := m["result"]; ok {
			v = res
			continue
		}
		qm.Raw = m
		break
	}
	if qm.Raw == nil {
		qm.Raw = AnyToMap(v)
	}
	m := qm.Raw
	if m == nil {
		return qm
	}
	if id := mapString(m, "message_id", "messageId"); id != "" {
		qm.MessageID = id
	}
	if sender := AnyToMap(m["sender"]); sender != nil {
		qm.SenderID = mapString(sender, "user_id", "userId", "uin")
	}
	if qm.SenderID == "" {
		qm.SenderID = mapString(m, "user_id", "userId", "sender_id")
	}
	if segs := parseSegmentsValue(m["message"]); len(segs) > 0 {
		qm.Segments = segs
	} else if rawMsg := mapString(m, "raw_message"); rawMsg != "" {
		qm.Segments = parseCQString(rawMsg)
	} else if text := mapString(m, "text"); text != "" {
		qm.Segments = []ykit.Segment{{Type: "text", Data: map[string]string{"text": text}}}
	}
	return qm
}

// EventSegments returns the event's structured message segments, falling back
// to the raw/text field.
func EventSegments(ev *ykit.Event) []ykit.Segment {
	if ev == nil {
		return nil
	}
	if ev.Message != nil && len(ev.Message.Segments) > 0 {
		out := make([]ykit.Segment, len(ev.Message.Segments))
		copy(out, ev.Message.Segments)
		return out
	}
	if ev.RawMessage != "" {
		return parseCQString(ev.RawMessage)
	}
	if ev.Text != "" {
		return []ykit.Segment{{Type: "text", Data: map[string]string{"text": ev.Text}}}
	}
	return nil
}

// SegmentsToPlainText joins text segments (used for stripped messages).
func SegmentsToPlainText(segs []ykit.Segment) string {
	var b strings.Builder
	for _, seg := range segs {
		if seg.Type == "text" {
			b.WriteString(seg.Data["text"])
		}
	}
	return b.String()
}

// IncomingToOutSegments converts incoming segments to outgoing segments.
func IncomingToOutSegments(segs []ykit.Segment) []ykit.OutSegment {
	out := make([]ykit.OutSegment, 0, len(segs))
	for _, seg := range segs {
		os := ykit.OutSegment{Type: seg.Type}
		if len(seg.Data) > 0 {
			os.Data = make(map[string]string, len(seg.Data))
			for k, v := range seg.Data {
				os.Data[k] = v
			}
		}
		if seg.Attach != nil {
			os.Attach = &ykit.OutAttachment{
				Data: append([]byte(nil), seg.Attach.Data...),
				URL:  seg.Attach.URL,
				File: seg.Attach.File,
				Mime: seg.Attach.Mime,
				Name: seg.Attach.Name,
			}
		}
		out = append(out, os)
	}
	return out
}

// StripCommandText removes the matched command prefix from the first text
// segment and returns the resulting outgoing segments. remaining is the new
// text for the first text segment (typically regex capture group 3).
func StripCommandText(segs []ykit.Segment, remaining string) []ykit.OutSegment {
	out := make([]ykit.OutSegment, 0, len(segs)+1)
	used := false
	if len(segs) == 0 {
		if remaining != "" {
			out = append(out, ykit.TextSegment(remaining))
		}
		return out
	}
	for _, seg := range segs {
		if !used && seg.Type == "text" {
			used = true
			if remaining != "" {
				os := ykit.TextSegment(remaining)
				out = append(out, os)
			}
			continue
		}
		out = append(out, IncomingToOutSegments([]ykit.Segment{seg})...)
	}
	if !used && remaining != "" {
		out = append([]ykit.OutSegment{ykit.TextSegment(remaining)}, out...)
	}
	return out
}

// SendGroupMessage sends msg to a group using host.send.
func SendGroupMessage(ctx *ykit.Context, ev *ykit.Event, groupID string, msg *ykit.OutMessage) (string, error) {
	if ctx == nil || ctx.Host == nil || ev == nil {
		return "", errors.New("ykit: incomplete context")
	}
	id, err := ctx.Host.SendTo(ev.Adapter, ev.BotID, map[string]any{"type": "group", "group_id": groupID}, msg)
	if err == nil && ctx.Stats != nil {
		ctx.Stats.IncSent(ev.BotID)
	}
	return id, err
}

// SendGroupText sends plain text to a group.
func SendGroupText(ctx *ykit.Context, ev *ykit.Event, groupID, text string) (string, error) {
	return SendGroupMessage(ctx, ev, groupID, ykit.TextMessage(text))
}

// SendGroupAt sends an @ segment followed by text.
func SendGroupAt(ctx *ykit.Context, ev *ykit.Event, groupID, atUser, text string) (string, error) {
	segs := []ykit.OutSegment{}
	if atUser != "" {
		segs = append(segs, ykit.AtSegment(atUser))
	}
	segs = append(segs, ykit.TextSegment(text))
	return SendGroupMessage(ctx, ev, groupID, &ykit.OutMessage{Segments: segs})
}

// AvatarURL returns the QQ avatar URL for a user or group.
func AvatarURL(id string, group bool) string {
	id = strings.TrimSpace(id)
	if group {
		return fmt.Sprintf("https://p.qlogo.cn/gh/%s/%s/100/", id, id)
	}
	return fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&s=100&nk=%s", id)
}
